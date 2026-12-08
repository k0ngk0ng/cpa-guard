package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/k0ngk0ng/cpa-guard/internal/mask"
)

const defaultConfigFile = "config.toml"

type guardSettings struct {
	AppPort         *int    `toml:"app_port,omitempty" env:"APP_PORT"`
	ListenAddr      *string `toml:"listen_addr,omitempty" env:"LISTEN_ADDR"`
	UpstreamURL     *string `toml:"upstream_url,omitempty" env:"UPSTREAM_URL"`
	MaxBodyBytes    *int64  `toml:"max_body_bytes,omitempty" env:"MAX_BODY_BYTES"`
	MemoryBodyBytes *int64  `toml:"memory_body_bytes,omitempty" env:"MEMORY_BODY_BYTES"`
	MaxInflight     *int    `toml:"max_inflight,omitempty" env:"MAX_INFLIGHT"`
	ConnectTimeout  *int64  `toml:"connect_timeout_ms,omitempty" env:"CONNECT_TIMEOUT_MS"`
	HeaderTimeout   *int64  `toml:"upstream_header_timeout_ms,omitempty" env:"UPSTREAM_HEADER_TIMEOUT_MS"`
	BodyDir         *string `toml:"body_dir,omitempty" env:"BODY_DIR"`
	MetricsEnabled  *bool   `toml:"metrics_enabled,omitempty" env:"METRICS_ENABLED"`
	Debug           *bool   `toml:"debug,omitempty" env:"DEBUG"`
}

type retrySettings struct {
	MaxAttempts       *int     `toml:"max_attempts,omitempty" env:"MAX_ATTEMPTS"`
	MaxElapsedMS      *int64   `toml:"max_elapsed_ms,omitempty" env:"MAX_ELAPSED_MS"`
	InitialBackoffMS  *int64   `toml:"initial_backoff_ms,omitempty" env:"INITIAL_BACKOFF_MS"`
	MaxBackoffMS      *int64   `toml:"max_backoff_ms,omitempty" env:"MAX_BACKOFF_MS"`
	BackoffJitter     *float64 `toml:"backoff_jitter,omitempty" env:"BACKOFF_JITTER"`
	RetryAfterCapMS   *int64   `toml:"retry_after_cap_ms,omitempty" env:"RETRY_AFTER_CAP_MS"`
	MaxDrainBytes     *int64   `toml:"max_response_drain_bytes,omitempty" env:"MAX_RESPONSE_DRAIN_BYTES"`
	Statuses          []int    `toml:"retry_statuses,omitempty" env:"RETRY_STATUSES"`
	Retry429Enabled   *bool    `toml:"retry_429_enabled,omitempty" env:"RETRY_429_ENABLED"`
	StreamBufferBytes *int     `toml:"stream_retry_buffer_bytes,omitempty" env:"STREAM_RETRY_BUFFER_BYTES"`
	AllowKeys         []string `toml:"allow_keys"`
}

type maskSettings struct {
	Enabled bool `toml:"enabled"`
	mask.Config
}

type unifiedConfig struct {
	Guard     guardSettings       `toml:"guard"`
	Retry     retrySettings       `toml:"retry"`
	Models    modelRules          `toml:"models"`
	LegacyACL map[string][]string `toml:"legacy_acl"`
	Mask      maskSettings        `toml:"mask"`
}

func loadConfig() (Config, error) {
	path := strings.TrimSpace(os.Getenv("CONFIG_FILE"))
	if path == "" {
		path = defaultConfigFile
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return loadLegacyConfig()
		} else if err != nil {
			return Config{}, fmt.Errorf("unable to inspect config.toml")
		}
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return Config{}, fmt.Errorf("invalid CONFIG_FILE path")
	}
	raw, err := readUnified(path)
	if err != nil {
		return Config{}, err
	}
	cfg, document, err := parseUnified(raw, filepath.Dir(path))
	if err != nil {
		return Config{}, err
	}
	if document.Mask.Enabled {
		cfg.Mask, err = mask.LoadWith(path, func(raw []byte) (mask.Config, error) {
			_, latest, err := parseUnified(raw, filepath.Dir(path))
			return latest.Mask.Config, err
		})
	}
	return cfg, err
}

func loadLegacyConfig() (Config, error) {
	acl, rules, retryKeys, err := loadACLConfig(strings.TrimSpace(os.Getenv("MODEL_ACL_FILE")))
	if err != nil {
		return Config{}, err
	}
	cfg, err := loadProxyConfig(configValues(os.Getenv))
	if err != nil {
		return Config{}, err
	}
	cfg.ModelACL, cfg.ModelRules, cfg.RetryKeys = acl, rules, retryKeys
	cfg.Mask, err = loadMaskConfig()
	return cfg, err
}

func readUnified(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("unable to read config.toml")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, fmt.Errorf("config.toml exceeds its size limit or cannot be read")
	}
	return raw, nil
}

func configMap(settings ...any) map[string]string {
	values := map[string]string{}
	for _, settings := range settings {
		v := reflect.ValueOf(settings)
		for i := 0; i < v.NumField(); i++ {
			name := v.Type().Field(i).Tag.Get("env")
			field := v.Field(i)
			if name == "" || field.IsNil() {
				continue
			}
			if field.Kind() == reflect.Slice {
				var items []string
				for j := 0; j < field.Len(); j++ {
					items = append(items, strconv.FormatInt(field.Index(j).Int(), 10))
				}
				values[name] = strings.Join(items, ",")
				continue
			}
			values[name] = fmt.Sprint(field.Elem().Interface())
		}
	}
	return values
}

func selectedKeys(keys []string, defined bool) (map[string]bool, error) {
	if !defined {
		return nil, nil
	}
	out := make(map[string]bool)
	for _, key := range keys {
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("invalid API key list in config.toml")
		}
		out[key] = true
	}
	return out, nil
}

func parseUnified(raw []byte, dir string) (Config, unifiedConfig, error) {
	var document unifiedConfig
	if len(raw) > 1<<20 {
		return Config{}, document, fmt.Errorf("config.toml exceeds its size limit")
	}
	metadata, err := toml.NewDecoder(bytes.NewReader(raw)).Decode(&document)
	if err != nil || len(metadata.Undecoded()) != 0 {
		return Config{}, document, fmt.Errorf("config.toml contains invalid TOML, types or unknown fields")
	}
	values := configMap(document.Guard, document.Retry)
	if metadata.IsDefined("retry", "retry_statuses") && len(document.Retry.Statuses) == 0 {
		return Config{}, document, fmt.Errorf("retry_statuses must not be empty")
	}
	cfg, err := loadProxyConfig(func(name string) string { return values[name] })
	if err != nil {
		return Config{}, document, err
	}
	if !filepath.IsAbs(cfg.BodyDir) {
		cfg.BodyDir = filepath.Join(dir, cfg.BodyDir)
	}
	if metadata.IsDefined("models") && metadata.IsDefined("legacy_acl") {
		return Config{}, document, fmt.Errorf("models and legacy_acl cannot be combined")
	}
	if metadata.IsDefined("models") {
		cfg.ModelRules = make(modelRules)
		for model, rule := range document.Models {
			if model == "" || model == "*" || strings.TrimSpace(model) != model || !metadata.IsDefined("models", model, "allow_keys") {
				return Config{}, document, fmt.Errorf("invalid model access rule in config.toml")
			}
			if _, err := selectedKeys(rule.AllowKeys, true); err != nil {
				return Config{}, document, err
			}
			cfg.ModelRules[model] = rule
		}
	}
	if metadata.IsDefined("legacy_acl") {
		cfg.ModelACL = make(modelACL)
		for key, models := range document.LegacyACL {
			if _, err := selectedKeys([]string{key}, true); err != nil {
				return Config{}, document, err
			}
			allowed := make(modelSet)
			for _, model := range models {
				if model == "" || strings.TrimSpace(model) != model {
					return Config{}, document, fmt.Errorf("invalid legacy model whitelist in config.toml")
				}
				allowed[model] = true
			}
			cfg.ModelACL[key] = allowed
		}
	}
	cfg.RetryKeys, err = selectedKeys(document.Retry.AllowKeys, metadata.IsDefined("retry", "allow_keys"))
	if err != nil {
		return Config{}, document, err
	}
	maskKeysDefined := metadata.IsDefined("mask", "allow_keys")
	if _, err := selectedKeys(document.Mask.AllowKeys, maskKeysDefined); err != nil {
		return Config{}, document, err
	}
	if maskKeysDefined && document.Mask.AllowKeys == nil {
		document.Mask.AllowKeys = []string{}
	}
	if document.Mask.Enabled && document.Mask.Seed == "" && document.Mask.MaskKeyEnv == "" {
		return Config{}, document, fmt.Errorf("mask.seed or mask.mask_key_env is required when masking is enabled")
	}
	return cfg, document, nil
}
