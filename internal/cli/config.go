package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/mexirica/strata/internal/content/chunker"
	"github.com/mexirica/strata/internal/content/cid"
	"github.com/mexirica/strata/internal/repository"
	"github.com/spf13/pflag"
	"github.com/spf13/viper"
	"go.yaml.in/yaml/v3"
)

type config struct {
	DataDir                  string `mapstructure:"data_dir" yaml:"data_dir"`
	HashAlgorithm            string `mapstructure:"hash_algorithm" yaml:"hash_algorithm"`
	MaxFileSize              int64  `mapstructure:"max_file_size" yaml:"max_file_size"`
	MaxChunks                int    `mapstructure:"max_chunks" yaml:"max_chunks"`
	MaxNameBytes             int    `mapstructure:"max_name_bytes" yaml:"max_name_bytes"`
	MaxConcurrentIngestions  int    `mapstructure:"max_concurrent_ingestions" yaml:"max_concurrent_ingestions"`
	MaxConcurrentMaintenance int    `mapstructure:"max_concurrent_maintenance" yaml:"max_concurrent_maintenance"`
}

func defaultConfig() config {
	return config{
		DataDir:                  ".strata/data",
		HashAlgorithm:            "blake3",
		MaxFileSize:              10 * 1024 * 1024 * 1024,
		MaxChunks:                40960,
		MaxNameBytes:             4096,
		MaxConcurrentIngestions:  4,
		MaxConcurrentMaintenance: 1,
	}
}

func loadConfig(path string) (config, error) {
	v := viper.New()
	v.SetConfigFile(path)
	v.SetEnvPrefix("STRATA")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	defaults := defaultConfig()
	v.SetDefault("data_dir", defaults.DataDir)
	v.SetDefault("hash_algorithm", defaults.HashAlgorithm)
	v.SetDefault("max_file_size", defaults.MaxFileSize)
	v.SetDefault("max_chunks", defaults.MaxChunks)
	v.SetDefault("max_name_bytes", defaults.MaxNameBytes)
	v.SetDefault("max_concurrent_ingestions", defaults.MaxConcurrentIngestions)
	v.SetDefault("max_concurrent_maintenance", defaults.MaxConcurrentMaintenance)
	if err := v.ReadInConfig(); err != nil {
		var parseErr viper.ConfigParseError
		if errors.As(err, &parseErr) {
			return config{}, fmt.Errorf("%w: read config %q: %w", ErrInvalidInput, path, err)
		}
		return config{}, fmt.Errorf("read config %q: %w", path, err)
	}
	var cfg config
	if err := v.Unmarshal(&cfg); err != nil {
		return config{}, fmt.Errorf("%w: decode config %q: %w", ErrInvalidInput, path, err)
	}
	if !filepath.IsAbs(cfg.DataDir) {
		cfg.DataDir = filepath.Join(filepath.Dir(path), cfg.DataDir)
	}
	return cfg, nil
}

func (c config) repositoryConfig() (repository.Config, error) {
	var algorithm cid.Algorithm
	switch strings.ToLower(c.HashAlgorithm) {
	case "blake3":
		algorithm = cid.AlgBlake3
	case "sha256":
		algorithm = cid.AlgSHA256
	default:
		return repository.Config{}, fmt.Errorf("%w: unsupported hash_algorithm %q", ErrInvalidInput, c.HashAlgorithm)
	}
	return repository.Config{
		DataDir:                  c.DataDir,
		HashAlgorithm:            algorithm,
		MaxFileSize:              c.MaxFileSize,
		MaxChunks:                c.MaxChunks,
		MaxNameBytes:             c.MaxNameBytes,
		MaxConcurrentIngestions:  c.MaxConcurrentIngestions,
		MaxConcurrentMaintenance: c.MaxConcurrentMaintenance,
	}, nil
}

func loadInitChunking(flags *pflag.FlagSet) (chunker.Config, error) {
	defaults := chunker.DefaultConfig()
	v := viper.New()
	v.SetEnvPrefix("STRATA")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()
	v.SetDefault("min_chunk_size", defaults.MinSize)
	v.SetDefault("normal_chunk_size", defaults.NormalSize)
	v.SetDefault("max_chunk_size", defaults.MaxSize)
	for key, flag := range map[string]string{
		"min_chunk_size":    "min-chunk-size",
		"normal_chunk_size": "normal-chunk-size",
		"max_chunk_size":    "max-chunk-size",
	} {
		if err := v.BindPFlag(key, flags.Lookup(flag)); err != nil {
			return chunker.Config{}, fmt.Errorf("bind %s: %w", flag, err)
		}
	}
	return chunker.Config{
		Algorithm:  chunker.FastCDC,
		MinSize:    v.GetInt("min_chunk_size"),
		NormalSize: v.GetInt("normal_chunk_size"),
		MaxSize:    v.GetInt("max_chunk_size"),
	}, nil
}

func ensureDefaultConfig(path string) error {
	if _, err := os.Stat(path); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect config file: %w", err)
	}
	data, err := yaml.Marshal(defaultConfig())
	if err != nil {
		return fmt.Errorf("encode config: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create config directory %q: %w", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write config %q: %w", path, err)
	}
	return nil
}
