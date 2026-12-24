package config

import (
	"cmp"
	"errors"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"gabe565.com/utils/must"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/rawbytes"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func (c *Config) Load(cmd *cobra.Command) error {
	k := koanf.New(".")

	// Load default config, which already includes parsed flag values
	if err := k.Load(structs.Provider(c, "toml"), nil); err != nil {
		return err
	}
	parsed := k.Copy()

	// Find config file
	cfgFile := must.Must2(cmd.Flags().GetString(FlagConfig))
	if cfgFile == "" {
		var err error
		cfgFile, err = getDefaultFile()
		if err != nil {
			return err
		}
	}
	if strings.Contains(cfgFile, "$HOME") {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}

		cfgFile = strings.Replace(cfgFile, "$HOME", home, 1)
	}

	// Load config file
	cfgContents, err := os.ReadFile(cfgFile)
	if err != nil && !os.IsNotExist(err) {
		return err
	}

	if len(cfgContents) != 0 {
		if err := loadLayer(k, rawbytes.Provider(cfgContents), TOMLParser{}); err != nil {
			return err
		}
	}

	// Load envs
	const envPrefix = "LINX_"
	if err := loadLayer(k, env.Provider(".", env.Opt{
		Prefix: envPrefix,
		TransformFunc: func(k, v string) (string, any) {
			k = strings.TrimPrefix(k, envPrefix)
			k = strings.ToLower(k)
			k = strings.ReplaceAll(k, "_", "-")
			k = nestedKey(k)
			if _, ok := parsed.Get(k).([]string); ok {
				return k, splitList(v)
			}
			return k, v
		},
	}), nil); err != nil {
		return err
	}

	// Reapply changed flags, since the file and envs may have overridden them
	var flagErr error
	cmd.Flags().Visit(func(f *pflag.Flag) {
		key := nestedKey(f.Name)
		key = cmp.Or(deprecatedKeys()[key], key)
		if parsed.Exists(key) {
			k.Delete(key)
			flagErr = errors.Join(flagErr, k.Set(key, parsed.Get(key)))
		}
	})
	if flagErr != nil {
		return flagErr
	}

	if err := k.UnmarshalWithConf("", c, koanf.UnmarshalConf{Tag: "toml"}); err != nil {
		return err
	}
	return c.Validate()
}

// deprecatedKeys maps old config keys to their replacements.
func deprecatedKeys() map[string]string {
	return map[string]string{
		"remote-uploads":   "remote-upload.enabled",
		"auth.remote-file": "remote-upload.auth-file",
	}
}

// loadLayer merges a config source into k, and moves deprecated keys to their replacements.
// Each source is handled separately, so an old env still overrides a new key in the file.
func loadLayer(k *koanf.Koanf, provider koanf.Provider, parser koanf.Parser) error {
	layer := koanf.New(k.Delim())
	if err := layer.Load(provider, parser); err != nil {
		return err
	}

	for _, oldKey := range slices.Sorted(maps.Keys(deprecatedKeys())) {
		if !layer.Exists(oldKey) {
			continue
		}
		newKey := deprecatedKeys()[oldKey]
		slog.Warn("Config option is deprecated", "option", oldKey, "replacement", newKey)
		// An empty value doesn't count, since ignoring an old auth file would change who can upload
		if v := layer.Get(newKey); v == nil || v == "" {
			if err := layer.Set(newKey, layer.Get(oldKey)); err != nil {
				return err
			}
		}
		layer.Delete(oldKey)
	}
	return k.Merge(layer)
}

// splitList splits a comma-separated env value.
func splitList(s string) []string {
	list := []string{}
	for v := range strings.SplitSeq(s, ",") {
		if v = strings.TrimSpace(v); v != "" {
			list = append(list, v)
		}
	}
	return list
}

// nestedKey converts a flag or env name to its config key.
func nestedKey(name string) string {
	for _, section := range []string{"tls", "auth", "remote-upload", "s3", "limit", "header"} {
		if key, ok := strings.CutPrefix(name, section+"-"); ok {
			return section + "." + key
		}
	}
	return name
}

//nolint:err113
func (c *Config) Validate() error {
	if c.S3.PresignedURLs && c.AppKey == "" {
		return errors.New("app-key must be set when s3.presigned-urls is enabled")
	}
	if c.S3.PublicEndpoint != "" && c.S3.Region == "" {
		return errors.New("s3.region must be set when s3.public-endpoint is set")
	}
	if c.ClientIPHeader != "" && len(c.TrustedProxies) == 0 {
		return errors.New("trusted-proxies must be set when client-ip-header is set")
	}
	return nil
}
