package config

import (
	"cmp"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gabe565.com/linx-server/internal/backends"
	"gabe565.com/utils/bytefmt"
)

type Config struct {
	Bind             string   `toml:"bind"`
	FilesPath        string   `toml:"files-path"         comment:"Path to files directory"`
	MetaPath         string   `toml:"meta-path"          comment:"Path to metadata directory"`
	SiteName         string   `toml:"site-name"`
	SiteURL          URL      `toml:"site-url"`
	ViteURL          string   `toml:"vite-url,omitempty"`
	SelifPath        string   `toml:"selif-path"         comment:"Path relative to site base url where files are accessed directly"`
	TrustedProxies   []string `toml:"trusted-proxies"    comment:"CIDR ranges of reverse proxies whose X-Forwarded-For headers are trusted"`
	ClientIPHeader   string   `toml:"client-ip-header"   comment:"Header that the trusted proxies set to the client IP, used instead of X-Forwarded-For (e.g. X-Real-IP).\nThe proxy must replace any value sent by the client."`
	GracefulShutdown Duration `toml:"graceful-shutdown"  comment:"Maximum time to wait for requests to finish during shutdown"`

	MaxSize               Bytes    `toml:"max-size"                 comment:"Maximum upload file size"`
	MaxExpiry             Duration `toml:"max-expiry"               comment:"Maximum expiration time (a value of 0s means no expiry)"`
	UploadMaxMemory       Bytes    `toml:"upload-max-memory"        comment:"Maximum memory to buffer multipart uploads; excess is written to temp files"`
	AllowHotlink          bool     `toml:"allow-hotlink"            comment:"Allow hot-linking of files"`
	AllowReferrers        []string `toml:"allow-referrers"          comment:"Allow some referrers even if hot-linking is disabled."`
	NoDirectAgents        bool     `toml:"no-direct-agents"         comment:"Disable serving files directly for wget/curl user agents"`
	ForceRandomFilename   bool     `toml:"force-random-filename"    comment:"Force all uploads to use a random filename"`
	RandomFilenameLength  int      `toml:"random-filename-length"`
	RandomDeleteKeyLength int      `toml:"random-delete-key-length"`
	KeepOriginalFilename  bool     `toml:"keep-original-filename"   comment:"Download as the original filename instead of random filename"`
	NoLogs                bool     `toml:"no-logs"                  comment:"Remove stdout output for each request"`
	NoTorrent             bool     `toml:"no-torrent"               comment:"Disable the torrent file endpoint"`

	CleanupEvery Duration `toml:"cleanup-every" comment:"How often to clean up expired files. A value of 0 means files will be cleaned up as they are accessed."`

	CustomPagesPath string `toml:"custom-pages-path" comment:"Path to directory containing .md files to render as custom pages"`

	AppKey          string   `toml:"app-key"           comment:"Optional secret used to hash per-file access/delete keys."`
	AppPreviousKeys []string `toml:"app-previous-keys" comment:"Previously-used app-keys, still accepted during rotation."`

	TLS          TLS          `toml:"tls"           comment:"TLS (HTTPS) configuration"`
	Auth         Auth         `toml:"auth"`
	RemoteUpload RemoteUpload `toml:"remote-upload" comment:"Upload files by URL"`
	S3           S3           `toml:"s3"            comment:"S3-compatible storage configuration"`
	Limit        Limit        `toml:"limit"         comment:"Configure rate limits"`
	Header       Header       `toml:"header"        comment:"Modify request/response headers"`
}

func (c *Config) AppKeys() []string {
	return append([]string{c.AppKey}, c.AppPreviousKeys...)
}

// RemoteAuthFile returns the auth file that protects remote uploads.
func (c *Config) RemoteAuthFile() string {
	return cmp.Or(c.RemoteUpload.AuthFile, c.Auth.File)
}

type TLS struct {
	Cert string `toml:"cert"`
	Key  string `toml:"key"`
}

type Auth struct {
	CookieExpiry Duration `toml:"cookie-expiry" comment:"Expiration time for access key cookies (set to 0s to use session cookies)"`
	Basic        bool     `toml:"basic"         comment:"Allow logging in with basic auth password"`
	File         string   `toml:"file"          comment:"Path to a file containing newline-separated scrypted auth keys"`
}

type RemoteUpload struct {
	Enabled      bool   `toml:"enabled"       comment:"Enable remote uploads (/upload?url=https://...)"`
	AllowPrivate bool   `toml:"allow-private" comment:"Allow fetching from private and internal addresses.\nThis lets uploaders read internal services that the server can reach."`
	AuthFile     string `toml:"auth-file"     comment:"Path to a file containing newline-separated scrypted auth keys for remote uploads (defaults to the auth file)"`
}

type S3 struct {
	Endpoint       string `toml:"endpoint"`
	Region         string `toml:"region"`
	Bucket         string `toml:"bucket"`
	PublicEndpoint string `toml:"public-endpoint"  comment:"Endpoint for presigned URLs, if browsers can't reach the main endpoint (e.g. https://s3.example.com).\nRequires region, since linx may not be able to look it up from this endpoint."`
	ForcePathStyle bool   `toml:"force-path-style" comment:"Force path-style addressing for S3 (e.g. https://s3.amazonaws.com/linx/example.txt)"`
	PresignedURLs  bool   `toml:"presigned-urls"   comment:"Serve presigned S3 URLs in file metadata for direct bucket fetches. Requires bucket CORS.\nFaster, but exposes hashed access/delete keys in S3 response headers\n(safe with random keys; weak user-set keys are offline-brute-forceable)."`
}

type Limit struct {
	UploadMaxRequests int      `toml:"upload-max-requests"`
	UploadInterval    Duration `toml:"upload-interval"`

	FileMaxRequests int      `toml:"file-max-requests"`
	FileInterval    Duration `toml:"file-interval"`
}

type Header struct {
	AddHeaders         map[string]string `toml:"add-headers,inline"`
	ReferrerPolicy     string            `toml:"referrer-policy"`
	FileReferrerPolicy string            `toml:"file-referrer-policy"`
}

func New() *Config {
	c := &Config{
		Bind:                  "127.0.0.1:8080",
		FilesPath:             "data/files",
		MetaPath:              "data/meta",
		SiteName:              "Linx",
		SelifPath:             "selif",
		GracefulShutdown:      Duration{30 * time.Second},
		MaxSize:               4 * bytefmt.GiB,
		UploadMaxMemory:       32 * bytefmt.MiB,
		ForceRandomFilename:   true,
		RandomFilenameLength:  8,
		RandomDeleteKeyLength: 32,
		KeepOriginalFilename:  true,
		CleanupEvery:          Duration{time.Hour},
		Limit: Limit{
			UploadMaxRequests: 5,
			UploadInterval:    Duration{15 * time.Second},
			FileMaxRequests:   20,
			FileInterval:      Duration{10 * time.Second},
		},
		Header: Header{
			AddHeaders:         map[string]string{},
			ReferrerPolicy:     "same-origin",
			FileReferrerPolicy: "same-origin",
		},
	}
	if os.Getenv("LINX_DEFAULTS") == "container" {
		c.Bind = ":8080"
		c.FilesPath = "/data/files"
		c.MetaPath = "/data/meta"
	}
	return c
}

//nolint:gochecknoglobals
var (
	Default        = New()
	StorageBackend backends.StorageBackend
	TimeStarted    time.Time
	RemoteAuthKeys []string
	CustomPages    []string
)

func getDefaultFile() (string, error) {
	const configDir, configFile = "linx-server", "config.toml"
	var dir string
	switch runtime.GOOS {
	case "darwin":
		if xdgConfigHome := os.Getenv("XDG_CONFIG_HOME"); xdgConfigHome != "" {
			dir = filepath.Join(xdgConfigHome, configDir)
			break
		}
		fallthrough
	default:
		var err error
		dir, err = os.UserConfigDir()
		if err != nil {
			return "", err
		}

		dir = filepath.Join(dir, configDir)
	}
	return filepath.Join(dir, configFile), nil
}

func (c *Config) MaxExpirySeconds() uint64 {
	return uint64(c.MaxExpiry.Seconds())
}

const typeString = "string"
