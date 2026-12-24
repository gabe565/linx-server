package migrate

import (
	"io"
	"strings"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/backends/localfs"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMigrateUpload(t *testing.T) {
	const key = "test.txt"
	src := localfs.New(t.TempDir(), t.TempDir())
	dst := localfs.New(t.TempDir(), t.TempDir())

	_, err := src.Put(t.Context(), strings.NewReader("content"), key, 0, backends.PutOptions{
		OriginalName:  "original.txt",
		Expiry:        time.Now().Add(time.Hour),
		DeleteKey:     "delete",
		AccessKey:     "access",
		Salt:          "salt",
		BurnAfterRead: true,
	})
	require.NoError(t, err)
	want, err := src.Head(t.Context(), key)
	require.NoError(t, err)

	// Migrations can be repeated
	for range 2 {
		require.NoError(t, migrateUpload(t.Context(), src, dst, key))
	}

	got, r, err := dst.Get(t.Context(), key)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.Close() })
	content, err := io.ReadAll(r)
	require.NoError(t, err)
	assert.Equal(t, "content", string(content))

	want.ModTime, got.ModTime = time.Time{}, time.Time{}
	assert.Equal(t, want, got)
}
