package s3

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/utils/bytefmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
	t.Setenv("AWS_ACCESS_KEY_ID", "test")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "test")

	const maxSize = 4 * bytefmt.GiB
	b, err := New(t.Context(), "bucket", "us-east-1", srv.URL, true, time.Hour, maxSize)
	require.NoError(t, err)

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
