package server

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"time"

	"gabe565.com/linx-server/internal/auth/apikeys"
	"gabe565.com/linx-server/internal/config"
	"gabe565.com/linx-server/internal/handlers"
	"gabe565.com/linx-server/internal/headers"
	"gabe565.com/linx-server/internal/template"
	"gabe565.com/linx-server/internal/torrent"
	"gabe565.com/linx-server/internal/upload"
	"gabe565.com/utils/bytefmt"
	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/httprate"
)

// maxFormSize limits requests that only send form fields, not files.
const maxFormSize = 64 * bytefmt.KiB

func Setup() (*chi.Mux, error) {
	var err error

	if config.Default.ViteURL == "" {
		if err := template.LoadManifest(); err != nil {
			return nil, err
		}
	}

	switch config.Default.SiteURL.Path {
	case "", "/":
		config.Default.SiteURL.Path = "/"
	default:
		config.Default.SiteURL.Path = "/" + strings.Trim(config.Default.SiteURL.Path, "/") + "/"
	}
	config.Default.SelifPath = strings.Trim(config.Default.SelifPath, "/") + "/"

	config.TimeStarted = time.Now()

	var customPages []string
	if config.Default.CustomPagesPath != "" {
		customPages, err = handlers.ListCustomPages(config.Default.CustomPagesPath)
		if err != nil {
			return nil, err
		}

		config.CustomPages = customPages
	}

	// Routing setup
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(func(next http.Handler) http.Handler {
		redirectSlashes := middleware.RedirectSlashes(next)
		fn := func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == path.Join(config.Default.SiteURL.Path, "upload")+"/" {
				r.URL.Path = strings.TrimSuffix(r.URL.Path, "/")
			}

			switch {
			case r.URL.Path == config.Default.SiteURL.Path:
				next.ServeHTTP(w, r)
			case r.URL.Path == strings.TrimSuffix(config.Default.SiteURL.Path, "/"):
				http.Redirect(w, r, config.Default.SiteURL.String(), http.StatusPermanentRedirect)
			default:
				redirectSlashes.ServeHTTP(w, r)
			}
		}
		return http.HandlerFunc(fn)
	})
	if config.Default.SiteURL.Path != "/" {
		r.Use(middleware.StripPrefix(strings.TrimSuffix(config.Default.SiteURL.Path, "/")))
	}

	switch {
	case config.Default.ClientIPHeader != "":
		r.Use(middleware.ClientIPFromHeader(config.Default.ClientIPHeader, config.Default.TrustedProxies...))
	case len(config.Default.TrustedProxies) != 0:
		r.Use(middleware.ClientIPFromXFF(config.Default.TrustedProxies...))
	default:
		r.Use(middleware.ClientIPFromRemoteAddr)
	}

	r.Use(middleware.Heartbeat("/ping"))

	if !config.Default.NoLogs {
		r.Use(middleware.Logger)
	}

	r.Use(middleware.Recoverer)
	r.Use(middleware.GetHead)
	r.Use(NewCSPMiddleware(Options{
		Policy:         GenerateCSP().String(),
		ReferrerPolicy: config.Default.Header.ReferrerPolicy,
	}))
	r.Use(headers.AddHeaders(config.Default.Header.AddHeaders))

	r.Use(RemoveMultipartForm)

	// Must run after the rate limit, since checking a key is expensive.
	requireKey := func(next http.Handler) http.Handler { return next }
	if config.Default.Auth.File != "" {
		requireKey = apikeys.NewAPIKeysMiddleware(apikeys.AuthOptions{
			AuthFile:      config.Default.Auth.File,
			UnauthMethods: []string{http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace},
			BasicAuth:     config.Default.Auth.Basic,
			SiteName:      config.Default.SiteName,
			SitePath:      config.Default.SiteURL.Path,
		})
	}

	if len(customPages) != 0 {
		r.Get("/api/custom_page/{name}", handlers.CustomPage(config.Default.CustomPagesPath))
	}

	r.Group(func(r chi.Router) {
		r.Use(
			rateLimit(config.Default.Limit.UploadMaxRequests, config.Default.Limit.UploadInterval.Duration),
			requireKey,
			LimitBodySize(int64(config.Default.MaxSize)),
		)

		r.Post("/api/auth", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("Authorized"))
		})
		r.Post("/upload", upload.POSTHandler)
		r.Put("/upload", upload.PUTHandler)
		r.Put("/upload/{name}", upload.PUTHandler)
		if config.Default.RemoteUpload.Enabled {
			limitForm := LimitBodySize(maxFormSize)
			r.With(limitForm).Get("/upload", upload.Remote)
			r.With(limitForm).Get("/upload/{name}", upload.Remote)

			if authFile := config.Default.RemoteAuthFile(); authFile != "" {
				config.RemoteAuthKeys = apikeys.ReadAuthKeys(authFile)
			}
		}

		r.Delete("/{name}", handlers.Delete)
	})

	r.Group(func(r chi.Router) {
		r.Use(
			rateLimit(config.Default.Limit.FileMaxRequests, config.Default.Limit.FileInterval.Duration),
			requireKey,
			LimitBodySize(maxFormSize),
		)

		r.Get("/{name}", handlers.FileAccessHandler)
		r.Post("/{name}", handlers.FileAccessHandler)
	})

	r.Group(func(r chi.Router) {
		r.Use(
			rateLimit(config.Default.Limit.FileMaxRequests, config.Default.Limit.FileInterval.Duration),
			LimitBodySize(maxFormSize),
		)

		r.Get(path.Join("/", config.Default.SelifPath, "{name}"), handlers.FileServeHandler)

		if !config.Default.NoTorrent {
			r.Get("/torrent/{name}", torrent.FileTorrentHandler)
			r.Get("/{name}/torrent", func(w http.ResponseWriter, r *http.Request) {
				//nolint:gosec // Redirect target is a relative same-origin path.
				http.Redirect(w, r, "/torrent/"+chi.URLParam(r, "name"), http.StatusMovedPermanently)
			})
		}
	})

	r.Get("/api/config", func(w http.ResponseWriter, r *http.Request) {
		b, _ := json.Marshal(template.NewConfig())
		http.ServeContent(w, r, "config.json", config.TimeStarted, bytes.NewReader(b))
	})

	for _, p := range append(customPages, "Paste", "API") {
		r.Get("/"+strings.ToLower(p), handlers.AssetHandler(template.WithTitle(p)))
	}

	r.NotFound(handlers.AssetHandler())

	return r, nil
}

func rateLimit(requestLimit int, windowLength time.Duration) func(next http.Handler) http.Handler {
	limiter := httprate.NewRateLimiter(requestLimit, windowLength,
		httprate.WithKeyFuncs(func(r *http.Request) (string, error) {
			ip := middleware.GetClientIPAddr(r.Context())
			switch {
			case !ip.IsValid():
				return "", nil
			case ip.Is4():
				return ip.String(), nil
			default:
				return netip.PrefixFrom(ip, 64).Masked().Addr().String(), nil
			}
		}),
		httprate.WithLimitHandler(func(w http.ResponseWriter, r *http.Request) {
			handlers.ErrorMsg(w, r, http.StatusTooManyRequests, "Too many requests")
		}),
	)
	return limiter.Handler
}
