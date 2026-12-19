package session

import (
	"crypto/cipher"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Config struct {
	Enabled            bool     `toml:"enabled"`
	Directory          string   `toml:"directory"`
	AllowKeys          []string `toml:"allow_keys"`
	SyncToken          string   `toml:"sync_token,omitempty"`
	EncryptionKey      string   `toml:"encryption_key,omitempty"`
	EncryptionKeyEnv   string   `toml:"encryption_key_env,omitempty"`
	RetentionDays      int      `toml:"retention_days"`
	MaxStorageGB       int      `toml:"max_storage_gb"`
	CaptureAttachments bool     `toml:"capture_attachments"`
	CaptureRawSSE      bool     `toml:"capture_raw_sse"`
}

type Settings struct {
	directory, keyFile  string
	retention           time.Duration
	limit               int64
	keys                map[string]bool
	attachments, rawSSE bool
	cipher              cipher.AEAD
	syncKey             *[32]byte
}

func digest(data string) string {
	h := sha256.Sum256([]byte(data))
	return hex.EncodeToString(h[:])
}

func (c Config) Settings(base string) (*Settings, error) {
	if !c.Enabled {
		return nil, nil
	}
	if c.Directory == "" {
		c.Directory = "state/sessions"
	}
	if !filepath.IsAbs(c.Directory) {
		c.Directory = filepath.Join(base, c.Directory)
	}
	if c.RetentionDays == 0 {
		c.RetentionDays = 30
	}
	if c.MaxStorageGB == 0 {
		c.MaxStorageGB = 50
	}
	if c.RetentionDays < 1 || c.RetentionDays > 36500 || c.MaxStorageGB < 1 || c.MaxStorageGB > 1<<20 || len(c.AllowKeys) == 0 {
		return nil, errors.New("sessions requires allow_keys, retention_days in 1..36500 and max_storage_gb in 1..1048576")
	}
	var syncKey *[32]byte
	if c.SyncToken != "" {
		if len(c.SyncToken) < 32 || len(c.SyncToken) > 1024 || strings.IndexFunc(c.SyncToken, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
			return nil, errors.New("sessions.sync_token must contain 32 to 1024 visible ASCII characters")
		}
		hash := sha256.Sum256([]byte(c.SyncToken))
		syncKey = &hash
	}
	var aead cipher.AEAD
	if c.EncryptionKey != "" || c.EncryptionKeyEnv != "" {
		secret := c.EncryptionKey
		if secret == "" {
			secret = os.Getenv(c.EncryptionKeyEnv)
		}
		var err error
		aead, err = archiveCipher(secret)
		if err != nil {
			return nil, err
		}
	}
	keys := map[string]bool{}
	for _, key := range c.AllowKeys {
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, errors.New("invalid sessions.allow_keys")
		}
		if key == "*" {
			keys["*"] = true
		} else {
			keys[digest(key)] = true
		}
	}
	return &Settings{
		directory: c.Directory, keyFile: filepath.Join(base, "state", "sessions.key"),
		retention: time.Duration(c.RetentionDays) * 24 * time.Hour,
		limit:     int64(c.MaxStorageGB) << 30, keys: keys,
		attachments: c.CaptureAttachments, rawSSE: c.CaptureRawSSE, cipher: aead, syncKey: syncKey,
	}, nil
}
