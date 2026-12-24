package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/helpers"
	"gabe565.com/linx-server/internal/util"
	"gabe565.com/utils/bytefmt"
	"github.com/dchest/uniuri"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

var (
	_ backends.ListBackend      = Backend{}
	_ backends.PresignedBackend = Backend{}
)

const (
	minPartSize = 16 * bytefmt.MiB
	maxParts    = 10000

	// Presigned URLs can't be revoked if a file is later protected, so keep this short.
	presignedExpiry = 5 * time.Minute

	claimAttempts = 5
	claimBackoff  = 100 * time.Millisecond
)

type Backend struct {
	bucket string
	client *minio.Client
	// presignClient signs URLs for browsers, which may need a different endpoint.
	presignClient *minio.Client
	partSize      uint64
}

// isClaim reports whether key names a claim. Claims share the bucket with
// uploads, so they must be hidden from requests.
func isClaim(key string) bool {
	return strings.HasPrefix(key, backends.ClaimPrefix)
}

// claimPrefix returns the prefix of all claims on a file.
func claimPrefix(key string) string {
	return backends.ClaimPrefix + key + "/"
}

// Claim saves a uniquely named object, then succeeds if it's the only claim.
// Conditional writes would be simpler, but not all S3 providers support them.
func (b Backend) Claim(ctx context.Context, key string) (bool, error) {
	for attempt := range claimAttempts {
		if attempt != 0 {
			// Wait a random time, since simultaneous claims all fail
			wait := rand.N(claimBackoff << attempt) //nolint:gosec
			select {
			case <-time.After(wait):
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}

		claimKey := claimPrefix(key) + uniuri.New()
		claimed, err := b.tryClaim(ctx, key, claimKey)
		if claimed {
			return true, nil
		}
		if err := errors.Join(err, b.releaseClaim(ctx, claimKey)); err != nil {
			return false, err
		}

		// The file is gone once the winner finishes
		if exists, err := b.Exists(ctx, key); err != nil || !exists {
			return false, err
		}
	}
	return false, nil
}

func (b Backend) tryClaim(ctx context.Context, key, claimKey string) (bool, error) {
	if _, err := b.client.PutObject(
		ctx, b.bucket, claimKey, bytes.NewReader(nil), 0, minio.PutObjectOptions{},
	); err != nil {
		return false, err
	}

	claims, err := b.listClaims(ctx, claimPrefix(key))
	if err != nil || len(claims) != 1 || claims[0] != claimKey {
		return false, err
	}

	// Claims are removed after the file is deleted, so it may already be gone
	return b.Exists(ctx, key)
}

// releaseClaim runs even if ctx is canceled, since a leftover claim would block the file.
func (b Backend) releaseClaim(ctx context.Context, claimKey string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
	defer cancel()
	return b.client.RemoveObject(ctx, b.bucket, claimKey, minio.RemoveObjectOptions{})
}

func (b Backend) listClaims(ctx context.Context, prefix string) ([]string, error) {
	var claims []string
	for item := range b.client.ListObjectsIter(ctx, b.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if item.Err != nil {
			return nil, item.Err
		}
		claims = append(claims, item.Key)
	}
	return claims, nil
}

func (b Backend) Delete(ctx context.Context, key string) error {
	if isClaim(key) {
		return backends.ErrNotFound
	}
	if err := b.client.RemoveObject(ctx, b.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return err
	}

	claims, err := b.listClaims(ctx, claimPrefix(key))
	for _, claim := range claims {
		err = errors.Join(err, b.client.RemoveObject(ctx, b.bucket, claim, minio.RemoveObjectOptions{}))
	}
	if err != nil {
		// The file itself was deleted, so this isn't a failure
		slog.Warn("Failed to remove burn-after-read claims", "path", key, "error", err)
	}
	return nil
}

func (b Backend) Exists(ctx context.Context, key string) (bool, error) {
	if isClaim(key) {
		return false, nil
	}
	_, err := b.client.StatObject(ctx, b.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (b Backend) Head(ctx context.Context, key string) (backends.Metadata, error) {
	if isClaim(key) {
		return backends.Metadata{}, backends.ErrNotFound
	}
	info, err := b.client.StatObject(ctx, b.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return backends.Metadata{}, backends.ErrNotFound
		}
		return backends.Metadata{}, err
	}

	return unmapMetadata(info)
}

func (b Backend) Get(ctx context.Context, key string) (backends.Metadata, io.ReadCloser, error) {
	if isClaim(key) {
		return backends.Metadata{}, nil, backends.ErrNotFound
	}
	obj, err := b.client.GetObject(ctx, b.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return backends.Metadata{}, nil, backends.ErrNotFound
		}
		return backends.Metadata{}, nil, err
	}

	info, err := obj.Stat()
	if err != nil {
		_ = obj.Close()
		return backends.Metadata{}, nil, err
	}

	m, err := unmapMetadata(info)
	if err != nil {
		_ = obj.Close()
		return backends.Metadata{}, nil, err
	}

	return m, obj, nil
}

func (b Backend) GetPresignedURL(ctx context.Context, key, contentDisposition string) (*url.URL, error) {
	meta, err := b.Head(ctx, key)
	if err != nil {
		return nil, err
	}

	if meta.Salt == "" {
		switch {
		case meta.AccessKey != "":
			return nil, fmt.Errorf("%w: legacy access key", backends.ErrPresignedUnsupported)
		case meta.DeleteKey != "":
			return nil, fmt.Errorf("%w: legacy delete key", backends.ErrPresignedUnsupported)
		}
	}

	var reqParams url.Values
	if contentDisposition != "" {
		reqParams = url.Values{"response-content-disposition": []string{contentDisposition}}
	}

	expires := presignedExpiry
	if !meta.Expiry.IsZero() {
		expires = min(expires, time.Until(meta.Expiry))
	}

	u, err := b.presignClient.PresignedGetObject(ctx, b.bucket, key, expires, reqParams)
	if err != nil {
		return nil, err
	}
	return u, nil
}

func (b Backend) ServeFile(key string, w http.ResponseWriter, r *http.Request) error {
	obj, err := b.client.GetObject(r.Context(), b.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		if minio.ToErrorResponse(err).StatusCode == http.StatusNotFound {
			return backends.ErrNotFound
		}
		return err
	}
	defer func() {
		_ = obj.Close()
	}()

	var mod time.Time
	if stat, err := obj.Stat(); err == nil {
		mod = stat.LastModified
	}

	http.ServeContent(w, r, key, mod, obj)
	return nil
}

func (b Backend) Put(
	ctx context.Context,
	r io.Reader,
	key string,
	size int64,
	opts backends.PutOptions,
) (backends.Metadata, error) {
	var m backends.Metadata

	mime, r, err := helpers.DetectMimetype(r)
	if err != nil {
		return m, err
	}

	if size == 0 {
		size = -1
	}

	m = backends.Metadata{
		OriginalName:  opts.OriginalName,
		DeleteKey:     opts.DeleteKey,
		AccessKey:     opts.AccessKey,
		Salt:          opts.Salt,
		Mimetype:      mime.String(),
		Expiry:        opts.Expiry,
		BurnAfterRead: opts.BurnAfterRead,
	}

	putOpts := minio.PutObjectOptions{
		ContentType:        m.Mimetype,
		ContentDisposition: util.EncodeContentDisposition("attachment", m.OriginalName),
		UserMetadata:       mapMetadata(m),
	}
	if size < 0 {
		// The default part size for unknown sizes buffers over 500 MiB
		putOpts.PartSize = b.partSize
	}

	info, err := b.client.PutObject(ctx, b.bucket, key, r, size, putOpts)
	if err != nil {
		if _, ok := errors.AsType[*url.Error](err); ok && strings.Contains(err.Error(), "ContentLength=") &&
			strings.Contains(err.Error(), "with Body length") {
			err = fmt.Errorf("%w: %w", backends.ErrSizeMismatch, err)
		}
	}

	m.Size = info.Size
	m.Checksum = info.ETag

	return m, err
}

func (b Backend) PutMetadata(ctx context.Context, key string, m backends.Metadata) error {
	src := minio.CopySrcOptions{Bucket: b.bucket, Object: key}
	dst := minio.CopyDestOptions{
		Bucket:          b.bucket,
		Object:          key,
		ReplaceMetadata: true,
		UserMetadata:    mapMetadata(m),
	}
	_, err := b.client.CopyObject(ctx, dst, src)
	return err
}

func (b Backend) Size(ctx context.Context, key string) (int64, error) {
	info, err := b.client.StatObject(ctx, b.bucket, key, minio.StatObjectOptions{})
	if err != nil {
		return 0, err
	}
	return info.Size, nil
}

func (b Backend) List(ctx context.Context) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		for item := range b.client.ListObjectsIter(ctx, b.bucket, minio.ListObjectsOptions{Recursive: true}) {
			if item.Err != nil {
				yield("", item.Err)
				return
			}

			if isClaim(item.Key) {
				continue
			}

			if !yield(item.Key, nil) {
				return
			}
		}
	}
}

func (b Backend) PresignedOrigin(ctx context.Context) (string, error) {
	u, err := b.presignClient.PresignedGetObject(ctx, b.bucket, "_probe", time.Minute, nil)
	if err != nil {
		return "", err
	}
	return u.Scheme + "://" + u.Host, nil
}

func New(
	_ context.Context,
	bucket, region, endpoint, publicEndpoint string,
	forcePathStyle bool,
	maxSize int64,
) (Backend, error) {
	client, err := newClient(endpoint, region, forcePathStyle)
	if err != nil {
		return Backend{}, err
	}

	presignClient := client
	if publicEndpoint != "" {
		presignClient, err = newClient(publicEndpoint, region, forcePathStyle)
		if err != nil {
			return Backend{}, fmt.Errorf("invalid public endpoint: %w", err)
		}
	}

	return Backend{
		bucket:        bucket,
		client:        client,
		presignClient: presignClient,
		partSize:      partSizeFor(maxSize),
	}, nil
}

func newClient(endpoint, region string, forcePathStyle bool) (*minio.Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, err
	}

	opts := &minio.Options{
		Creds: credentials.NewChainCredentials([]credentials.Provider{
			&credentials.EnvAWS{},
			&credentials.IAM{},
		}),
		Secure: u.Scheme == "https",
		Region: region,
	}
	if forcePathStyle {
		opts.BucketLookup = minio.BucketLookupPath
	}

	return minio.New(u.Host, opts)
}

// partSizeFor returns the smallest part size that fits maxSize in one upload.
func partSizeFor(maxSize int64) uint64 {
	return uint64(max(minPartSize, (maxSize+maxParts-1)/maxParts))
}
