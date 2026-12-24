package config

import (
	"errors"
	"os"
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
		if err := k.Load(rawbytes.Provider(cfgContents), TOMLParser{}); err != nil {
			return err
		}
	}

	// Load envs
	const envPrefix = "LINX_"
	if err := k.Load(env.Provider(".", env.Opt{
		Prefix: envPrefix,
		TransformFunc: func(k, v string) (string, any) {
			k = strings.TrimPrefix(k, envPrefix)
			k = strings.ToLower(k)
			k = strings.ReplaceAll(k, "_", "-")
			return nestedKey(k), v
		},
	}), nil); err != nil {
		return err
	}

	// Reapply changed flags, since the file and envs may have overridden them
	var flagErr error
	cmd.Flags().Visit(func(f *pflag.Flag) {
		if key := nestedKey(f.Name); parsed.Exists(key) {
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

// nestedKey converts a flag or env name to its config key.
func nestedKey(name string) string {
	for _, section := range []string{"tls", "auth", "s3", "limit", "header"} {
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
	return nil
}
