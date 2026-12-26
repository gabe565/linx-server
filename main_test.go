package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gabe565.com/linx-server/internal/auth/keyhash"
	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/linx-server/internal/config"
	"gabe565.com/linx-server/internal/handlers"
	"gabe565.com/linx-server/internal/server"
	"gabe565.com/linx-server/internal/template"
	"gabe565.com/linx-server/internal/torrent"
	"gabe565.com/linx-server/internal/upload"
	"gabe565.com/utils/bytefmt"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zeebo/bencode"
)

type RespOkJSON struct {
	OriginalName string `json:"original_name"`
	Filename     string `json:"filename"`
	URL          string `json:"url"`
	DeleteKey    string `json:"delete_key"`
	AccessKey    string `json:"access_key"`
	Expiry       string `json:"expiry"`
	Size         string `json:"size"`
}

type RespErrJSON struct {
	Error string `json:"error"`
}

const testURL = "http://linx.example.org/"

func setup(t *testing.T, overrides func()) (*chi.Mux, *httptest.ResponseRecorder) {
	t.Cleanup(func() { config.Default = config.New() })

	u, err := url.Parse(testURL)
	require.NoError(t, err)
	config.Default.SiteURL.URL = *u

	config.Default.FilesPath = t.TempDir()
	config.Default.MetaPath = config.Default.FilesPath + "_meta"
	config.StorageBackend, err = config.Default.NewStorageBackend(t.Context())
	require.NoError(t, err)
	config.Default.MaxSize = bytefmt.GiB
	config.Default.NoLogs = true
	config.Default.SiteName = "linx"
	config.Default.ForceRandomFilename = false

	if overrides != nil {
		overrides()
	}

	r, err := server.Setup()
	require.NoError(t, err)
	return r, httptest.NewRecorder()
}

func assertResponse(t *testing.T, w *httptest.ResponseRecorder, wantStatus int, wantContentType string) {
	assert.Equal(t, wantStatus, w.Code)
	assert.Equal(t, wantContentType, w.Header().Get("Content-Type"))
}

var indexConfigRe = regexp.MustCompile(`window\.config=(.+?)\s+;`)

func extractConfig(t *testing.T, w *httptest.ResponseRecorder) template.Config {
	require.Regexp(t, indexConfigRe, w.Body.String())
	raw := indexConfigRe.FindSubmatch(w.Body.Bytes())
	require.Len(t, raw, 2)

	var conf template.Config
	require.NoError(t, json.Unmarshal(raw[1], &conf))

	return conf
}

func TestIndex(t *testing.T) {
	r, w := setup(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")
	assert.Contains(t, w.Body.String(), `<div id="app">`)

	extractConfig(t, w)
}

func TestConfigStandardMaxExpiry(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.MaxExpiry.Duration = 60 * time.Second
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")

	conf := extractConfig(t, w)
	for _, v := range conf.ExpirationTimes {
		assert.NotContains(t, "1 hour", v.Name)
	}
}

func TestConfigWeirdMaxExpiry(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.MaxExpiry.Duration = 25 * time.Minute
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")

	conf := extractConfig(t, w)
	for _, v := range conf.ExpirationTimes {
		assert.NotContains(t, "never", v.Name)
	}
}

func TestAddHeader(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.Header.AddHeaders = map[string]string{"Linx-Test": "It works!"}
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")
	assert.Equal(t, "It works!", w.Header().Get("Linx-Test"))
}

func TestNotFound(t *testing.T) {
	r, w := setup(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/url/should/not/exist", nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")
	assert.Contains(t, w.Body.String(), `<div id="app">`)
}

func TestFileNotFound(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename()
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodGet, path.Join("/", config.Default.SelifPath, filename), nil,
	)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")
}

func TestDisplayNotFound(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/", filename), nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")
	assert.Contains(t, w.Body.String(), `<div id="app">`)
}

func newPostForm(
	t *testing.T,
	filename, content string,
	expiry time.Duration,
	accessKey string,
	randomize bool,
) (*multipart.Writer, bytes.Buffer) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)

	if expiry != 0 {
		fw, err := mw.CreateFormField("expires")
		require.NoError(t, err)

		_, err = io.WriteString(fw, expiry.String())
		require.NoError(t, err)
	}

	if accessKey != "" {
		fw, err := mw.CreateFormField("access_key")
		require.NoError(t, err)

		_, err = io.WriteString(fw, accessKey)
		require.NoError(t, err)
	}

	fw, err := mw.CreateFormField("randomize")
	require.NoError(t, err)

	_, err = io.WriteString(fw, strconv.FormatBool(randomize))
	require.NoError(t, err)

	fw, err = mw.CreateFormFile("file", filename)
	require.NoError(t, err)

	_, err = io.WriteString(fw, content)
	require.NoError(t, err)

	require.NoError(t, mw.Close())
	return mw, b
}

const ExtTxt = "txt"

func TestPostUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "File content", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusSeeOther, "")
	assert.Equal(t, testURL+filename, w.Header().Get("Location"))
}

func TestPostUploadWhitelistedHeader(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "File content", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Linx-Expiry", "0")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusSeeOther, "")
}

func TestPostUploadBadOrigin(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "File content", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	req.Header.Set("Origin", "http://example.com")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusBadRequest, "text/html; charset=utf-8")
}

func TestPostJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".txt"
	mw, b := newPostForm(t, filename, "File content", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	assert.Equal(t, filename, myjson.Filename)
	assert.Equal(t, "0", myjson.Expiry)
	assert.Equal(t, "12", myjson.Size)
}

func TestPostJSONUploadAccessKeyStoredHashed(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".txt"
	mw, b := newPostForm(t, filename, "File content", 0, "supersecret", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)
	assert.Equal(t, "supersecret", myjson.AccessKey)

	metadata, err := config.StorageBackend.Head(t.Context(), myjson.Filename)
	require.NoError(t, err)
	assert.NotEqual(t, "supersecret", metadata.AccessKey)
	assert.True(t, keyhash.IsValidHash(metadata.AccessKey, true))

	ok, err := keyhash.CheckWithFallback(metadata.AccessKey, "supersecret", metadata.Salt, nil)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestAccessProtectedFileWithAccessKeyHeader(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".txt"
	mw, b := newPostForm(t, filename, "File content", 0, "supersecret", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &myjson))

	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusUnauthorized, "application/json")

	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Access-Key", "supersecret")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")
}

func TestTorrentRequiresAccessKey(t *testing.T) {
	r, w := setup(t, nil)

	mw, b := newPostForm(t, "secret.txt", "Sensitive content", 0, "supersecret", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &myjson))
	torrentPath := path.Join("/torrent", myjson.Filename)

	cookie := func(value string) *http.Cookie {
		return &http.Cookie{Name: "Linx-Access-Key", Value: value}
	}

	tests := []struct {
		name       string
		prepare    func(req *http.Request)
		wantStatus int
	}{
		{"missing", func(*http.Request) {}, http.StatusUnauthorized},
		{
			"wrong header",
			func(req *http.Request) { req.Header.Set("Linx-Access-Key", "wrong") },
			http.StatusUnauthorized,
		},
		{"wrong cookie", func(req *http.Request) { req.AddCookie(cookie("wrong")) }, http.StatusUnauthorized},
		{"header", func(req *http.Request) { req.Header.Set("Linx-Access-Key", "supersecret") }, http.StatusOK},
		{"cookie", func(req *http.Request) { req.AddCookie(cookie("supersecret")) }, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, torrentPath, nil)
			require.NoError(t, err)
			req.Header.Set("Accept", "application/json")
			tt.prepare(req)

			r.ServeHTTP(w, req)
			assert.Equal(t, tt.wantStatus, w.Code)
			if tt.wantStatus != http.StatusOK {
				assert.Empty(t, w.Header().Get("Content-Disposition"))
				assert.NotContains(t, w.Body.String(), "secret.txt")
			}
		})
	}

	t.Run("unlocking sets torrent cookie", func(t *testing.T) {
		w := httptest.NewRecorder()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/"+myjson.Filename, nil)
		require.NoError(t, err)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Linx-Access-Key", "supersecret")

		r.ServeHTTP(w, req)
		assertResponse(t, w, http.StatusOK, "application/json")

		cookies := w.Result().Cookies()
		paths := make([]string, 0, len(cookies))
		for _, c := range cookies {
			paths = append(paths, c.Path)
		}
		assert.Contains(t, paths, torrentPath)
	})

	t.Run("no torrent cookie when disabled", func(t *testing.T) {
		config.Default.NoTorrent = true
		t.Cleanup(func() { config.Default.NoTorrent = false })

		w := httptest.NewRecorder()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/"+myjson.Filename, nil)
		require.NoError(t, err)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Linx-Access-Key", "supersecret")

		r.ServeHTTP(w, req)
		assertResponse(t, w, http.StatusOK, "application/json")

		cookies := w.Result().Cookies()
		assert.NotEmpty(t, cookies)
		for _, c := range cookies {
			assert.NotEqual(t, torrentPath, c.Path)
		}
	})
}

func TestPostJSONUploadMaxExpiry(t *testing.T) {
	r, _ := setup(t, func() {
		config.Default.MaxExpiry.Duration = 5 * time.Minute
	})

	// include 0 to test edge case
	// https://github.com/andreimarcu/linx-server/issues/111
	testExpiries := []string{"86http.StatusBadRequest", "-150", "0"}
	for _, expiry := range testExpiries {
		w := httptest.NewRecorder()

		filename := upload.GenerateBarename() + "." + ExtTxt
		mw, b := newPostForm(t, filename, "File content", 0, "", false)

		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
		require.NoError(t, err)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Accept", "application/json")
		req.Header.Set("Linx-Expiry", expiry)
		require.NoError(t, err)

		r.ServeHTTP(w, req)
		assertResponse(t, w, http.StatusOK, "application/json")

		var myjson RespOkJSON
		err = json.Unmarshal(w.Body.Bytes(), &myjson)
		require.NoError(t, err)

		myExp, err := strconv.ParseInt(myjson.Expiry, 10, 64)
		require.NoError(t, err)

		expected := time.Now().Add(config.Default.MaxExpiry.Duration).Unix()
		assert.InDelta(t, expected, myExp, 1)
	}
}

func TestPostExpiresJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".txt"
	mw, b := newPostForm(t, filename, "File content", time.Minute, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	assert.Equal(t, filename, myjson.Filename)

	myExp, err := strconv.ParseInt(myjson.Expiry, 10, 64)
	require.NoError(t, err)
	curTime := time.Now().Unix()
	assert.Less(t, curTime, myExp, "file expiry smaller than current time")
	assert.Equal(t, "12", myjson.Size)
}

func TestPostRandomizeJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "File content", 0, "", true)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)
	assert.NotEqual(t, filename, myjson.Filename, "filename is not random")
	assert.Equal(t, "12", myjson.Size)
}

func TestPostEmptyUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusBadRequest, "text/html; charset=utf-8")
}

func TestPostTooLargeUpload(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.MaxSize = 2
	})

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "File content", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusRequestEntityTooLarge, "text/html; charset=utf-8")
}

func TestPostEmptyJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + "." + ExtTxt
	mw, b := newPostForm(t, filename, "", 0, "", false)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusBadRequest, "application/json")

	var myjson RespErrJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	assert.Equal(t, "Empty file", myjson.Error)
}

func TestPutUpload(t *testing.T) {
	tests := []struct {
		name string
		path string
	}{
		{"with filename", "/upload/" + upload.GenerateBarename() + ".txt"},
		{"bare", "/upload"},
		{"trailing slash", "/upload/"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, w := setup(t, nil)

			req, err := http.NewRequestWithContext(t.Context(),
				http.MethodPut, tt.path, strings.NewReader("File content"),
			)
			require.NoError(t, err)

			r.ServeHTTP(w, req)
			assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

			filename := strings.TrimPrefix(strings.TrimPrefix(tt.path, "/upload"), "/")
			if filename == "" {
				assert.NotEmpty(t, w.Body.String())
			} else {
				expect, err := config.Default.SiteURL.Parse(filename)
				require.NoError(t, err)
				assert.Equal(t, expect.String()+"\n", w.Body.String())
			}
		})
	}
}

func TestPutRandomizedUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)

	req.Header.Set("Linx-Randomize", "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	expect, err := config.Default.SiteURL.Parse(filename)
	require.NoError(t, err)
	assert.NotEqual(t, expect.String(), w.Body.String())
}

func TestPutForceRandomUpload(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.ForceRandomFilename = true
	})

	filename := "randomizeme.file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)

	// while this should also work without this header, let's try to force
	// the randomized filename off to be sure
	req.Header.Set("Linx-Randomize", "false")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	expect, err := config.Default.SiteURL.Parse(filename)
	require.NoError(t, err)
	assert.NotEqual(t, expect.String(), w.Body.String())
}

func TestPutForceRandomUploadExistingName(t *testing.T) {
	r, w := setup(t, nil)

	filename := "randomizeme.file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Randomize", "false")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var first RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &first)
	require.NoError(t, err)
	assert.Equal(t, filename, first.Filename, "first upload should keep explicit filename")

	config.Default.ForceRandomFilename = true

	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("New file content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Randomize", "false")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var second RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &second)
	require.NoError(t, err)

	assert.NotEqual(t, filename, second.Filename, "second upload should be randomized")

	ext := path.Ext(second.Filename)
	assert.Equal(t, ".file", ext)
	assert.Len(t, strings.TrimSuffix(second.Filename, ext), config.Default.RandomFilenameLength)
}

func TestPutNoExtensionUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename()
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)

	req.Header.Set("Linx-Randomize", "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	expect, err := config.Default.SiteURL.Parse(filename)
	require.NoError(t, err)
	assert.NotEqual(t, expect.String(), w.Body.String())
}

func TestPutEmptyUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader(""),
	)
	require.NoError(t, err)
	req.Header.Set("Linx-Randomize", "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusBadRequest, "text/html; charset=utf-8")
}

func TestPutTooLargeUpload(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.MaxSize = 2
	})

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File too big"),
	)
	require.NoError(t, err)
	req.Header.Set("Linx-Randomize", "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusRequestEntityTooLarge, "text/html; charset=utf-8")
	assert.NotContains(t, "request body too large", w.Body.String())
}

func TestPutJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)
	assert.Equal(t, filename, myjson.Filename, "filename is not random")
}

func TestPutRandomizedJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Randomize", "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)
	assert.NotEqual(t, filename, myjson.Filename, "filename was not random")
}

func TestPutExpireJSONUpload(t *testing.T) {
	r, w := setup(t, nil)

	filename := upload.GenerateBarename() + ".file"
	req, err := http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload/", filename), strings.NewReader("File content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Expiry", "600")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	expiry, err := strconv.Atoi(myjson.Expiry)
	require.NoError(t, err)
	assert.NotZero(t, expiry)
}

func TestPutAndDelete(t *testing.T) {
	r, w := setup(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	// Delete it
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodDelete, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)
	req.Header.Set("Linx-Delete-Key", myjson.DeleteKey)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	// Make sure it's actually gone
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)
	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")

	// Make sure torrent is also gone
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/torrent", myjson.Filename), nil)
	require.NoError(t, err)
	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")
}

func TestPutAndOverwrite(t *testing.T) {
	r, w := setup(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	// Overwrite it
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", myjson.Filename), strings.NewReader("New file content"),
	)
	require.NoError(t, err)
	req.Header.Set("Linx-Delete-Key", myjson.DeleteKey)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")
	assert.Equal(t, http.StatusOK, w.Code)

	// Make sure it's the new file
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(),
		http.MethodGet, path.Join("/", config.Default.SelifPath, myjson.Filename), nil,
	)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")
	assert.Equal(t, "New file content", w.Body.String())
}

func TestPutAndOverwritePreservesOriginalName(t *testing.T) {
	r, w := setup(t, nil)

	mw, b := newPostForm(t, "original-name.txt", "File content", 0, "", true)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var created RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.Filename)
	require.NotEmpty(t, created.DeleteKey)
	require.Equal(t, "original-name.txt", created.OriginalName)

	// Overwrite it in place.
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(
		t.Context(),
		http.MethodPut,
		path.Join("/upload", created.Filename),
		strings.NewReader("Updated content"),
	)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Delete-Key", created.DeleteKey)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var overwritten RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &overwritten))
	assert.Equal(t, created.Filename, overwritten.Filename)
	assert.Equal(t, "original-name.txt", overwritten.OriginalName)
}

func TestOverwriteAccessKey(t *testing.T) {
	const accessKey = "Linx-Access-Key"
	tests := []struct {
		name    string
		header  http.Header
		wantKey string
	}{
		{"missing keeps key", http.Header{}, "old"},
		{"empty removes key", http.Header{accessKey: {""}}, ""},
		{"value changes key", http.Header{accessKey: {"new"}}, "new"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r, _ := setup(t, func() {
				config.Default.Limit.UploadMaxRequests = 100
				config.Default.Limit.FileMaxRequests = 100
			})
			do := func(method, target, body string, header http.Header) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
				req.Header = header.Clone()
				req.Header.Set("Accept", "application/json")
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				return w
			}

			w := do(http.MethodPut, "/upload/file.txt", "one", http.Header{
				accessKey: {"old"}, "Linx-Delete-Key": {"delete"},
			})
			require.Equal(t, http.StatusOK, w.Code)

			// Overwrite twice to make sure the stored keys stay valid
			tt.header.Set("Linx-Delete-Key", "delete")
			for range 2 {
				w = do(http.MethodPut, "/upload/file.txt", "two", tt.header)
				require.Equal(t, http.StatusOK, w.Code)
				var res RespOkJSON
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
				require.Equal(t, "file.txt", res.Filename)
			}

			for _, key := range []string{"", "old", "new"} {
				want := http.StatusUnauthorized
				if tt.wantKey == "" || key == tt.wantKey {
					want = http.StatusOK
				}
				w = do(http.MethodGet, "/selif/file.txt", "", http.Header{accessKey: {key}})
				assert.Equal(t, want, w.Code, "key %q", key)
			}

			w = do(http.MethodDelete, "/file.txt", "", http.Header{"Linx-Delete-Key": {"delete"}})
			assert.Equal(t, http.StatusOK, w.Code)
		})
	}
}

func TestPutAndOverwriteForceRandom(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.ForceRandomFilename = true
	})

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	// Overwrite it
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(),
		http.MethodPut, path.Join("/upload", myjson.Filename), strings.NewReader("New file content"),
	)
	require.NoError(t, err)
	req.Header.Set("Linx-Delete-Key", myjson.DeleteKey)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	// Make sure it's the new file
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(),
		http.MethodGet, path.Join("/", config.Default.SelifPath, myjson.Filename), nil,
	)
	require.NoError(t, err)
	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	assert.Equal(t, "New file content", w.Body.String())
}

func TestPutAndSpecificDelete(t *testing.T) {
	r, w := setup(t, nil)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Linx-Delete-Key", "supersecret")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)
	assert.Equal(t, "supersecret", myjson.DeleteKey)

	metadata, err := config.StorageBackend.Head(t.Context(), myjson.Filename)
	require.NoError(t, err)
	assert.NotEqual(t, "supersecret", metadata.DeleteKey)
	assert.NotEmpty(t, metadata.DeleteKey)

	// Delete it
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodDelete, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)
	req.Header.Set("Linx-Delete-Key", "supersecret")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")

	// Make sure it's actually gone
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/", myjson.Filename), nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")

	// Make sure torrent is gone too
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/torrent", myjson.Filename), nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusNotFound, "text/html; charset=utf-8")
}

func TestPutAndGetCLI(t *testing.T) {
	r, _ := setup(t, nil)

	// upload file
	w := httptest.NewRecorder()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")

	var myjson RespOkJSON
	err = json.Unmarshal(w.Body.Bytes(), &myjson)
	require.NoError(t, err)

	// request file without wget user agent
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, myjson.URL, nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/html; charset=utf-8")

	contentType := w.Header().Get("Content-Type")
	assert.NotRegexp(t, "^text/plain", contentType, "didn't receive file display page")

	// request file with wget user agent
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, myjson.URL, nil)
	require.NoError(t, err)
	req.Header.Set("User-Agent", "wget")
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")
}

func TestPutBurnAfterRead(t *testing.T) {
	r, _ := setup(t, nil)

	w := httptest.NewRecorder()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "/upload", strings.NewReader("File content"))
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")
	req.Header.Set(upload.BurnAfterReadHeader, "true")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")
	assert.Contains(t, w.Body.String(), `"burn_after_read":true`)

	var myjson RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &myjson))
	selifPath := path.Join("/", config.Default.SelifPath, myjson.Filename)

	// display metadata does not burn the file
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, "/"+myjson.Filename, nil)
	require.NoError(t, err)
	req.Header.Set("Accept", "application/json")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")
	assert.Contains(t, w.Body.String(), `"burn_after_read":true`)
	assert.NotContains(t, w.Body.String(), `"torrent_url"`)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	// torrent is unavailable
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, path.Join("/torrent", myjson.Filename), nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	// HEAD does not burn the file
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodHead, selifPath, nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusOK, w.Code)

	// first download returns the full file, ignoring range requests
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, selifPath, nil)
	require.NoError(t, err)
	req.Header.Set("Range", "bytes=0-3")

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")
	assert.Equal(t, "File content", w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	// second download is gone
	w = httptest.NewRecorder()
	req, err = http.NewRequestWithContext(t.Context(), http.MethodGet, selifPath, nil)
	require.NoError(t, err)

	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusNotFound, w.Code)

	exists, err := config.StorageBackend.Exists(t.Context(), myjson.Filename)
	require.NoError(t, err)
	assert.False(t, exists)
}

func TestBurnAfterReadDirectAgentPost(t *testing.T) {
	r, _ := setup(t, nil)
	do := func(method, target, body string, header http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader(body))
		req.Header = header
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := do(http.MethodPut, "/upload/file.txt", "File content", http.Header{upload.BurnAfterReadHeader: {"true"}})
	require.Equal(t, http.StatusOK, w.Code)

	curl := http.Header{"User-Agent": {"curl/8.0"}}
	w = do(http.MethodPost, "/file.txt", "", curl)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "File content", w.Body.String())

	for _, method := range []string{http.MethodPost, http.MethodGet} {
		w = do(method, "/file.txt", "", curl)
		assert.Equal(t, http.StatusNotFound, w.Code, method)
	}
}

func TestUploadsAreNotScripts(t *testing.T) {
	r, _ := setup(t, nil)

	for name, content := range map[string]string{
		"plain.js":   "alert(1)",
		"shebang.js": "#!/usr/bin/env node\nalert(1)",
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(),
			http.MethodPut, "/upload/"+name, strings.NewReader(content),
		))
		require.Equal(t, http.StatusOK, w.Code)

		w = httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/selif/"+name, nil))
		assertResponse(t, w, http.StatusOK, "text/plain; charset=utf-8")
		assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, content, w.Body.String())
	}
}

func TestPostBurnAfterRead(t *testing.T) {
	r, w := setup(t, nil)

	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	require.NoError(t, mw.WriteField(upload.BurnAfterReadParam, "true"))
	fw, err := mw.CreateFormFile("file", upload.GenerateBarename()+".txt")
	require.NoError(t, err)
	_, err = io.WriteString(fw, "File content")
	require.NoError(t, err)
	require.NoError(t, mw.Close())

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/upload", &b)
	require.NoError(t, err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Referer", config.Default.SiteURL.String())

	r.ServeHTTP(w, req)
	assertResponse(t, w, http.StatusOK, "application/json")
	assert.Contains(t, w.Body.String(), `"burn_after_read":true`)
}

func writeAuthFile(t *testing.T, key string) string {
	t.Helper()
	hash, err := keyhash.Hash(key, "", nil, false)
	require.NoError(t, err)
	p := filepath.Join(t.TempDir(), "auth")
	require.NoError(t, os.WriteFile(p, []byte(hash+"\n"), 0o600))
	return p
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type countingBackend struct {
	backends.StorageBackend
	n atomic.Int64
}

type countingFile struct {
	io.ReadCloser
	n *atomic.Int64
}

func (c countingFile) Read(p []byte) (int, error) {
	n, err := c.ReadCloser.Read(p)
	c.n.Add(int64(n))
	return n, err
}

func (c *countingBackend) Get(ctx context.Context, key string) (backends.Metadata, io.ReadCloser, error) {
	m, f, err := c.StorageBackend.Get(ctx, key)
	if err != nil {
		return m, f, err
	}
	return m, countingFile{f, &c.n}, nil
}

func TestTorrentDownloadURL(t *testing.T) {
	r, w := setup(t, func() {
		config.Default.ForceRandomFilename = true
	})

	req := httptest.NewRequestWithContext(t.Context(),
		http.MethodPut, "/upload/my%20photo.txt", strings.NewReader("content"),
	)
	req.Header.Set("Accept", "application/json")
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)
	var res RespOkJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	require.NotEqual(t, res.OriginalName, res.Filename)

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/torrent/"+res.Filename, nil))
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Header().Get("Content-Disposition"), url.PathEscape(res.OriginalName)+".torrent")
	var decoded torrent.Torrent
	require.NoError(t, bencode.DecodeBytes(w.Body.Bytes(), &decoded))
	assert.Equal(t, res.OriginalName, decoded.Info.Name)
	require.Len(t, decoded.URLList, 1)

	u, err := url.Parse(decoded.URLList[0])
	require.NoError(t, err)
	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, u.EscapedPath(), nil))
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "content", w.Body.String())
}

func TestDeleteWithoutStoredKey(t *testing.T) {
	r, w := setup(t, nil)
	_, err := config.StorageBackend.Put(t.Context(), strings.NewReader("content"), "file.txt", 0, backends.PutOptions{})
	require.NoError(t, err)

	r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodDelete, "/file.txt", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	exists, err := config.StorageBackend.Exists(t.Context(), "file.txt")
	require.NoError(t, err)
	assert.True(t, exists)
}

type presignedBackend struct {
	backends.StorageBackend
}

func (presignedBackend) PresignedOrigin(context.Context) (string, error) {
	return "https://bucket.example.com", nil
}

//nolint:unparam
func (presignedBackend) GetPresignedURL(_ context.Context, key, disposition string) (*url.URL, error) {
	q := url.Values{"disposition": {disposition}}
	return &url.URL{Scheme: "https", Host: "bucket.example.com", Path: "/" + key, RawQuery: q.Encode()}, nil
}

func TestPresignedURLs(t *testing.T) {
	r, _ := setup(t, func() {
		config.Default.S3.PresignedURLs = true
	})
	config.StorageBackend = presignedBackend{config.StorageBackend}
	do := func(method, target string, header http.Header) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, target, strings.NewReader("content"))
		req.Header = header
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	protected := http.Header{"Linx-Access-Key": {"secret"}}
	require.Equal(t, http.StatusOK, do(http.MethodPut, "/upload/file.txt", protected).Code)

	w := do(http.MethodGet, "/file.txt", http.Header{"Accept": {"application/json"}, "Linx-Access-Key": {"secret"}})
	require.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Empty(t, w.Header().Get("ETag"))
	assert.Empty(t, w.Header().Get("Last-Modified"))
	var res handlers.DisplayJSON
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
	assert.Contains(t, res.DirectURL, "https://bucket.example.com/file.txt")

	u, err := url.Parse(res.DownloadURL)
	require.NoError(t, err)
	assert.Equal(t, "/selif/file.txt", u.Path)

	w = do(http.MethodGet, u.RequestURI(), http.Header{})
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	w = do(http.MethodGet, u.RequestURI(), protected)
	assert.Equal(t, http.StatusFound, w.Code)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Contains(t, w.Header().Get("Location"), "https://bucket.example.com/file.txt?disposition=attachment")

	// Streamed files would stop working once a signed URL expires
	meta, err := config.StorageBackend.Head(t.Context(), "file.txt")
	require.NoError(t, err)
	for _, mimetype := range []string{"audio/mpeg", "video/mp4", "application/pdf"} {
		meta.Mimetype = mimetype
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/file.txt", nil)
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		handlers.FileDisplay(w, req, "file.txt", meta)
		var res handlers.DisplayJSON
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
		assert.NotContains(t, res.DirectURL, "bucket.example.com", mimetype)
		assert.NotEmpty(t, w.Header().Get("ETag"), mimetype)
	}

	// CLI clients may not follow redirects
	w = do(http.MethodGet, u.RequestURI(), http.Header{"Linx-Access-Key": {"secret"}, "User-Agent": {"curl/8.0"}})
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "content", w.Body.String())
}

func TestConcurrentUploads(t *testing.T) {
	for _, deleteKey := range []string{"", "attacker"} {
		t.Run("delete key "+strconv.Quote(deleteKey), func(t *testing.T) {
			r, _ := setup(t, nil)
			put := func(body io.Reader, key string) RespOkJSON {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/upload/file.txt", body)
				req.Header.Set("Accept", "application/json")
				req.Header.Set("Linx-Delete-Key", key)
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				var res RespOkJSON
				if assert.Equal(t, http.StatusOK, w.Code) {
					assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &res))
				}
				return res
			}
			get := func(name string) string {
				w := httptest.NewRecorder()
				r.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/selif/"+name, nil))
				return w.Body.String()
			}

			// Start a slow upload, then upload the same name before it finishes
			pr, pw := io.Pipe()
			victim := make(chan RespOkJSON)
			go func() { victim <- put(pr, "victim") }()
			_, err := io.WriteString(pw, strings.Repeat("v", 64*bytefmt.KiB))
			require.NoError(t, err)
			attacker := put(strings.NewReader("attacker"), deleteKey)
			_, err = io.WriteString(pw, "end")
			require.NoError(t, err)
			require.NoError(t, pw.Close())
			res := <-victim

			assert.NotEqual(t, res.Filename, attacker.Filename)
			assert.Equal(t, strings.Repeat("v", 64*bytefmt.KiB)+"end", get(res.Filename))
			assert.Equal(t, "attacker", get(attacker.Filename))
		})
	}
}

func TestTorrentHashing(t *testing.T) {
	const size = 4 * bytefmt.MiB
	r, _ := setup(t, func() {
		config.Default.Limit.UploadMaxRequests = 100
		config.Default.Limit.FileMaxRequests = 100
	})
	backend := &countingBackend{StorageBackend: config.StorageBackend}
	config.StorageBackend = backend

	upload := func(content string) {
		req := httptest.NewRequestWithContext(t.Context(),
			http.MethodPut, "/upload/torrent.bin", strings.NewReader(content),
		)
		req.Header.Set("Linx-Delete-Key", "delete")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
	}
	get := func(ctx context.Context) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "/torrent/torrent.bin", nil))
		return w
	}

	upload(strings.Repeat("a", size))

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	get(canceled)
	assert.Less(t, backend.n.Load(), int64(size), "should stop when the client disconnects")

	backend.n.Store(0)
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() { assert.Equal(t, http.StatusOK, get(t.Context()).Code) })
	}
	wg.Wait()
	assert.LessOrEqual(t, backend.n.Load(), int64(2*size), "should reuse the hashes")

	first := get(t.Context()).Body.String()
	upload(strings.Repeat("b", size))
	assert.NotEqual(t, first, get(t.Context()).Body.String(), "should hash replaced files again")
}

func TestFormBodyLimit(t *testing.T) {
	r, _ := setup(t, func() {
		config.Default.RemoteUpload.Enabled = true
		config.Default.RemoteUpload.AuthFile = writeAuthFile(t, "remote-key")
	})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/upload/file.txt", strings.NewReader("content"))
	req.Header.Set("Linx-Access-Key", "secret")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code)

	tests := []struct{ method, target string }{
		{http.MethodGet, "/file.txt"},
		{http.MethodPost, "/file.txt"},
		{http.MethodGet, "/selif/file.txt"},
		{http.MethodGet, "/torrent/file.txt"},
		{http.MethodGet, "/upload"},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			var b bytes.Buffer
			mw := multipart.NewWriter(&b)
			fw, err := mw.CreateFormFile("file", "big")
			require.NoError(t, err)
			_, err = fw.Write(make([]byte, 8*bytefmt.MiB))
			require.NoError(t, err)
			require.NoError(t, mw.Close())

			body := &countingReader{r: &b}
			req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.target, body)
			req.Header.Set("Content-Type", mw.FormDataContentType())
			req.Header.Set("Accept", "application/json")
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			assert.Equal(t, http.StatusUnauthorized, w.Code)
			assert.Less(t, body.n, int64(bytefmt.MiB))
		})
	}

	t.Run("small form still works", func(t *testing.T) {
		var b bytes.Buffer
		mw := multipart.NewWriter(&b)
		require.NoError(t, mw.WriteField("access_key", "secret"))
		require.NoError(t, mw.Close())

		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/file.txt", &b)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.Header.Set("Accept", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	})
}

func TestAuthRoutes(t *testing.T) {
	const authKey = "authkey"
	tests := []struct {
		method, target string
		want           int // Status with a valid key
	}{
		{http.MethodPost, "/api/auth", http.StatusOK},
		{http.MethodPost, "/upload", http.StatusBadRequest},
		{http.MethodPut, "/upload", http.StatusOK},
		{http.MethodPut, "/upload/file.txt", http.StatusOK},
		{http.MethodDelete, "/missing.txt", http.StatusNotFound},
		{http.MethodPost, "/missing.txt", http.StatusNotFound},
		{http.MethodGet, "/auth", http.StatusFound},
	}
	for _, tt := range tests {
		t.Run(tt.method+" "+tt.target, func(t *testing.T) {
			r, _ := setup(t, func() {
				config.Default.Auth.File = writeAuthFile(t, authKey)
				config.Default.Limit.UploadMaxRequests = 3
				config.Default.Limit.FileMaxRequests = 3
			})
			do := func(key string) int {
				req := httptest.NewRequestWithContext(t.Context(), tt.method, tt.target, strings.NewReader("content"))
				req.Header.Set("Accept", "application/json")
				if key != "" {
					req.Header.Set("Linx-Api-Key", key)
				}
				w := httptest.NewRecorder()
				r.ServeHTTP(w, req)
				return w.Code
			}

			assert.Equal(t, http.StatusUnauthorized, do(""))
			assert.Equal(t, http.StatusUnauthorized, do("wrong"))
			assert.Equal(t, tt.want, do(authKey))
			assert.Equal(t, http.StatusTooManyRequests, do("wrong"))
		})
	}
}

func TestRemoteUploadAuth(t *testing.T) {
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "content")
	}))
	t.Cleanup(remote.Close)

	const authKey, remoteKey = "auth-key", "remote-key"
	tests := []struct {
		name             string
		auth, remoteAuth bool
		key              string
		want             int
	}{
		{"no auth", false, false, "", http.StatusOK},
		{"auth file without key", true, false, "", http.StatusUnauthorized},
		{"auth file with wrong key", true, false, "wrong", http.StatusUnauthorized},
		{"auth file with key", true, false, authKey, http.StatusOK},
		{"remote file without key", false, true, "", http.StatusUnauthorized},
		{"remote file with key", false, true, remoteKey, http.StatusOK},
		{"remote file takes precedence", true, true, authKey, http.StatusUnauthorized},
		{"both files with remote key", true, true, remoteKey, http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mux, _ := setup(t, func() {
				config.Default.RemoteUpload.Enabled = true
				config.Default.RemoteUpload.AllowPrivate = true
				config.Default.Limit.UploadMaxRequests = 100
				if tt.auth {
					config.Default.Auth.File = writeAuthFile(t, authKey)
				}
				if tt.remoteAuth {
					config.Default.RemoteUpload.AuthFile = writeAuthFile(t, remoteKey)
				}
			})

			do := func(query url.Values, header string) int {
				query.Set("url", remote.URL+"/file.txt")
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/upload?"+query.Encode(), nil)
				req.Header.Set("Accept", "application/json")
				if header != "" {
					req.Header.Set("Linx-Api-Key", header)
				}
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				return w.Code
			}
			assert.Equal(t, tt.want, do(url.Values{"key": {tt.key}}, ""), "query")
			assert.Equal(t, tt.want, do(url.Values{}, tt.key), "header")
		})
	}
}
