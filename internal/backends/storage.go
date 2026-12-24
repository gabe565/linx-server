package backends

import (
	"context"
	"errors"
	"io"
	"iter"
	"net/http"
	"net/url"
	"time"
)

type StorageBackend interface {
	// Claim reports whether this is the first claim on a burn-after-read file
	// that still exists.
	Claim(ctx context.Context, key string) (bool, error)
	Delete(ctx context.Context, key string) error
	Exists(ctx context.Context, key string) (bool, error)
	Head(ctx context.Context, key string) (Metadata, error)
	Get(ctx context.Context, key string) (Metadata, io.ReadCloser, error)
	Put(ctx context.Context, r io.Reader, key string, size int64, opts PutOptions) (Metadata, error)
	PutMetadata(ctx context.Context, key string, m Metadata) error
	ServeFile(key string, w http.ResponseWriter, r *http.Request) error
	Size(ctx context.Context, key string) (int64, error)
}

type ListBackend interface {
	StorageBackend
	List(ctx context.Context) iter.Seq2[string, error]
}

type PresignedBackend interface {
	StorageBackend
	PresignedOrigin(ctx context.Context) (string, error)
	GetPresignedURL(ctx context.Context, key, contentDisposition string) (*url.URL, error)
}

type PutOptions struct {
	OriginalName  string
	Expiry        time.Time
	DeleteKey     string
	AccessKey     string
	Salt          string
	BurnAfterRead bool
	// Overwrite allows replacing an existing file. Only local storage enforces this,
	// since not all S3 providers support conditional writes.
	Overwrite bool
}

// ClaimPrefix is prepended to a key to name its burn-after-read claim.
// Filenames can't start with a dot, so claims never collide with uploads.
const ClaimPrefix = ".burn-"

var (
	ErrNotFound = errors.New("file not found")
	// ErrExists is returned before the source is read, so the upload can be retried.
	ErrExists               = errors.New("file already exists")
	ErrFileEmpty            = errors.New("empty file")
	ErrSizeMismatch         = errors.New("size mismatch")
	ErrPresignedUnsupported = errors.New("file does not support signed URLs")
)
