package mask

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"
)

type Config struct {
	AdminKeyEnv string       `json:"admin_key_env,omitempty"`
	MaskKeyEnv  string       `json:"mask_key_env,omitempty"`
	LocalModel  *ModelConfig `json:"local_model,omitempty"`
	Policy      Policy       `json:"policy"`
}

type processor struct {
	audit        *auditTrail
	adminEnabled bool
	adminHash    [32]byte
	clients      *vaultRegistry
	policy       *policy
}

func buildConfig(raw []byte, dir string, previous *processor) (*processor, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if dec.Decode(&c) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid mask configuration JSON or unknown field")
	}
	if c.MaskKeyEnv == "" {
		c.MaskKeyEnv = "PAGOR_MASK_SEED"
	}
	seed := os.Getenv(c.MaskKeyEnv)
	if len(seed) < 32 {
		return nil, errors.New("mask key must contain at least 32 bytes")
	}
	p, e := compilePolicy(c.Policy)
	if e != nil {
		return nil, e
	}
	g := &processor{clients: newVaultRegistry([]byte(seed)), policy: p}
	if previous != nil && bytes.Equal(previous.clients.seed, []byte(seed)) {
		g.clients = previous.clients
	}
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
