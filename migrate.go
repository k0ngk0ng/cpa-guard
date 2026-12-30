package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/k0ngk0ng/cpa-guard/internal/mask"
)

func valuePointer[T any](value T) *T { return &value }

func migratedConfig(cfg Config) unifiedConfig {
	document := unifiedConfig{
		Guard: guardSettings{
			Timezone:   valuePointer(cfg.Timezone.String()),
			ListenAddr: valuePointer(cfg.ListenAddr), UpstreamURL: valuePointer(cfg.Upstream.String()),
			MaxBodyBytes: valuePointer(cfg.MaxBodyBytes), MemoryBodyBytes: valuePointer(cfg.MemoryBodyBytes),
			MaxInflight: valuePointer(cfg.MaxInflight), ConnectTimeout: valuePointer(cfg.ConnectTimeout.Milliseconds()),
			HeaderTimeout: valuePointer(cfg.HeaderTimeout.Milliseconds()), BodyDir: valuePointer(cfg.BodyDir),
			MetricsEnabled: valuePointer(cfg.MetricsEnabled), Debug: valuePointer(cfg.Debug),
		},
		Retry: retrySettings{
			MaxAttempts: valuePointer(cfg.MaxAttempts), MaxElapsedMS: valuePointer(cfg.MaxElapsed.Milliseconds()),
			InitialBackoffMS: valuePointer(cfg.InitialBackoff.Milliseconds()), MaxBackoffMS: valuePointer(cfg.MaxBackoff.Milliseconds()),
			BackoffJitter: valuePointer(cfg.BackoffJitter), RetryAfterCapMS: valuePointer(cfg.RetryAfterCap.Milliseconds()),
			MaxDrainBytes: valuePointer(cfg.MaxResponseDrainBytes), Retry429Enabled: valuePointer(cfg.Retry429Enabled),
			StreamBufferBytes: valuePointer(cfg.StreamRetryBufferBytes),
		},
		Models: cfg.ModelRules,
	}
	for status := range cfg.RetryStatuses {
		document.Retry.Statuses = append(document.Retry.Statuses, status)
	}
	sort.Ints(document.Retry.Statuses)
	if cfg.RetryKeys == nil {
		document.Retry.AllowKeys = []string{"*"}
	} else {
		document.Retry.AllowKeys = []string{}
		for key := range cfg.RetryKeys {
			document.Retry.AllowKeys = append(document.Retry.AllowKeys, key)
		}
		sort.Strings(document.Retry.AllowKeys)
	}
	if cfg.ModelACL != nil {
		document.LegacyACL = make(map[string][]string)
		for key, models := range cfg.ModelACL {
			document.LegacyACL[key] = []string{}
			for model := range models {
				document.LegacyACL[key] = append(document.LegacyACL[key], model)
			}
			sort.Strings(document.LegacyACL[key])
		}
	}
	return document
}

func migrationMask() (mask.Config, bool, error) {
	var config mask.Config
	rawEnabled := strings.TrimSpace(os.Getenv("MASK_ENABLED"))
	enabled := false
	var err error
	if rawEnabled != "" {
		enabled, err = strconv.ParseBool(rawEnabled)
		if err != nil {
			return config, false, fmt.Errorf("invalid MASK_ENABLED")
		}
	}
	path := strings.TrimSpace(os.Getenv("MASK_CONFIG_FILE"))
	explicit := path != ""
	if !explicit {
		path = defaultMaskConfigFile
	}
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) && !explicit && !enabled {
			return config, false, nil
		}
		return config, false, fmt.Errorf("cannot read legacy mask configuration for migration")
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, (1<<20)+1))
	dec.DisallowUnknownFields()
	if dec.Decode(&config) != nil || dec.Decode(new(any)) != io.EOF {
		return config, false, fmt.Errorf("invalid legacy mask configuration for migration")
	}
	if config.Seed == "" {
		name := config.MaskKeyEnv
		if name == "" {
			name = "PAGOR_MASK_SEED"
		}
		config.Seed = os.Getenv(name)
	}
	config.MaskKeyEnv = ""
	if config.AdminKey == "" && config.AdminKeyEnv != "" {
		config.AdminKey = os.Getenv(config.AdminKeyEnv)
		if config.AdminKey == "" {
			return config, false, fmt.Errorf("missing administrator secret for migration")
		}
	}
	config.AdminKeyEnv = ""
	if config.AllowKeys == nil {
		config.AllowKeys = []string{"*"}
	}
	if model := config.LocalModel; model != nil {
		original, err := filepath.Abs(path)
		if err != nil {
			return config, false, fmt.Errorf("invalid legacy mask path")
		}
		if !filepath.IsAbs(model.Directory) {
			model.Directory = filepath.Join(filepath.Dir(original), model.Directory)
		}
		if model.CacheDirectory == "" {
			model.CacheDirectory = filepath.Join(model.Directory, "cache")
		} else if !filepath.IsAbs(model.CacheDirectory) {
			model.CacheDirectory = filepath.Join(filepath.Dir(original), model.CacheDirectory)
		}
	}
	return config, enabled, nil
}

func migrateConfig(path string) error {
	if _, err := os.Lstat(path); err == nil || !os.IsNotExist(err) {
		return fmt.Errorf("migration destination already exists or cannot be inspected")
	}
	cfg, err := loadLegacyConfig()
	if err != nil {
		return err
	}
	cfg.BodyDir, err = filepath.Abs(cfg.BodyDir)
	if err != nil {
		return fmt.Errorf("cannot resolve body directory")
	}
	document := migratedConfig(cfg)
	document.Mask.Config, document.Mask.Enabled, err = migrationMask()
	if err != nil {
		return err
	}
	var data bytes.Buffer
	if err := toml.NewEncoder(&data).Encode(document); err != nil {
		return fmt.Errorf("cannot encode migrated configuration")
	}
	_, decoded, err := parseUnified(data.Bytes(), filepath.Dir(path))
	if err != nil {
		return err
	}
	if document.Mask.Enabled && len(decoded.Mask.Seed) < 32 {
		return fmt.Errorf("mask key must contain at least 32 bytes")
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".config-*.toml")
	if err != nil {
		return fmt.Errorf("cannot create migration destination")
	}
	defer os.Remove(file.Name())
	if _, err = file.Write(data.Bytes()); err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("cannot write migrated configuration")
	}
	if err := os.Link(file.Name(), path); err != nil {
		return fmt.Errorf("cannot install migrated configuration without overwriting a file")
	}
	return nil
}
