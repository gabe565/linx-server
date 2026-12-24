package localfs

import (
	"archive/tar"
	"bytes"
	"io"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"

	"gabe565.com/linx-server/internal/backends"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackend_Claim(t *testing.T) {
	b := New(t.TempDir(), t.TempDir())
	_, err := b.Put(t.Context(), strings.NewReader("content"), "test.txt", 0, backends.PutOptions{})
	require.NoError(t, err)

	claimed, err := b.Claim(t.Context(), "test.txt")
	require.NoError(t, err)
	assert.True(t, claimed)

	claimed, err = b.Claim(t.Context(), "test.txt")
	require.NoError(t, err)
	assert.False(t, claimed)

	require.NoError(t, b.Delete(t.Context(), "test.txt"))

	claimed, err = b.Claim(t.Context(), "test.txt")
	require.NoError(t, err)
	assert.False(t, claimed, "a deleted file should not be claimable")

	_, err = b.Put(t.Context(), strings.NewReader("content"), "test.txt", 0, backends.PutOptions{})
	require.NoError(t, err)

	claimed, err = b.Claim(t.Context(), "test.txt")
	require.NoError(t, err)
	assert.True(t, claimed, "claims should be removed with the file")
}

func TestBackend_ArchiveTruncated(t *testing.T) {
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for i := range 20_000 {
		require.NoError(t, w.WriteHeader(&tar.Header{Name: strconv.Itoa(i), Typeflag: tar.TypeReg}))
	}
	require.NoError(t, w.Close())

	b := New(t.TempDir(), t.TempDir())
	_, err := b.Put(t.Context(), &buf, "test.tar", 0, backends.PutOptions{})
	require.NoError(t, err)

	m, err := b.Head(t.Context(), "test.tar")
	require.NoError(t, err)
	assert.NotEmpty(t, m.ArchiveFiles)
	assert.True(t, m.ArchiveTruncated)
}

func readFile(t *testing.T, b Backend, key string) string {
	t.Helper()
	_, f, err := b.Get(t.Context(), key)
	require.NoError(t, err)
	defer func() {
		_ = f.Close()
	}()
	content, err := io.ReadAll(f)
	require.NoError(t, err)
	return string(content)
}

func TestBackend_PutExisting(t *testing.T) {
	b := New(t.TempDir(), t.TempDir())
	_, err := b.Put(t.Context(), strings.NewReader("first"), "test.txt", 0, backends.PutOptions{})
	require.NoError(t, err)

	src := strings.NewReader("second")
	_, err = b.Put(t.Context(), src, "test.txt", 0, backends.PutOptions{})
	require.ErrorIs(t, err, backends.ErrExists)
	assert.Equal(t, 6, src.Len(), "source should not be read, so it can be retried")
	assert.Equal(t, "first", readFile(t, b, "test.txt"))

	m, err := b.Put(t.Context(), strings.NewReader("second"), "test.txt", 0, backends.PutOptions{Overwrite: true})
	require.NoError(t, err)
	assert.Equal(t, int64(6), m.Size)
	assert.Equal(t, "second", readFile(t, b, "test.txt"))
}

func TestBackend_FailedOverwriteKeepsFile(t *testing.T) {
	b := New(t.TempDir(), t.TempDir())
	_, err := b.Put(t.Context(), strings.NewReader("first"), "test.txt", 0, backends.PutOptions{DeleteKey: "key"})
	require.NoError(t, err)

	r := io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF))
	_, err = b.Put(t.Context(), r, "test.txt", 0, backends.PutOptions{Overwrite: true})
	require.Error(t, err)

	assert.Equal(t, "first", readFile(t, b, "test.txt"))
	m, err := b.Head(t.Context(), "test.txt")
	require.NoError(t, err)
	assert.Equal(t, "key", m.DeleteKey)

	files, err := os.ReadDir(b.filesPath)
	require.NoError(t, err)
	assert.Len(t, files, 1, "temporary files should be removed")
}
