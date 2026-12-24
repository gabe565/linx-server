package handlers

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"gabe565.com/linx-server/assets"
	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/config"
	"gabe565.com/linx-server/internal/csp"
	"gabe565.com/linx-server/internal/csrf"
	"gabe565.com/linx-server/internal/headers"
	"gabe565.com/linx-server/internal/template"
	"gabe565.com/linx-server/internal/util"
	"github.com/go-chi/chi/v5"
)

//nolint:gochecknoglobals
var FileCSP = csp.CSP{
	"default-src":     {csp.None},
	"img-src":         {csp.Self},
	"object-src":      {csp.Self},
	"media-src":       {csp.Self},
	"style-src":       {csp.Self, csp.UnsafeInline},
	"frame-ancestors": {csp.Self},
	"form-action":     {csp.None},
}.String()

func FileServeHandler(w http.ResponseWriter, r *http.Request) {
	fileName := chi.URLParam(r, "name")

	metadata, err := CheckFile(r.Context(), fileName)
	if err != nil {
		if errors.Is(err, backends.ErrNotFound) {
			ErrorMsg(w, r, http.StatusNotFound, "File not found")
		} else {
			slog.Error("Corrupt metadata", "path", fileName, "error", err)
			ErrorMsg(w, r, http.StatusInternalServerError, "Corrupt metadata")
		}
		return
	}

	if src, err := CheckAccessKey(r, &metadata); err != nil {
		// remove invalid cookie
		if src == AccessKeySourceCookie {
			SetAccessKeyCookies(w, r, fileName, "", time.Time{})
		}
		Error(w, r, http.StatusUnauthorized)
		return
	}

	if !config.Default.AllowHotlink {
		referer := r.Header.Get("Referer")
		ok := referer == ""

		if !ok {
			got, _ := url.Parse(referer)
			want := headers.GetSiteURL(r)

			if ok = csrf.SameOrigin(got, want); !ok {
				for _, allowed := range config.Default.AllowReferrers {
					want, err := url.Parse(allowed)
					if err != nil {
						slog.Error("Failed to parse allowed referrer", "referrer", allowed, "error", err)
						continue
					}

					if csrf.SameOrigin(got, want) {
						ok = true
						break
					}
				}
			}
		}

		if !ok {
			//nolint:gosec // GetFileURL builds a same-origin URL from the configured site URL.
			http.Redirect(w, r, headers.GetFileURL(r, fileName).String(), http.StatusSeeOther)
			return
		}
	}

	dlName := cmp.Or(metadata.OriginalName, fileName)
	if r.URL.Query().Has("download") && !IsDirectUA(r) {
		disposition := util.EncodeContentDisposition("attachment", dlName)
		if u, ok := presignedURL(r.Context(), fileName, metadata, disposition); ok {
			w.Header().Set("Cache-Control", "no-store")
			//nolint:gosec // The URL is signed by the storage backend.
			http.Redirect(w, r, u.String(), http.StatusFound)
			return
		}
	}

	w.Header().Set("Content-Security-Policy", FileCSP)
	w.Header().Set("Referrer-Policy", config.Default.Header.FileReferrerPolicy)

	w.Header().Set("Content-Type", inertMimetype(metadata.Mimetype))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(metadata.Size, 10))
	switch {
	case metadata.BurnAfterRead:
		w.Header().Set("Cache-Control", "no-store")
	case metadata.AccessKey != "" || config.Default.Auth.File != "" || config.Default.Auth.RemoteFile != "":
		w.Header().Set("ETag", metadata.Etag())
		w.Header().Set("Cache-Control", "private, no-cache")
	default:
		w.Header().Set("ETag", metadata.Etag())
		w.Header().Set("Cache-Control", "public, no-cache")
	}

	if metadata.BurnAfterRead && r.Method != http.MethodHead {
		claimed, err := config.StorageBackend.Claim(r.Context(), fileName)
		if err != nil {
			slog.Error("Failed to claim burn-after-read file", "path", fileName, "error", err)
			Error(w, r, http.StatusInternalServerError)
			return
		}
		if !claimed {
			ErrorMsg(w, r, http.StatusNotFound, "File not found")
			return
		}
		prepareBurnRequest(r)
		defer Burn(r.Context(), fileName)
	}

	if r.URL.Query().Has("download") || IsDirectUA(r) {
		w.Header().Set("Content-Disposition", util.EncodeContentDisposition("attachment", dlName))
	}

	if err := config.StorageBackend.ServeFile(fileName, w, r); err != nil {
		slog.Error("Failed to serve file", "path", fileName, "error", err)
		Error(w, r, http.StatusInternalServerError)
		return
	}
}

// inertMimetype replaces script types so that uploads can't be loaded as scripts.
// This must be used with nosniff, otherwise browsers also run other text types.
func inertMimetype(mimetype string) string {
	if strings.Contains(mimetype, "javascript") || strings.Contains(mimetype, "ecmascript") {
		return "text/plain; charset=utf-8"
	}
	return mimetype
}

func AssetHandler(opts ...template.OptionFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if strings.EqualFold(r.Header.Get("Accept"), "application/json") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(ErrorResponse{Error: "Not found"})
			return
		}

		ServeAsset(w, r, http.StatusOK, opts...)
	}
}

type StatusResponseWriter struct {
	http.ResponseWriter
	code int
}

func (m StatusResponseWriter) WriteHeader(int) {
	m.ResponseWriter.WriteHeader(m.code)
}

func ServeAsset(w http.ResponseWriter, r *http.Request, status int, opts ...template.OptionFunc) {
	path := strings.TrimPrefix(r.URL.Path, "/")

	if strings.HasPrefix(path, ".vite") {
		path = "/"
		status = http.StatusNotFound
	}

	var file io.ReadSeeker
	if asset, err := assets.Static().Open(path); err == nil {
		defer func() {
			_ = asset.Close()
		}()

		var ok bool
		file, ok = asset.(io.ReadSeeker)
		if !ok {
			slog.Error("Static asset is not a ReadSeeker", "path", path)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Cache-Control", "public, max-age=86400")
	} else {
		path = "index.html"
		var buf bytes.Buffer
		if err := template.Index(r, opts...).Render(&buf); err != nil {
			slog.Error("Failed to render index.html", "error", err)
			http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			return
		}
		file = bytes.NewReader(buf.Bytes())

		w.Header().Set("Cache-Control", "public, no-cache")
	}

	if status != http.StatusOK {
		w = StatusResponseWriter{w, status}
	}

	w.Header().Set("Vary", "Accept")
	http.ServeContent(w, r, path, config.TimeStarted, file)
}

func CheckFile(ctx context.Context, filename string) (backends.Metadata, error) {
	metadata, err := config.StorageBackend.Head(ctx, filename)
	if err != nil {
		return metadata, err
	}

	if metadata.Expired() {
		//nolint:gosec // Intentional async cleanup; delete should not block the response.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()

			if err := config.StorageBackend.Delete(ctx, filename); err != nil {
				slog.Error("Failed to delete expired file", "path", filename, "error", err)
			}
		}()
		return metadata, backends.ErrNotFound
	}

	return metadata, nil
}
