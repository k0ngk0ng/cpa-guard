package mask

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type Config struct {
	AdminKeyEnv string            `json:"admin_key_env,omitempty"`
	MaskKeyEnv  string            `json:"mask_key_env"`
	Clients     map[string]string `json:"clients"`
	LocalModel  *ModelConfig      `json:"local_model,omitempty"`
	Policy      Policy            `json:"policy"`
}

type processor struct {
	audit        *auditTrail
	adminEnabled bool
	adminHash    [32]byte
	clients      map[[32]byte]*vault
	identities   map[string]*vault
	policy       *policy
}

func buildConfig(raw []byte, dir string, previous *processor) (*processor, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid mask configuration JSON or unknown field")
	}
	seed := os.Getenv(c.MaskKeyEnv)
	if len(seed) < 32 {
		return nil, errors.New("mask key must contain at least 32 bytes")
	}
	p, e := compilePolicy(c.Policy)
	if e != nil {
		return nil, e
	}
	g := &processor{clients: map[[32]byte]*vault{}, identities: map[string]*vault{}, policy: p}
	if c.AdminKeyEnv != "" {
		k := os.Getenv(c.AdminKeyEnv)
		if k == "" {
			return nil, errors.New("missing dashboard credential")
		}
		g.adminEnabled = true
		g.adminHash = sha256.Sum256([]byte(k))
	}
	if previous == nil {
		g.audit = newAuditTrail()
	} else {
		g.audit = previous.audit
	}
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
		if p.threshold < 0.5 || p.threshold > 1 {
			return nil, errors.New("local_model.min_score must be between 0.5 and 1")
		}
		if previous != nil && previous.policy.model != nil && previous.policy.model.dir == mc.Directory {
			p.model = previous.policy.model
		} else {
			p.model = newLocalModel(mc.Directory)
		}
	}
	if len(c.Clients) == 0 {
		return nil, errors.New("at least one mask client required")
	}
	for id, env := range c.Clients {
		k := os.Getenv(env)
		sum := sha256.Sum256([]byte(k))
		if id == "" || k == "" || g.clients[sum] != nil || g.adminEnabled && sum == g.adminHash {
			return nil, errors.New("missing or duplicate client credential")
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
	return g, nil
}
