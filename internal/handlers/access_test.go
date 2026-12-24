package handlers

import (
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/auth/keyhash"
	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckAccessKeyNoProtection(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)

	src, err := CheckAccessKey(req, &backends.Metadata{})
	require.NoError(t, err)
	assert.Equal(t, AccessKeySourceNone, src)
}

func TestCheckAccessKeyHeaderValid(t *testing.T) {
	const key, salt = "supersecret", "mysalt"

	stored, err := keyhash.Hash(key, salt, nil, true)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.Header.Set(AccessKeyHeader, key)

	src, err := CheckAccessKey(req, &backends.Metadata{AccessKey: stored, Salt: salt})
	require.NoError(t, err)
	assert.Equal(t, AccessKeySourceHeader, src)
}

func TestCheckAccessKeyCookieHasPriority(t *testing.T) {
	const key, salt = "supersecret", "mysalt"

	stored, err := keyhash.Hash(key, salt, nil, true)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: AccessKeyHeader, Value: url.PathEscape("wrong")})
	req.Header.Set(AccessKeyHeader, key)

	src, err := CheckAccessKey(req, &backends.Metadata{AccessKey: stored, Salt: salt})
	require.ErrorIs(t, err, errInvalidAccessKey)
	assert.Equal(t, AccessKeySourceCookie, src)
}

func TestCheckAccessKeyHeaderHasPriorityOverForm(t *testing.T) {
	const key, salt = "supersecret", "mysalt"

	stored, err := keyhash.Hash(key, salt, nil, true)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodPost,
		"/?"+AccessKeyParam+"="+key,
		strings.NewReader("access_key="+key),
	)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(AccessKeyHeader, "wrong")

	src, err := CheckAccessKey(req, &backends.Metadata{AccessKey: stored, Salt: salt})
	require.ErrorIs(t, err, errInvalidAccessKey)
	assert.Equal(t, AccessKeySourceHeader, src)
}

func TestCheckAccessKeyStdBase64Fallback(t *testing.T) {
	const key, salt = "supersecret", "mysalt"

	stored, err := keyhash.Hash(key, salt, nil, false)
	require.NoError(t, err)

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: AccessKeyHeader, Value: url.PathEscape("wrong")})
	req.Header.Set(AccessKeyHeader, key)

	src, err := CheckAccessKey(req, &backends.Metadata{AccessKey: stored, Salt: salt})
	require.ErrorIs(t, err, errInvalidAccessKey)
	assert.Equal(t, AccessKeySourceCookie, src)
}

func TestSetAccessKeyCookies(t *testing.T) {
	origConfig := config.Default
	t.Cleanup(func() { config.Default = origConfig })
	config.Default = config.New()
	config.Default.SiteURL.Path = "/"

	const legacyCookie = AccessKeyHeader + "=old; Path=/file.txt; Domain="

	for _, host := range []string{"example.com", "localhost", "127.0.0.1"} {
		t.Run(host, func(t *testing.T) {
			jar, err := cookiejar.New(nil)
			require.NoError(t, err)

			u := &url.URL{Scheme: "http", Host: host, Path: "/file.txt"}
			setCookies := func(value string) {
				w := httptest.NewRecorder()
				r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, u.String(), nil)
				SetAccessKeyCookies(w, r, "file.txt", value, time.Now().Add(time.Hour))
				cookies := w.Result().Cookies()
				jar.SetCookies(u, cookies)

				// Unlike browsers, cookiejar doesn't keep both cookies if the old one isn't removed
				require.Len(t, cookies, 6)
				for i := 0; i < len(cookies); i += 2 {
					legacy, cookie := cookies[i], cookies[i+1]
					assert.Equal(t, host, legacy.Domain)
					assert.Negative(t, legacy.MaxAge)
					assert.Empty(t, cookie.Domain)
					assert.Equal(t, legacy.Path, cookie.Path)
				}
			}
			values := func(u *url.URL) []string {
				var values []string
				for _, c := range jar.Cookies(u) {
					values = append(values, c.Value)
				}
				return values
			}

			old, err := http.ParseSetCookie(legacyCookie + host)
			require.NoError(t, err)
			jar.SetCookies(u, []*http.Cookie{old})
			require.Equal(t, []string{"old"}, values(u))

			setCookies("new")
			assert.Equal(t, []string{"new"}, values(u), "should replace cookies from older versions")
			if host != "127.0.0.1" {
				assert.Empty(t, values(&url.URL{Scheme: "http", Host: "sub." + host, Path: "/file.txt"}))
			}
		})
	}
}
