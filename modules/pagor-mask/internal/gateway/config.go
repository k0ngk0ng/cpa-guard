package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

type Upstream struct {
	BaseURL    string            `json:"base_url"`
	KeyEnv     string            `json:"key_env"`
	Models     map[string]string `json:"models"`
	AuthHeader string            `json:"auth_header"`
}

type Config struct {
	AdminKeyEnv string              `json:"admin_key_env,omitempty"`
	Listen      string              `json:"listen"`
	MaskKeyEnv  string              `json:"mask_key_env"`
	Clients     map[string]string   `json:"clients"`
	Upstreams   map[string]Upstream `json:"upstreams"`
	LocalModel  *ModelConfig        `json:"local_model,omitempty"`
	Policy      Policy              `json:"policy"`
}

type target struct {
	base           url.URL
	secret, header string
	models         map[string]string
}

type Gateway struct {
	audit        *auditTrail
	adminEnabled bool
	adminHash    [32]byte
	clients      map[[32]byte]*vault
	identities   map[string]*vault
	upstreams    map[string]target
	policy       *policy
	http         *http.Client
}

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,191}$`)

func buildConfig(raw []byte, dir string, previous *Gateway) (*Gateway, string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, "", errors.New("invalid configuration JSON or unknown field")
	}
	if c.Listen == "" {
		c.Listen = "127.0.0.1:8318"
	}
	seed := os.Getenv(c.MaskKeyEnv)
	if len(seed) < 32 {
		return nil, "", errors.New("mask key must contain at least 32 bytes")
	}
	p, e := compilePolicy(c.Policy)
	if e != nil {
		return nil, "", e
	}
	g := &Gateway{clients: map[[32]byte]*vault{}, identities: map[string]*vault{}, upstreams: map[string]target{}, policy: p}
	if c.AdminKeyEnv != "" {
		k := os.Getenv(c.AdminKeyEnv)
		if k == "" {
			return nil, "", errors.New("missing dashboard credential")
		}
		g.adminEnabled = true
		g.adminHash = sha256.Sum256([]byte(k))
	}
	if previous == nil {
		g.audit = newAuditTrail()
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		transport.DisableCompression = true
		transport.ResponseHeaderTimeout = 2 * time.Minute
		g.http = &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	} else {
		g.http = previous.http
		g.audit = previous.audit
	}
	if mc := c.LocalModel; mc != nil {
		if mc.Directory == "" {
			return nil, "", errors.New("local_model.directory is required")
		}
		if !filepath.IsAbs(mc.Directory) {
			mc.Directory = filepath.Join(dir, mc.Directory)
		}
		p.threshold = 0.8
		if mc.MinScore != nil {
			p.threshold = *mc.MinScore
		}
		if p.threshold < 0.5 || p.threshold > 1 {
			return nil, "", errors.New("local_model.min_score must be between 0.5 and 1")
		}
		if previous != nil && previous.policy.model != nil && previous.policy.model.dir == mc.Directory {
			p.model = previous.policy.model
		} else {
			p.model = newLocalModel(mc.Directory)
		}
	}
	if len(c.Clients) == 0 || len(c.Upstreams) == 0 {
		return nil, "", errors.New("at least one client and upstream required")
	}
	for id, env := range c.Clients {
		k := os.Getenv(env)
		sum := sha256.Sum256([]byte(k))
		if id == "" || k == "" || g.clients[sum] != nil || g.adminEnabled && sum == g.adminHash {
			return nil, "", errors.New("missing or duplicate client credential")
		}
		v := newVault([]byte(seed), id)
		if previous != nil {
			if old := previous.identities[id]; old != nil && bytes.Equal(v.key, old.key) {
				v = old
			}
		}
		g.identities[id] = v
		g.clients[sum] = v
	}
	for proto, u := range c.Upstreams {
		hdr := map[string]string{"openai": "Authorization", "anthropic": "X-Api-Key", "gemini": "X-Goog-Api-Key"}[proto]
		if hdr == "" {
			return nil, "", errors.New("unknown upstream protocol")
		}
		if u.AuthHeader != "" {
			hdr = http.CanonicalHeaderKey(u.AuthHeader)
			if !in(hdr, "Authorization", "X-Api-Key", "X-Goog-Api-Key") {
				return nil, "", errors.New("invalid upstream authentication header")
			}
		}
		base, e := url.Parse(u.BaseURL)
		if e != nil || base.Hostname() == "" || base.User != nil || base.Fragment != "" || base.RawQuery != "" || !in(base.Scheme, "https", "http") {
			return nil, "", fmt.Errorf("invalid %s base URL", proto)
		}
		key := os.Getenv(u.KeyEnv)
		if key == "" {
			return nil, "", fmt.Errorf("missing %s upstream key", proto)
		}
		for a, m := range u.Models {
			if strings.TrimSpace(a) == "" || strings.TrimSpace(m) == "" || proto == "gemini" && (!modelName.MatchString(a) || !modelName.MatchString(m)) {
				return nil, "", errors.New("invalid model mapping")
			}
		}
		g.upstreams[proto] = target{*base, key, hdr, u.Models}
	}
	return g, c.Listen, nil
}
