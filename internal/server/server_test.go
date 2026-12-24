package server

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"gabe565.com/linx-server/internal/backends/localfs"
	"gabe565.com/linx-server/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClientIP(t *testing.T) {
	const (
		proxy      = "10.0.0.1:1234"
		direct     = "192.0.2.1:1234"
		cloudflare = "173.245.48.1"
	)
	trusted := []string{"10.0.0.0/8"}

	type request struct{ remoteAddr, realIP, xff string }
	tests := []struct {
		name           string
		clientIPHeader string
		proxies        []string
		first, second  request
		sameClient     bool
	}{
		{
			"real IP from proxy", "X-Real-IP", trusted,
			request{proxy, "198.51.100.1", cloudflare}, request{proxy, "198.51.100.2", cloudflare}, false,
		},
		{
			"real IP ignores X-Forwarded-For", "X-Real-IP", trusted,
			request{proxy, "198.51.100.1", "198.51.100.1"}, request{proxy, "198.51.100.1", "198.51.100.2"}, true,
		},
		{
			"real IP is not trusted from clients", "X-Real-IP", trusted,
			request{direct, "198.51.100.1", ""}, request{direct, "198.51.100.2", ""}, true,
		},
		{
			"X-Forwarded-For by default", "", trusted,
			request{proxy, "198.51.100.1", "198.51.100.1"}, request{proxy, "198.51.100.1", "198.51.100.2"}, false,
		},
		{
			"no headers without proxies", "", nil,
			request{proxy, "198.51.100.1", "198.51.100.1"}, request{proxy, "198.51.100.2", "198.51.100.2"}, true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			origConfig, origBackend := config.Default, config.StorageBackend
			t.Cleanup(func() { config.Default, config.StorageBackend = origConfig, origBackend })
			config.Default = config.New()
			config.Default.SiteURL.Path = "/"
			config.StorageBackend = localfs.New(t.TempDir(), t.TempDir())
			config.Default.NoLogs = true
			config.Default.ClientIPHeader = tt.clientIPHeader
			config.Default.TrustedProxies = tt.proxies
			// Clients share a rate limit only if they have the same IP
			config.Default.Limit.FileMaxRequests = 1

			mux, err := Setup()
			require.NoError(t, err)
			do := func(req request) int {
				w := httptest.NewRecorder()
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/missing.txt", nil)
				r.RemoteAddr = req.remoteAddr
				r.Header.Set("X-Real-IP", req.realIP)
				r.Header.Set("X-Forwarded-For", req.xff)
				mux.ServeHTTP(w, r)
				return w.Code
			}

			require.Equal(t, http.StatusNotFound, do(tt.first))
			want := http.StatusNotFound
			if tt.sameClient {
				want = http.StatusTooManyRequests
			}
			assert.Equal(t, want, do(tt.second))
		})
	}
}
