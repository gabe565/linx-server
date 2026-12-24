package s3

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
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
	b, err := New(t.Context(), "bucket", "us-east-1", endpoint, true, 4*bytefmt.GiB)
	require.NoError(t, err)
	return b
}

func TestClaimIsHidden(t *testing.T) {
	var mu sync.Mutex
	objects := make(map[string]struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		mu.Lock()
		defer mu.Unlock()
		_, exists := objects[r.URL.Path]
		switch {
		case r.Method == http.MethodDelete:
			delete(objects, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		case r.Method != http.MethodPut && !exists:
			w.WriteHeader(http.StatusNotFound)
			return
		case r.Method == http.MethodPut && exists && r.Header.Get("If-None-Match") == "*":
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		case r.Method == http.MethodPut:
			objects[r.URL.Path] = struct{}{}
		}
		w.Header().Set("ETag", `"etag"`)
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
	}))
	t.Cleanup(srv.Close)
	b := newTestBackend(t, srv.URL)

	const key, claimKey = "file.txt", backends.ClaimPrefix + "file.txt"
	_, err := b.Put(t.Context(), strings.NewReader("content"), key, 7, backends.PutOptions{BurnAfterRead: true})
	require.NoError(t, err)
	claimed, err := b.Claim(t.Context(), key)
	require.NoError(t, err)
	require.True(t, claimed)

	_, err = b.Head(t.Context(), claimKey)
	require.ErrorIs(t, err, backends.ErrNotFound)
	_, _, err = b.Get(t.Context(), claimKey)
	require.ErrorIs(t, err, backends.ErrNotFound)
	exists, err := b.Exists(t.Context(), claimKey)
	require.NoError(t, err)
	assert.False(t, exists)
	require.ErrorIs(t, b.Delete(t.Context(), claimKey), backends.ErrNotFound)

	claimed, err = b.Claim(t.Context(), key)
	require.NoError(t, err)
	assert.False(t, claimed, "claim should still be held")

	require.NoError(t, b.Delete(t.Context(), key))
	assert.Empty(t, objects, "deleting the file should release its claim")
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
