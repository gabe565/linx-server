package helpers

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func writeTarEntry(t *testing.T, w *tar.Writer, name string, size int64) {
	t.Helper()
	require.NoError(t, w.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Size: size}))
	_, err := io.CopyN(w, zeroReader{}, size)
	require.NoError(t, err)
}

func createTar(t *testing.T, compress bool, write func(w *tar.Writer)) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	var out io.Writer = &buf
	if compress {
		gz := gzip.NewWriter(&buf)
		defer func() {
			_ = gz.Close()
		}()
		out = gz
	}
	w := tar.NewWriter(out)
	write(w)
	require.NoError(t, w.Close())
	if gz, ok := out.(*gzip.Writer); ok {
		require.NoError(t, gz.Close())
	}
	return bytes.NewReader(buf.Bytes())
}

func createZip(t *testing.T, names ...string) *bytes.Reader {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		_, err := w.CreateHeader(&zip.FileHeader{Name: name})
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return bytes.NewReader(buf.Bytes())
}

func TestListArchiveFiles(t *testing.T) {
	const tarType, gzipType, zipType = "application/x-tar", "application/gzip", "application/zip"

	twoFiles := func(w *tar.Writer) {
		writeTarEntry(t, w, "b.txt", 10)
		writeTarEntry(t, w, "a.txt", 10)
	}
	manyFiles := func(w *tar.Writer) {
		for i := range maxArchiveFiles + 10 {
			writeTarEntry(t, w, fmt.Sprintf("%06d", i), 0)
		}
	}
	longNames := func(w *tar.Writer) {
		for i := range 20 {
			writeTarEntry(t, w, fmt.Sprintf("%02d", i)+strings.Repeat("a", maxArchiveNameBytes/10), 0)
		}
	}

	t.Run("lists sorted files", func(t *testing.T) {
		for mimetype, r := range map[string]*bytes.Reader{
			tarType:  createTar(t, false, twoFiles),
			gzipType: createTar(t, true, twoFiles),
			zipType:  createZip(t, "b.txt", "a.txt"),
		} {
			files, truncated, err := ListArchiveFiles(mimetype, r.Size(), r)
			require.NoError(t, err, mimetype)
			assert.False(t, truncated, mimetype)
			assert.Equal(t, []string{"a.txt", "b.txt"}, files, mimetype)
		}
	})

	t.Run("limits entries", func(t *testing.T) {
		names := make([]string, maxArchiveFiles+10)
		for i := range names {
			names[i] = fmt.Sprintf("%06d", i)
		}
		for mimetype, r := range map[string]*bytes.Reader{
			tarType:  createTar(t, false, manyFiles),
			gzipType: createTar(t, true, manyFiles),
			zipType:  createZip(t, names...),
		} {
			files, truncated, err := ListArchiveFiles(mimetype, r.Size(), r)
			require.NoError(t, err, mimetype)
			assert.True(t, truncated, mimetype)
			assert.Len(t, files, maxArchiveFiles, mimetype)
		}
	})

	t.Run("limits total name length", func(t *testing.T) {
		for mimetype, r := range map[string]*bytes.Reader{
			tarType:  createTar(t, false, longNames),
			gzipType: createTar(t, true, longNames),
		} {
			files, truncated, err := ListArchiveFiles(mimetype, r.Size(), r)
			require.NoError(t, err, mimetype)
			assert.True(t, truncated, mimetype)
			assert.NotEmpty(t, files, mimetype)
			assert.LessOrEqual(t, len(strings.Join(files, "")), maxArchiveNameBytes, mimetype)
		}
	})

	t.Run("limits decompressed size", func(t *testing.T) {
		r := createTar(t, true, func(w *tar.Writer) {
			writeTarEntry(t, w, "bomb", maxDecompressedBytes)
			writeTarEntry(t, w, "after", 0)
		})
		files, truncated, err := ListArchiveFiles(gzipType, r.Size(), r)
		require.NoError(t, err)
		assert.True(t, truncated)
		assert.Equal(t, []string{"bomb"}, files)
	})

	t.Run("limits zip directory size", func(t *testing.T) {
		names := make([]string, maxZipReadBytes/1000)
		for i := range names {
			names[i] = fmt.Sprintf("%06d", i) + strings.Repeat("a", 1000)
		}
		r := createZip(t, names...)
		files, truncated, err := ListArchiveFiles(zipType, r.Size(), r)
		require.NoError(t, err)
		assert.True(t, truncated)
		assert.Empty(t, files)
	})

	t.Run("does not report corrupt archives as truncated", func(t *testing.T) {
		r := createTar(t, true, twoFiles)
		b := make([]byte, r.Size()/2)
		_, err := io.ReadFull(r, b)
		require.NoError(t, err)
		_, truncated, err := ListArchiveFiles(gzipType, int64(len(b)), bytes.NewReader(b))
		require.Error(t, err)
		assert.False(t, truncated)
	})
}
