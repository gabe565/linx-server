package config

import (
	"os"
	"strings"

	"gabe565.com/utils/must"
	"github.com/spf13/cobra"
)

const (
	FlagConfig                   = "config"
	FlagBind                     = "bind"
	FlagFilesPath                = "files-path"
	FlagMetaPath                 = "meta-path"
	FlagNoLogs                   = "no-logs"
	FlagAuthBasic                = "auth-basic"
	FlagAllowHotlink             = "allow-hotlink"
	FlagSiteName                 = "site-name"
	FlagSiteURL                  = "site-url"
	FlagSelifPath                = "selif-path"
	FlagGracefulShutdown         = "graceful-shutdown"
	FlagMaxSize                  = "max-size"
	FlagMaxExpiry                = "max-expiry"
	FlagUploadMaxMemory          = "upload-max-memory"
	FlagTLSCert                  = "tls-cert"
	FlagTLSKey                   = "tls-key"
	FlagRemoteUploadEnabled      = "remote-upload-enabled"
	FlagRemoteUploadAllowPrivate = "remote-upload-allow-private"
	FlagRemoteUploadAuthFile     = "remote-upload-auth-file"
	FlagAuthFile                 = "auth-file"
	FlagNoDirectAgents           = "no-direct-agents"
	FlagS3Endpoint               = "s3-endpoint"
	FlagS3Region                 = "s3-region"
	FlagS3Bucket                 = "s3-bucket"
	FlagS3ForcePathStyle         = "s3-force-path-style"
	FlagForceRandomFilename      = "force-random-filename"
	FlagAuthCookieExpiry         = "auth-cookie-expiry"
	FlagCustomPagesPath          = "custom-pages-path"
	FlagCleanupEvery             = "cleanup-every"

	// Deprecated flags.
	flagRemoteUploads  = "remote-uploads"
	flagAuthRemoteFile = "auth-remote-file"
)

func (c *Config) RegisterBasicFlags(cmd *cobra.Command) {
	fs := cmd.Flags()
	confPath := os.Getenv("LINX_CONFIG")
	if confPath == "" {
		confPath, _ = getDefaultFile()
		if home, err := os.UserHomeDir(); err == nil && home != "/" {
			confPath = strings.Replace(confPath, home, "$HOME", 1)
		}
	}
	fs.StringP(FlagConfig, "c", confPath, "Path to the config file")
	fs.StringVar(&c.FilesPath, FlagFilesPath, c.FilesPath, "Path to files directory")
	fs.StringVar(&c.MetaPath, FlagMetaPath, c.MetaPath, "Path to metadata directory")
	fs.BoolVar(&c.NoLogs, FlagNoLogs, c.NoLogs, "Remove logging of each request")

	fs.StringVar(&c.S3.Endpoint, FlagS3Endpoint, c.S3.Endpoint, "S3 endpoint")
	fs.StringVar(&c.S3.Region, FlagS3Region, c.S3.Region, "S3 region")
	fs.StringVar(&c.S3.Bucket, FlagS3Bucket, c.S3.Bucket, "S3 bucket to use for files and metadata")
	fs.BoolVar(&c.S3.ForcePathStyle, FlagS3ForcePathStyle, c.S3.ForcePathStyle,
		"Force path-style addressing for S3 (e.g. https://s3.amazonaws.com/linx/example.txt)",
	)
}

func (c *Config) RegisterServeFlags(cmd *cobra.Command) {
	c.RegisterBasicFlags(cmd)

	fs := cmd.Flags()
	fs.StringVar(&c.Bind, FlagBind, c.Bind, "Host to bind to")
	fs.BoolVar(&c.Auth.Basic, FlagAuthBasic, c.Auth.Basic, "Allow logging in with basic auth password")
	fs.BoolVar(&c.AllowHotlink, FlagAllowHotlink, c.AllowHotlink, "Allow hot-linking of files")
	fs.StringVar(&c.SiteName, FlagSiteName, c.SiteName, "Name of the site")
	fs.Var(&c.SiteURL, FlagSiteURL, "Site base url")
	fs.StringVar(&c.SelifPath, FlagSelifPath, c.SelifPath,
		"Path relative to site base url where files are accessed directly",
	)
	fs.DurationVar(&c.GracefulShutdown.Duration, FlagGracefulShutdown, c.GracefulShutdown.Duration,
		"Maximum time to wait for requests to finish during shutdown",
	)
	fs.Var(&c.MaxSize, FlagMaxSize, "Maximum upload file size")
	fs.DurationVar(&c.MaxExpiry.Duration, FlagMaxExpiry, c.MaxExpiry.Duration,
		"Maximum expiration time. A value of 0 means no expiry.",
	)
	fs.Var(&c.UploadMaxMemory, FlagUploadMaxMemory,
		"Maximum memory to buffer multipart uploads; excess is written to temp files",
	)
	fs.StringVar(&c.TLS.Cert, FlagTLSCert, c.TLS.Cert, "Path to ssl certificate (for https)")
	fs.StringVar(&c.TLS.Key, FlagTLSKey, c.TLS.Key, "Path to ssl key (for https)")
	fs.BoolVar(&c.RemoteUpload.Enabled, FlagRemoteUploadEnabled, c.RemoteUpload.Enabled,
		"Enable remote uploads (/upload?url=https://...)",
	)
	fs.BoolVar(&c.RemoteUpload.AllowPrivate, FlagRemoteUploadAllowPrivate, c.RemoteUpload.AllowPrivate,
		"Allow remote uploads to fetch from private and internal addresses",
	)
	fs.StringVar(&c.Auth.File, FlagAuthFile, c.Auth.File,
		"Path to a file containing newline-separated scrypted auth keys",
	)
	fs.StringVar(&c.RemoteUpload.AuthFile, FlagRemoteUploadAuthFile, c.RemoteUpload.AuthFile,
		"Path to a file containing newline-separated scrypted auth keys for remote uploads (defaults to the auth file)",
	)
	fs.BoolVar(&c.NoDirectAgents, FlagNoDirectAgents, c.NoDirectAgents,
		"Disable serving files directly for wget/curl user agents",
	)
	fs.BoolVar(&c.ForceRandomFilename, FlagForceRandomFilename, c.ForceRandomFilename,
		"Force all uploads to use a random filename",
	)
	fs.DurationVar(&c.Auth.CookieExpiry.Duration, FlagAuthCookieExpiry, c.Auth.CookieExpiry.Duration,
		"Expiration time for access key cookies in seconds (set 0 to use session cookies)",
	)
	fs.StringVar(&c.CustomPagesPath, FlagCustomPagesPath, c.CustomPagesPath,
		"Path to directory containing .md files to render as custom pages",
	)
	fs.DurationVar(&c.CleanupEvery.Duration, FlagCleanupEvery, c.CleanupEvery.Duration,
		"How often to clean up expired files. A value of 0 means files will be cleaned up as they are accessed.",
	)

	fs.BoolVar(&c.RemoteUpload.Enabled, flagRemoteUploads, c.RemoteUpload.Enabled, "")
	must.Must(fs.MarkDeprecated(flagRemoteUploads, "use --"+FlagRemoteUploadEnabled+" instead"))
	fs.StringVar(&c.RemoteUpload.AuthFile, flagAuthRemoteFile, c.RemoteUpload.AuthFile, "")
	must.Must(fs.MarkDeprecated(flagAuthRemoteFile, "use --"+FlagRemoteUploadAuthFile+" instead"))
}
