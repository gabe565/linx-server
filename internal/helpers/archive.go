package helpers

import (
	"archive/tar"
	"archive/zip"
	"compress/bzip2"
	"compress/gzip"
	"errors"
	"io"
	"slices"

	"gabe565.com/utils/bytefmt"
)

const (
	maxArchiveFiles      = 1_000
	maxArchiveNameBytes  = 256 * bytefmt.KiB
	maxDecompressedBytes = 256 * bytefmt.MiB
	maxZipReadBytes      = 8 * bytefmt.MiB
)

var errArchiveTooLarge = errors.New("archive directory too large")

type ReadSeekerAt interface {
	io.Reader
	io.Seeker
	io.ReaderAt
}

// ListArchiveFiles returns the sorted file names in an archive,
// and whether the list was truncated by the listing limits.
func ListArchiveFiles(mimetype string, size int64, r ReadSeekerAt) ([]string, bool, error) {
	var list archiveList
	var err error
	switch mimetype {
	case "application/x-tar":
		err = list.addTar(r)
	case "application/gzip", "application/x-gzip":
		var gzf *gzip.Reader
		if gzf, err = gzip.NewReader(r); err == nil {
			err = list.addCompressedTar(gzf)
		}
	case "application/x-bzip", "application/x-bzip2":
		err = list.addCompressedTar(bzip2.NewReader(r))
	case "application/zip":
		err = list.addZip(r, size)
	}

	slices.Sort(list.files)
	return list.files, list.truncated, err
}

type archiveList struct {
	files     []string
	nameBytes int
	truncated bool
}

// add reports whether the name fit within the limits.
func (l *archiveList) add(name string) bool {
	if len(l.files) >= maxArchiveFiles || l.nameBytes+len(name) > maxArchiveNameBytes {
		l.truncated = true
		return false
	}
	l.files = append(l.files, name)
	l.nameBytes += len(name)
	return true
}

func (l *archiveList) addTar(r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if (hdr.Typeflag == tar.TypeDir || hdr.Typeflag == tar.TypeReg) && !l.add(hdr.Name) {
			return nil
		}
	}
}

func (l *archiveList) addCompressedTar(r io.Reader) error {
	lr := &io.LimitedReader{R: r, N: maxDecompressedBytes}
	err := l.addTar(lr)
	if lr.N <= 0 {
		l.truncated = true
		return nil
	}
	return err
}

func (l *archiveList) addZip(r io.ReaderAt, size int64) error {
	// zip.NewReader loads every directory entry into memory.
	zf, err := zip.NewReader(&limitedReaderAt{r: r, remaining: maxZipReadBytes}, size)
	if err != nil {
		if errors.Is(err, errArchiveTooLarge) {
			l.truncated = true
			return nil
		}
		return err
	}
	for _, f := range zf.File {
		if !l.add(f.Name) {
			break
		}
	}
	return nil
}

// limitedReaderAt fails once more than the remaining bytes are read.
type limitedReaderAt struct {
	r         io.ReaderAt
	remaining int64
}

func (l *limitedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) > l.remaining {
		return 0, errArchiveTooLarge
	}
	n, err := l.r.ReadAt(p, off)
	l.remaining -= int64(n)
	return n, err
}
