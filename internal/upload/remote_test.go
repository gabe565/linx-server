package upload

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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
		config.Default.RemoteUpload.AllowPrivate = allowPrivate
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

func setupRemote(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	origConfig, origBackend := config.Default, config.StorageBackend
	t.Cleanup(func() {
		config.Default, config.StorageBackend = origConfig, origBackend
	})
	config.Default = config.New()
	config.Default.RemoteUpload.AllowPrivate = true
	config.StorageBackend = localfs.New(t.TempDir(), t.TempDir())
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func requestRemote(t *testing.T, u string) *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/upload?url="+url.QueryEscape(u), nil)
	r.Header.Set("Accept", "application/json")
	Remote(w, r)
	require.NoError(t, ctx.Err(), "request should finish on its own")
	return w
}

func TestRemote_Redirects(t *testing.T) {
	var requests atomic.Int64
	srv := setupRemote(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n == 0 {
			_, _ = io.WriteString(w, "content")
			return
		}
		w.Header().Set("Location", "/final.txt?n="+strconv.Itoa(n-1))
		w.WriteHeader(http.StatusFound)
	})

	w := requestRemote(t, srv.URL+"/start.png?n=9")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "final.txt", "filename should come from the last redirect")

	requests.Store(0)
	w = requestRemote(t, srv.URL+"/start.png?n=1000")
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.LessOrEqual(t, requests.Load(), int64(maxRemoteRedirects))
}

func TestRemote_StopsDownloading(t *testing.T) {
	for name, status := range map[string]int{"too large": http.StatusOK, "error": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			srv := setupRemote(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				chunk := make([]byte, 32*1024)
				for {
					if _, err := w.Write(chunk); err != nil {
						return
					}
				}
			})
			config.Default.MaxSize = 1024
			w := requestRemote(t, srv.URL+"/file.txt")
			assert.GreaterOrEqual(t, w.Code, 400)
		})
	}
}

func TestGetRemote_Idle(t *testing.T) {
	const timeout = 200 * time.Millisecond
	srv := setupRemote(t, func(w http.ResponseWriter, r *http.Request) {
		rc := http.NewResponseController(w)
		switch r.URL.Path {
		case "/slow":
			// Takes longer than the timeout in total, but is never idle for that long
			for range 6 {
				_, _ = io.WriteString(w, "x")
				_ = rc.Flush()
				time.Sleep(timeout / 4)
			}
			return
		case "/body":
			_, _ = io.WriteString(w, "x")
			_ = rc.Flush()
		}
		<-r.Context().Done()
	})

	_, err := getRemote(t.Context(), srv.URL+"/headers", "", timeout) //nolint:bodyclose
	require.ErrorIs(t, err, errRemoteIdle)

	resp, err := getRemote(t.Context(), srv.URL+"/body", "", timeout)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.ErrorIs(t, err, errRemoteIdle)
	require.NoError(t, resp.Body.Close())

	resp, err = getRemote(t.Context(), srv.URL+"/slow", "", timeout)
	require.NoError(t, err)
	time.Sleep(2 * timeout) // Slow storage
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.Equal(t, "xxxxxx", string(b))
	require.NoError(t, resp.Body.Close())
}

type roundTripFunc func(r *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
