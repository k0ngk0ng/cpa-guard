package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
)

type modelRule struct {
	AllowKeys []string `toml:"allow_keys"`
}

type modelRules map[string]modelRule

const defaultModelACLFile = "model-acl.toml"

type modelPolicy struct {
	allow modelSet
	deny  modelSet
}

func (p *modelPolicy) unrestricted() bool {
	if p.allow != nil {
		return p.allow["*"]
	}
	return len(p.deny) == 0
}

func (p *modelPolicy) permits(model string) bool {
	if p.allow != nil {
		return p.allow["*"] || p.allow[model]
	}
	return !p.deny[model]
}

func loadACLConfig(path string) (modelACL, modelRules, map[string]bool, error) {
	if path == "" {
		path = defaultModelACLFile

		if _, err := os.Lstat(path); os.IsNotExist(err) {
			return nil, nil, nil, nil
		} else if err != nil {
			return nil, nil, nil, fmt.Errorf("unable to inspect default model-acl.toml")
		}
	}

	if !strings.EqualFold(filepath.Ext(path), ".toml") {
		acl, err := loadModelACL(path)
		return acl, nil, nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("unable to open MODEL_ACL_FILE")
	}
	defer file.Close()
	var config struct {
		Models modelRules `toml:"models"`
		Retry  *modelRule `toml:"retry"`
	}
	metadata, err := toml.NewDecoder(file).Decode(&config)

	if err != nil || len(metadata.Undecoded()) != 0 {
		return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE must be valid TOML with only models/retry tables and allow_keys arrays")
	}

	if config.Models == nil && config.Retry == nil {
		config.Models = make(modelRules)
	}
	for model, rule := range config.Models {
		if model == "" || model == "*" || strings.TrimSpace(model) != model {
			return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE contains an invalid model name")
		}
		if !metadata.IsDefined("models", model, "allow_keys") {
			return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE model rules require allow_keys")
		}
		for _, key := range rule.AllowKeys {
			if key == "" || strings.ContainsAny(key, " \t\r\n") {
				return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE contains an invalid API key")
			}
		}
	}
	var retryKeys map[string]bool
	if config.Retry != nil {
		if !metadata.IsDefined("retry", "allow_keys") {
			return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE retry rules require allow_keys")
		}
		retryKeys = make(map[string]bool)
		for _, key := range config.Retry.AllowKeys {
			if key == "" || strings.ContainsAny(key, " \t\r\n") {
				return nil, nil, nil, fmt.Errorf("MODEL_ACL_FILE contains an invalid retry API key")
			}
			retryKeys[key] = true
		}
	}
	return nil, config.Models, retryKeys, nil
}

func (cfg Config) authenticateACL(r *http.Request) (*modelPolicy, *httpError) {
	if cfg.ModelRules == nil {
		allowed, err := cfg.ModelACL.authenticate(r)
		if err != nil || allowed == nil {
			return nil, err
		}
		return &modelPolicy{allow: allowed}, nil
	}
	key, err := requestAPIKey(r)
	if err != nil {
		return nil, err
	}
	denied := make(modelSet)
	for model, rule := range cfg.ModelRules {
		permitted := false
		for _, allowedKey := range rule.AllowKeys {
			if allowedKey == "*" || allowedKey == key {
				permitted = true
				break
			}
		}
		if !permitted {
			denied[model] = true
		}
	}
	return &modelPolicy{deny: denied}, nil
}

func filterModelList(response *http.Response, policy *modelPolicy, limit int64) error {
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("expected complete model list")
	}
	if response.Header.Get("Content-Encoding") != "" && response.Header.Get("Content-Encoding") != "identity" {
		return fmt.Errorf("encoded model list")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return fmt.Errorf("unable to read model list")
	}
	envelope, err := uniqueObject(bytes.NewReader(data))
	if err != nil {
		return err
	}
	found := false
	for _, name := range []string{"data", "models"} {
		if raw, exists := envelope[name]; exists {
			found = true
			filtered, err := filterCatalogEntries(raw, policy)
			if err != nil {
				return err
			}
			envelope[name] = filtered
		}
	}
	if !found {
		return fmt.Errorf("invalid model list")
	}
	output, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	response.Body = io.NopCloser(bytes.NewReader(output))
	response.ContentLength = int64(len(output))
	for _, name := range []string{"Content-Length", "ETag", "Last-Modified", "Content-Encoding", "Content-MD5", "Digest"} {
		response.Header.Del(name)
	}
	response.Header.Set("Content-Type", "application/json")
	response.Header.Set("Cache-Control", "private, no-store")
	return nil
}

func modelListQueryAllowed(r *http.Request) bool {
	if r.URL.RawQuery == "" {
		return true
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	values := query["client_version"]
	if err != nil || len(query) != 1 || len(values) != 1 || len(values[0]) > 128 {
		return false
	}
	for _, c := range values[0] {
		if c < 32 || c > 126 {
			return false
		}
	}
	return true
}

func filterCatalogEntries(raw json.RawMessage, policy *modelPolicy) (json.RawMessage, error) {
	var models []json.RawMessage
	if err := json.Unmarshal(raw, &models); err != nil || models == nil {
		return nil, fmt.Errorf("invalid model list")
	}
	filtered := make([]json.RawMessage, 0, len(models))
	for _, entry := range models {
		fields, err := uniqueObject(bytes.NewReader(entry))
		if err != nil {
			return nil, err
		}
		identified, allowed := false, true
		for _, field := range []string{"id", "slug"} {
			if value, exists := fields[field]; exists {
				var id string
				if json.Unmarshal(value, &id) != nil || id == "" {
					return nil, fmt.Errorf("invalid model id")
				}
				identified = true
				allowed = allowed && policy.permits(id)
			}
		}
		if !identified {
			return nil, fmt.Errorf("invalid model id")
		}
		if allowed {
			filtered = append(filtered, entry)
		}
	}
	return json.Marshal(filtered)
}
