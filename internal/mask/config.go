package mask

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Seed        string       `json:"seed,omitempty" toml:"seed"`
	AdminKey    string       `json:"admin_key,omitempty" toml:"admin_key"`
	AllowKeys   []string     `json:"allow_keys,omitempty" toml:"allow_keys"`
	AdminKeyEnv string       `json:"admin_key_env,omitempty" toml:"admin_key_env"`
	MaskKeyEnv  string       `json:"mask_key_env,omitempty" toml:"mask_key_env"`
	LocalModel  *ModelConfig `json:"local_model,omitempty" toml:"local_model"`
	Policy      Policy       `json:"policy" toml:"policy"`
}

type processor struct {
	allowKeys      map[string]bool
	audit          *auditTrail
	maskingEnabled bool
	adminEnabled   bool
	adminHash      [32]byte
	sessions       *dashboardSessions
	clients        *vaultRegistry
	policy         *policy
}

func buildConfig(raw []byte, dir string, previous *processor) (*processor, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid mask configuration JSON or unknown field")
	}
	return buildSettings(c, dir, previous)
}

func buildSettings(c Config, dir string, previous *processor) (*processor, error) {
	if c.MaskKeyEnv == "" {
		c.MaskKeyEnv = "PAGOR_MASK_SEED"
	}
	seed := c.Seed
	if seed == "" {
		seed = os.Getenv(c.MaskKeyEnv)
	}
	if len(seed) < 32 {
		return nil, errors.New("mask key must contain at least 32 bytes")
	}
	p, e := compilePolicy(c.Policy)
	if e != nil {
		return nil, e
	}
	g := &processor{maskingEnabled: true, clients: newVaultRegistry([]byte(seed)), policy: p}
	if c.AllowKeys != nil {
		g.allowKeys = make(map[string]bool)
		for _, key := range c.AllowKeys {
			if key == "" || strings.ContainsAny(key, " \t\r\n") {
				return nil, errors.New("invalid mask API key selection")
			}
			g.allowKeys[key] = true
		}
	}
	if previous != nil && bytes.Equal(previous.clients.seed, []byte(seed)) {
		g.clients = previous.clients
	}
	admin, err := buildDashboard(c, previous)
	if err != nil {
		return nil, err
	}
	g.adminEnabled, g.adminHash, g.audit, g.sessions = admin.adminEnabled, admin.adminHash, admin.audit, admin.sessions

	if mc := c.LocalModel; mc != nil {
		if mc.Directory == "" {
			return nil, errors.New("local_model.directory is required")
		}
		if !filepath.IsAbs(mc.Directory) {
			mc.Directory = filepath.Join(dir, mc.Directory)
		}
		p.threshold = 0.8
		if mc.MinScore != nil {
			p.threshold = *mc.MinScore
		}
		if math.IsNaN(p.threshold) || math.IsInf(p.threshold, 0) || p.threshold < 0.5 || p.threshold > 1 {
			return nil, errors.New("local_model.min_score must be between 0.5 and 1")
		}
		p.mode = mc.Mode
		if p.mode == "" {
			p.mode = "strict"
		}
		if p.mode != "strict" && p.mode != "auto" {
			return nil, errors.New("local_model.mode must be auto or strict")
		}
		p.wait = 15 * time.Second
		if p.mode == "auto" {
			p.wait = 2 * time.Second
		}
		if mc.WaitMS != nil {
			if *mc.WaitMS < 1 || *mc.WaitMS > 30000 {
				return nil, errors.New("local_model.wait_ms must be between 1 and 30000")
			}
			p.wait = time.Duration(*mc.WaitMS) * time.Millisecond
		}
		cacheDir := modelCacheDirectory(dir, mc.Directory, mc.CacheDirectory)
		if previous != nil && previous.policy.model != nil && previous.policy.model.dir == mc.Directory && previous.policy.model.cacheDir == cacheDir {
			p.model = previous.policy.model
		} else {
			p.model = newLocalModel(mc.Directory, cacheDir)
		}
	}
	return g, nil
}

func buildDashboard(c Config, previous *processor) (*processor, error) {
	g := &processor{}
	if c.AdminKey != "" || c.AdminKeyEnv != "" {
		k := c.AdminKey
		if k == "" {
			k = os.Getenv(c.AdminKeyEnv)
		}
		if k == "" {
			return nil, errors.New("missing dashboard credential")
		}
		g.adminEnabled = true
		g.adminHash = sha256.Sum256([]byte(k))
		if previous != nil && previous.adminEnabled && previous.adminHash == g.adminHash {
			g.sessions = previous.sessions
		} else {
			g.sessions = &dashboardSessions{expires: make(map[[32]byte]time.Time)}
		}
	}
	if previous == nil {
		g.audit = newAuditTrail()
	} else {
		g.audit = previous.audit
	}
	return g, nil
}
