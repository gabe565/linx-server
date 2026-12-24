package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func load(t *testing.T, file string, args ...string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte(file), 0o600))

	c := New()
	cmd := &cobra.Command{}
	c.RegisterServeFlags(cmd)
	require.NoError(t, cmd.ParseFlags(append([]string{"--config", path}, args...)))
	require.NoError(t, c.Load(cmd))
	return c
}

func TestLoad_FlagsOverrideFile(t *testing.T) {
	example, err := os.ReadFile("../../config_example.toml")
	require.NoError(t, err)

	// Matches the empty lists in the example config
	const emptyLists = "trusted-proxies = []\nallow-referrers = []\napp-previous-keys = []\n"

	values := map[string]string{
		"string":   "changed",
		"duration": "1h23m0s",
		"bool":     "",
	}
	overrides := map[string]string{
		FlagMaxSize:         "1500000",
		FlagUploadMaxMemory: "1500000",
		FlagSiteURL:         "https://example.com/linx/",
	}

	cmd := &cobra.Command{}
	New().RegisterServeFlags(cmd)
	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		if f.Name == FlagConfig {
			return
		}
		t.Run(f.Name, func(t *testing.T) {
			value, ok := overrides[f.Name]
			if !ok {
				value, ok = values[f.Value.Type()]
				require.True(t, ok, "no test value for type %s", f.Value.Type())
			}
			if f.Value.Type() == "bool" {
				value = "true"
				if f.DefValue == "true" {
					value = "false"
				}
			}

			arg := "--" + f.Name + "=" + value
			want := load(t, emptyLists, arg)
			assert.NotEqual(t, want, load(t, emptyLists), "flag should change the config")
			assert.Equal(t, want, load(t, string(example), arg))
		})
	})
}

func TestLoad_Precedence(t *testing.T) {
	const file = "max-expiry = '1h'\nmax-size = '1 MiB'\n[auth]\nfile = 'from-file'\n"

	c := load(t, file)
	assert.Equal(t, "from-file", c.Auth.File)
	assert.Equal(t, time.Hour, c.MaxExpiry.Duration)
	assert.Equal(t, Bytes(1<<20), c.MaxSize)

	t.Setenv("LINX_AUTH_FILE", "from-env")
	t.Setenv("LINX_MAX_EXPIRY", "2h")
	c = load(t, file)
	assert.Equal(t, "from-env", c.Auth.File)
	assert.Equal(t, 2*time.Hour, c.MaxExpiry.Duration)

	c = load(t, file, "--auth-file=from-flag", "--max-size=1500000")
	assert.Equal(t, "from-flag", c.Auth.File)
	assert.Equal(t, Bytes(1500000), c.MaxSize)
	assert.Equal(t, 2*time.Hour, c.MaxExpiry.Duration)
}

func TestLoad_DeprecatedRemoteUpload(t *testing.T) {
	const oldFile = "remote-uploads = true\n[auth]\nremote-file = 'old-file'\n"
	const newFile = "[remote-upload]\nenabled = false\nauth-file = 'new-file'\n"
	want := RemoteUpload{Enabled: true, AuthFile: "old-file"}

	t.Run("file", func(t *testing.T) {
		assert.Equal(t, want, load(t, oldFile).RemoteUpload)
	})

	t.Run("env", func(t *testing.T) {
		t.Setenv("LINX_REMOTE_UPLOADS", "true")
		t.Setenv("LINX_AUTH_REMOTE_FILE", "old-file")
		assert.Equal(t, want, load(t, "").RemoteUpload)
		assert.Equal(t, want, load(t, newFile).RemoteUpload,
			"old envs should override new file values")
	})

	t.Run("flags", func(t *testing.T) {
		args := []string{"--remote-uploads", "--auth-remote-file=old-file"}
		assert.Equal(t, want, load(t, "", args...).RemoteUpload)
		assert.Equal(t, want, load(t, newFile, args...).RemoteUpload,
			"old flags should override new file values")
	})

	t.Run("new values win", func(t *testing.T) {
		c := load(t, oldFile+newFile)
		assert.Equal(t, RemoteUpload{AuthFile: "new-file"}, c.RemoteUpload)

		t.Setenv("LINX_REMOTE_UPLOAD_AUTH_FILE", "new-env")
		assert.Equal(t, "new-env", load(t, oldFile).RemoteUpload.AuthFile)
	})

	t.Run("empty auth file does not replace the old one", func(t *testing.T) {
		assert.Equal(t, "old-file", load(t, oldFile+"[remote-upload]\nauth-file = ''\n").RemoteUpload.AuthFile)
	})
}

func TestValidate_ClientIPHeader(t *testing.T) {
	c := New()
	c.ClientIPHeader = "X-Real-IP"
	require.Error(t, c.Validate(), "any client could fake its IP")
	c.TrustedProxies = []string{"10.0.0.0/8"}
	require.NoError(t, c.Validate())
}

func TestValidate_S3PublicEndpoint(t *testing.T) {
	c := New()
	c.S3.PublicEndpoint = "https://s3.example.com"
	require.Error(t, c.Validate(), "signing would look up the region from the public endpoint")
	c.S3.Region = "us-east-1"
	require.NoError(t, c.Validate())
}

func TestLoad_EnvLists(t *testing.T) {
	const file = "trusted-proxies = ['192.0.2.0/24']\n"
	want := []string{"10.0.0.0/8", "192.168.0.0/16"}

	t.Setenv("LINX_TRUSTED_PROXIES", "10.0.0.0/8, 192.168.0.0/16")
	t.Setenv("LINX_ALLOW_REFERRERS", "https://a.example.com,https://b.example.com")
	t.Setenv("LINX_APP_PREVIOUS_KEYS", "one,two,")
	c := load(t, file)
	assert.Equal(t, want, c.TrustedProxies)
	assert.Equal(t, []string{"https://a.example.com", "https://b.example.com"}, c.AllowReferrers)
	assert.Equal(t, []string{"one", "two"}, c.AppPreviousKeys)

	t.Setenv("LINX_TRUSTED_PROXIES", "10.0.0.0/8")
	assert.Equal(t, want[:1], load(t, file).TrustedProxies)

	t.Setenv("LINX_TRUSTED_PROXIES", "")
	assert.Empty(t, load(t, file).TrustedProxies)
}
