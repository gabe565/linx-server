package upload

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"

	"gabe565.com/linx-server/internal/backends/localfs"
	"gabe565.com/linx-server/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRemote(t *testing.T) {
	origConfig, origBackend := config.Default, config.StorageBackend
	t.Cleanup(func() {
		config.Default, config.StorageBackend = origConfig, origBackend
	})

	var requests int
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = io.WriteString(w, "internal")
	}))
	t.Cleanup(remote.Close)

	get := func(u string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/upload?url="+url.QueryEscape(u), nil)
		r.Header.Set("Accept", "application/json")
		Remote(w, r)
		return w
	}
	setup := func(t *testing.T, allowPrivate bool) {
		t.Helper()
		requests = 0
		config.Default = config.New()
		config.Default.RemoteUploadsAllowPrivate = allowPrivate
		config.StorageBackend = localfs.New(t.TempDir(), t.TempDir())
	}

	t.Run("blocks private addresses by default", func(t *testing.T) {
		setup(t, false)
		for _, host := range []string{"127.0.0.1", "localhost", "[::ffff:127.0.0.1]", "0.0.0.0"} {
			w := get(strings.Replace(remote.URL, "127.0.0.1", host, 1) + "/file.txt")
			assert.Equal(t, http.StatusServiceUnavailable, w.Code, host)
		}
		assert.Zero(t, requests)
	})

	t.Run("ignores proxies by default", func(t *testing.T) {
		assert.Nil(t, publicTransport.Proxy)
	})

	t.Run("allows private addresses when enabled", func(t *testing.T) {
		setup(t, true)
		w := get(remote.URL + "/file.txt")
		assert.Equal(t, http.StatusOK, w.Code)
		assert.Equal(t, 1, requests)
	})
}

func TestIsPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"1.1.1.1":              true,
		"172.32.0.1":           true,
		"2606:4700:4700::1111": true,
		"::ffff:1.1.1.1":       true,
		"0.0.0.0":              false,
		"0.1.2.3":              false,
		"10.0.0.1":             false,
		"100.64.0.1":           false,
		"127.0.0.1":            false,
		"169.254.169.254":      false,
		"172.16.0.1":           false,
		"192.168.1.1":          false,
		"224.0.0.1":            false,
		"255.255.255.255":      false,
		"::":                   false,
		"::1":                  false,
		"::127.0.0.1":          false,
		"::ffff:10.0.0.1":      false,
		"64:ff9b::a00:1":       false,
		"2002:7f00:1::":        false,
		"fc00::1":              false,
		"fd00:ec2::254":        false,
		"fe80::1":              false,
		"ff02::1":              false,
	} {
		assert.Equal(t, want, isPublicAddr(netip.MustParseAddr(addr)), addr)
	}
}

func TestRemote_RedirectToPrivate(t *testing.T) {
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("private server should not be reached")
	}))
	t.Cleanup(private.Close)

	first := true
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if first {
			first = false
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": {private.URL}},
				Body:       http.NoBody,
				Request:    r,
			}, nil
		}
		return publicTransport.RoundTrip(r)
	})}

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://example.com", nil)
	require.NoError(t, err)
	res, err := client.Do(req)
	if err == nil {
		_ = res.Body.Close()
	}
	require.ErrorIs(t, err, errPrivateAddress)
}

type roundTripFunc func(r *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
