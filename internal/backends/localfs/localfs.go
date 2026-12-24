package localfs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"iter"
	"net/http"
	"os"
	"strings"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/helpers"
	"github.com/dchest/uniuri"
)

var _ backends.ListBackend = Backend{}

// tempPrefix names files that are still being written. Uploads can't start with a dot.
const tempPrefix = ".tmp-"

type Backend struct {
	metaPath  string
	filesPath string
}

type MetadataJSON struct {
	OriginalName     string          `json:"original_name,omitzero"`
	DeleteKey        string          `json:"delete_key"`
	AccessKey        string          `json:"access_key,omitzero"`
	Salt             string          `json:"salt,omitzero"`
	Sha256sum        string          `json:"sha256sum,omitzero"`
	Checksum         string          `json:"checksum"`
	Mimetype         string          `json:"mimetype"`
	Expiry           backends.Expiry `json:"expiry,omitzero"`
	ArchiveFiles     []string        `json:"archive_files,omitzero"`
	ArchiveTruncated bool            `json:"archive_truncated,omitzero"`
	BurnAfterRead    bool            `json:"burn_after_read,omitzero"`
}

func (b Backend) Claim(ctx context.Context, key string) (bool, error) {
	metaRoot, err := os.OpenRoot(b.metaPath)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = metaRoot.Close()
	}()

	claimKey := backends.ClaimPrefix + key
	f, err := metaRoot.OpenFile(claimKey, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return false, nil
		}
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}

	// A previous claim may have been released after the file was deleted
	if exists, err := b.Exists(ctx, key); err != nil || !exists {
		return false, errors.Join(err, metaRoot.Remove(claimKey))
	}
	return true, nil
}

func (b Backend) Delete(_ context.Context, key string) error {
	metaRoot, err := os.OpenRoot(b.metaPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = metaRoot.Close()
	}()

	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	metaErr := metaRoot.Remove(key + ".json")
	if metaErr != nil {
		if errOldPath := metaRoot.Remove(key); errOldPath == nil {
			metaErr = nil
		}
	}

	filesErr := filesRoot.Remove(key)
	var claimErr error
	if filesErr == nil || errors.Is(filesErr, fs.ErrNotExist) {
		if claimErr = metaRoot.Remove(backends.ClaimPrefix + key); errors.Is(claimErr, fs.ErrNotExist) {
			claimErr = nil
		}
	}

	return errors.Join(filesErr, metaErr, claimErr)
}

func (b Backend) Exists(_ context.Context, key string) (bool, error) {
	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return false, err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	if _, err := filesRoot.Stat(key); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b Backend) Head(_ context.Context, key string) (backends.Metadata, error) {
	var metadata backends.Metadata

	metaRoot, err := os.OpenRoot(b.metaPath)
	if err != nil {
		return metadata, err
	}
	defer func() {
		_ = metaRoot.Close()
	}()

	f, err := metaRoot.Open(key + ".json")
	if err != nil {
		if f, err = metaRoot.Open(key); err != nil {
			if os.IsNotExist(err) {
				return metadata, backends.ErrNotFound
			}
			return metadata, backends.ErrBadMetadata
		}
	}
	defer func() {
		_ = f.Close()
	}()

	var mjson MetadataJSON
	if err := json.NewDecoder(f).Decode(&mjson); err != nil {
		return metadata, backends.ErrBadMetadata
	}

	metadata.OriginalName = mjson.OriginalName
	metadata.DeleteKey = mjson.DeleteKey
	metadata.AccessKey = mjson.AccessKey
	metadata.Salt = mjson.Salt
	metadata.Mimetype = mjson.Mimetype
	metadata.ArchiveFiles = mjson.ArchiveFiles
	metadata.ArchiveTruncated = mjson.ArchiveTruncated
	metadata.Checksum = mjson.Checksum
	if metadata.Checksum == "" {
		metadata.Checksum = mjson.Sha256sum
	}
	metadata.Expiry = time.Time(mjson.Expiry)
	metadata.BurnAfterRead = mjson.BurnAfterRead

	if stat, err := f.Stat(); err == nil {
		metadata.ModTime = stat.ModTime()
	}

	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return metadata, err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	fileStat, err := filesRoot.Stat(key)
	if err != nil {
		return metadata, err
	}
	metadata.Size = fileStat.Size()

	return metadata, nil
}

func (b Backend) Get(ctx context.Context, key string) (backends.Metadata, io.ReadCloser, error) {
	metadata, err := b.Head(ctx, key)
	if err != nil {
		return metadata, nil, err
	}

	f, err := os.OpenInRoot(b.filesPath, key)
	return metadata, f, err
}

func (b Backend) ServeFile(key string, w http.ResponseWriter, r *http.Request) error {
	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	http.ServeFileFS(w, r, filesRoot.FS(), key)
	return nil
}

func (b Backend) writeMetadata(key string, metadata backends.Metadata) error {
	mjson := MetadataJSON{
		OriginalName:     metadata.OriginalName,
		DeleteKey:        metadata.DeleteKey,
		AccessKey:        metadata.AccessKey,
		Salt:             metadata.Salt,
		Mimetype:         metadata.Mimetype,
		ArchiveFiles:     metadata.ArchiveFiles,
		ArchiveTruncated: metadata.ArchiveTruncated,
		Checksum:         metadata.Checksum,
		Expiry:           backends.Expiry(metadata.Expiry),
		BurnAfterRead:    metadata.BurnAfterRead,
	}

	metaRoot, err := os.OpenRoot(b.metaPath)
	if err != nil {
		return err
	}
	defer func() {
		_ = metaRoot.Close()
	}()

	return writeAtomic(metaRoot, key+".json", func(f *os.File) error {
		//nolint:gosec // Metadata includes user-provided fields and hashed keys by design.
		return json.NewEncoder(f).Encode(mjson)
	})
}

// writeAtomic replaces a file only after write succeeds.
func writeAtomic(root *os.Root, name string, write func(f *os.File) error) error {
	tmp := tempPrefix + uniuri.New()
	f, err := root.OpenFile(tmp, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	defer func() {
		_ = f.Close()
		_ = root.Remove(tmp)
	}()

	if err := write(f); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func (b Backend) Put(
	ctx context.Context,
	r io.Reader,
	key string,
	size int64,
	opts backends.PutOptions,
) (backends.Metadata, error) {
	var m backends.Metadata

	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return m, err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	write := func(f *os.File) error {
		if m, err = b.writeFile(f, r, size, opts); err != nil {
			return err
		}
		// Written before the new content is visible, so that any new access key applies to it
		return b.writeMetadata(key, m)
	}
	if opts.Overwrite {
		err := writeAtomic(filesRoot, key, write)
		return m, err
	}

	f, err := filesRoot.OpenFile(key, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return m, backends.ErrExists
		}
		return m, err
	}
	if err := errors.Join(write(f), f.Close()); err != nil {
		_ = b.Delete(ctx, key)
		return m, err
	}
	return m, nil
}

func (b Backend) writeFile(
	f *os.File, r io.Reader, size int64, opts backends.PutOptions,
) (backends.Metadata, error) {
	m, err := helpers.GenerateMetadata(io.TeeReader(r, f))
	if err != nil {
		return m, err
	}

	switch {
	case m.Size == 0:
		return m, backends.ErrFileEmpty
	case size > 0 && m.Size != size:
		return m, backends.ErrSizeMismatch
	}

	m.OriginalName = opts.OriginalName
	m.Expiry = opts.Expiry
	m.DeleteKey = opts.DeleteKey
	m.AccessKey = opts.AccessKey
	m.Salt = opts.Salt
	m.BurnAfterRead = opts.BurnAfterRead

	if _, err := f.Seek(0, io.SeekStart); err == nil {
		m.ArchiveFiles, m.ArchiveTruncated, _ = helpers.ListArchiveFiles(m.Mimetype, m.Size, f)
	}
	return m, nil
}

func (b Backend) PutMetadata(_ context.Context, key string, m backends.Metadata) error {
	return b.writeMetadata(key, m)
}

func (b Backend) Size(_ context.Context, key string) (int64, error) {
	filesRoot, err := os.OpenRoot(b.filesPath)
	if err != nil {
		return 0, err
	}
	defer func() {
		_ = filesRoot.Close()
	}()

	fileInfo, err := filesRoot.Stat(key)
	if err != nil {
		return 0, err
	}
	return fileInfo.Size(), nil
}

func (b Backend) List(_ context.Context) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		files, err := os.ReadDir(b.filesPath)
		if err != nil {
			yield("", err)
			return
		}

		for _, file := range files {
			if file.IsDir() || strings.HasPrefix(file.Name(), tempPrefix) {
				continue
			}
			if !yield(file.Name(), nil) {
				return
			}
		}
	}
}

func New(metaPath string, filesPath string) Backend {
	return Backend{
		metaPath:  metaPath,
		filesPath: filesPath,
	}
}
