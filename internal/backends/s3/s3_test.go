package s3

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/utils/bytefmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestBackend(t *testing.T, endpoint string) Backend {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	b, err := New(t.Context(), "bucket", "us-east-1", endpoint, "", true, 4*bytefmt.GiB)
	require.NoError(t, err)
	return b
}

// fakeS3 stores object names. Like some providers, it ignores conditional writes.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string]struct{}
}

func newFakeS3(t *testing.T) (*fakeS3, Backend) {
	t.Helper()
	f := &fakeS3{objects: make(map[string]struct{})}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, newTestBackend(t, srv.URL)
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.Copy(io.Discard, r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()

	key := strings.TrimPrefix(r.URL.Path, "/bucket/")
	_, exists := f.objects[key]
	w.Header().Set("ETag", `"etag"`)
	w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	switch {
	case r.URL.Query().Has("list-type"):
		_, _ = io.WriteString(w, "<ListBucketResult>")
		for key := range f.objects {
			if strings.HasPrefix(key, r.URL.Query().Get("prefix")) {
				_, _ = io.WriteString(w, "<Contents><Key>"+key+"</Key></Contents>")
			}
		}
		_, _ = io.WriteString(w, "</ListBucketResult>")
	case r.Method == http.MethodPut:
		f.objects[key] = struct{}{}
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case !exists:
		w.WriteHeader(http.StatusNotFound)
	}
}

func TestClaimIsHidden(t *testing.T) {
	f, b := newFakeS3(t)
	const key = "file.txt"
	_, err := b.Put(t.Context(), strings.NewReader("content"), key, 7, backends.PutOptions{BurnAfterRead: true})
	require.NoError(t, err)
	claimed, err := b.Claim(t.Context(), key)
	require.NoError(t, err)
	require.True(t, claimed)

	claims, err := b.listClaims(t.Context(), claimPrefix(key))
	require.NoError(t, err)
	require.Len(t, claims, 1)
	_, err = b.Head(t.Context(), claims[0])
	require.ErrorIs(t, err, backends.ErrNotFound)
	_, _, err = b.Get(t.Context(), claims[0])
	require.ErrorIs(t, err, backends.ErrNotFound)
	exists, err := b.Exists(t.Context(), claims[0])
	require.NoError(t, err)
	assert.False(t, exists)
	require.ErrorIs(t, b.Delete(t.Context(), claims[0]), backends.ErrNotFound)

	claimed, err = b.Claim(t.Context(), key)
	require.NoError(t, err)
	assert.False(t, claimed, "claim should still be held")
	assert.Len(t, f.objects, 2, "failed claims should be removed")

	require.NoError(t, b.Delete(t.Context(), key))
	assert.Empty(t, f.objects, "deleting the file should release its claim")

	claimed, err = b.Claim(t.Context(), key)
	require.NoError(t, err)
	assert.False(t, claimed, "a deleted file should not be claimable")
	assert.Empty(t, f.objects)
}

func TestClaimConcurrent(t *testing.T) {
	f, b := newFakeS3(t)
	var wins [10]atomic.Int64
	for i := range wins {
		f.objects[strconv.Itoa(i)] = struct{}{}
	}

	var wg sync.WaitGroup
	for i := range wins {
		for range 10 {
			wg.Go(func() {
				claimed, err := b.Claim(t.Context(), strconv.Itoa(i))
				if err != nil {
					t.Error(err)
				}
				if claimed {
					wins[i].Add(1)
				}
			})
		}
	}
	wg.Wait()

	for i := range wins {
		if wins[i].Load() == 0 {
			// Everyone may back off, but the file must stay readable
			claimed, err := b.Claim(t.Context(), strconv.Itoa(i))
			require.NoError(t, err)
			assert.True(t, claimed)
			continue
		}
		assert.Equal(t, int64(1), wins[i].Load())
	}
}

func TestClaimCanceled(t *testing.T) {
	f, b := newFakeS3(t)
	f.objects["file.txt"] = struct{}{}
	f.objects[claimPrefix("file.txt")+"other"] = struct{}{}

	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	claimed, err := b.Claim(ctx, "file.txt")
	assert.False(t, claimed)
	if err != nil {
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	assert.Len(t, f.objects, 2, "canceled claims should be removed")
}

func TestPutUnknownSize(t *testing.T) {
	var parts atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		q := r.URL.Query()
		w.Header().Set("ETag", `"etag"`)
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = io.WriteString(w,
				`<InitiateMultipartUploadResult><UploadId>id</UploadId></InitiateMultipartUploadResult>`,
			)
		case r.Method == http.MethodPost:
			_, _ = io.WriteString(w,
				`<CompleteMultipartUploadResult><Bucket>bucket</Bucket></CompleteMultipartUploadResult>`,
			)
		case q.Has("partNumber"):
			parts.Add(1)
		}
	}))
	t.Cleanup(srv.Close)
	b := newTestBackend(t, srv.URL)

	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	content := bytes.Repeat([]byte("a"), 20*bytefmt.MiB)
	m, err := b.Put(t.Context(), io.MultiReader(bytes.NewReader(content)), "file.txt", 0, backends.PutOptions{})
	require.NoError(t, err)
	runtime.ReadMemStats(&after)

	assert.Equal(t, int64(len(content)), m.Size)
	assert.Equal(t, int64(2), parts.Load())
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(100*bytefmt.MiB))
}

func TestPartSizeFor(t *testing.T) {
	assert.Equal(t, uint64(minPartSize), partSizeFor(0))
	assert.Equal(t, uint64(minPartSize), partSizeFor(4*bytefmt.GiB))
	for _, maxSize := range []int64{minPartSize*maxParts + 1, bytefmt.TiB} {
		got := partSizeFor(maxSize)
		assert.Greater(t, got, uint64(minPartSize))
		assert.GreaterOrEqual(t, got*maxParts, uint64(maxSize))
	}
}

func TestPresignedURLExpiry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	t.Cleanup(srv.Close)

	u, err := newTestBackend(t, srv.URL).GetPresignedURL(t.Context(), "file.txt", "")
	require.NoError(t, err)
	assert.Equal(t, "300", u.Query().Get("X-Amz-Expires"))
}

func TestPublicEndpoint(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	t.Cleanup(srv.Close)

	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")
	b, err := New(t.Context(), "bucket", "us-east-1", srv.URL, "https://s3.example.com", true, bytefmt.GiB)
	require.NoError(t, err)

	u, err := b.GetPresignedURL(t.Context(), "file.txt", "")
	require.NoError(t, err)
	assert.Equal(t, "https", u.Scheme)
	assert.Equal(t, "s3.example.com", u.Host)
	assert.Equal(t, "/bucket/file.txt", u.Path)
	assert.Equal(t, int32(1), requests.Load(), "metadata should come from the main endpoint")

	origin, err := b.PresignedOrigin(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "https://s3.example.com", origin)

	_, err = New(t.Context(), "bucket", "us-east-1", srv.URL, "s3.example.com", true, bytefmt.GiB)
	require.Error(t, err, "endpoint without a scheme")
}
