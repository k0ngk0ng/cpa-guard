package e2e

import (
	"bytes"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSessionKeyConfig(t *testing.T) {
	for _, tc := range []struct {
		name, config string
		valid        bool
	}{
		{"automatic", autoSessions, true},
		{"inline", autoSessions + `encryption_key="a-private-config-value-with-32-bytes"`, true},
		{"inline overrides legacy", sessionConfig + `encryption_key="a-private-config-value-with-32-bytes"`, true},
		{"short", autoSessions + `encryption_key="private-config-value"`, false},
		{"legacy", sessionConfig, false},
		{"disabled", strings.Replace(autoSessions, "enabled = true", "enabled = false", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			if err := os.WriteFile(path, []byte(tc.config), 0600); err != nil {
				t.Fatal(err)
			}
			for _, arg := range []string{"-check-config", "-health-url"} {
				cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), arg)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "CONFIG_FILE="+path, "GUARD_SESSION_KEY=", "GUARD_E2E_ARCHIVE=")
				out, err := cmd.CombinedOutput()
				if (err == nil) != tc.valid || strings.Contains(string(out), "private-config-value") {
					t.Fatal(arg, "unexpected validation result", err)
				}
				if _, err := os.Stat(filepath.Join(dir, "state")); !os.IsNotExist(err) {
					t.Fatal("configuration check wrote state")
				}
			}
		})
	}
}

func TestSessionAutomaticKeyLifecycle(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state", "sessions.key")
	var saved []byte
	t.Run("new", func(t *testing.T) {
		f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		codexPost(t, f, recordingKey, "persistent", `{"input":"sensitive-first-message"}`)
		c := adminCookie(t, f)
		list := sessionIndex(t, f, c, 1)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatal("unprotected or missing session key", err)
		}
		saved, err = os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		secret, err := hex.DecodeString(strings.TrimSpace(string(saved)))
		if err != nil || len(secret) != 32 {
			t.Fatal("key is not 32 random bytes")
		}
		for _, file := range []string{f.configPath, f.logPath, filepath.Join(dir, "state", "sessions", "archives", list.Items[0].ID, "rollout.jsonl")} {
			b, err := os.ReadFile(file)
			if err != nil || bytes.Contains(b, bytes.TrimSpace(saved)) || bytes.Contains(b, []byte("sensitive-first-message")) {
				t.Fatal("key or message leaked", file)
			}
		}
	})
	if t.Failed() {
		return
	}
	verify := func(t *testing.T) {
		f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		c := adminCookie(t, f)
		list := sessionIndex(t, f, c, 1)
		out := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
		key, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(key, saved) || !strings.Contains(out, "sensitive-first-message") {
			t.Fatal("could not restore original session after restart")
		}
	}
	t.Run("restart", verify)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "state", "sessions", "index.sqlite")); err != nil {
		t.Fatal(err)
	}
	t.Run("missing", func(t *testing.T) {
		f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		_, out := codexPost(t, f, recordingKey, "unrecorded", `{"input":"new request"}`)
		if !strings.Contains(out, "call-1") || guardRequest(t, f, "GET", "sessions", "", adminCookie(t, f), nil).StatusCode != 404 {
			t.Fatal("unexpected recording or forwarding behavior with missing key")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("silently replaced missing key")
		}
	})
	if err := os.WriteFile(path, saved, 0600); err != nil {
		t.Fatal(err)
	}
	t.Run("recovered", verify)
}

func TestSessionInlineKeyReadsLegacyArchive(t *testing.T) {
	dir := t.TempDir()
	t.Run("legacy", func(t *testing.T) {
		f := startUnifiedIn(t, dir, sessionConfig, sessionUpstream, archiveEnv)
		codexPost(t, f, recordingKey, "old", `{"input":"before migration"}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
	})
	secret := strings.TrimPrefix(archiveEnv, "GUARD_E2E_ARCHIVE=")
	t.Run("implicit legacy", func(t *testing.T) {
		f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY="+secret)
		c := adminCookie(t, f)
		list := sessionIndex(t, f, c, 1)
		check(t, sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200), "before migration")
	})
	cfg := autoSessions + "encryption_key = \"" + secret + "\"\n"
	f := startUnifiedIn(t, dir, cfg, sessionUpstream, "GUARD_SESSION_KEY=", "GUARD_E2E_ARCHIVE=")
	codexPost(t, f, recordingKey, "old", `{"input":"after migration"}`)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 2)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, "before migration", "after migration")
	logs, err := os.ReadFile(f.logPath)
	if err != nil || strings.Contains(raw, secret) || bytes.Contains(logs, []byte(secret)) {
		t.Fatal("encryption key disclosed")
	}
	if _, err := os.Lstat(filepath.Join(dir, "state", "sessions.key")); !os.IsNotExist(err) {
		t.Fatal("copied the configured secret to disk")
	}
}

func TestSessionRejectsInvalidLocalKeys(t *testing.T) {
	for _, kind := range []string{"truncated", "public", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			state := filepath.Join(dir, "state")
			if err := os.Mkdir(state, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(state, "sessions.key")
			dest := path
			raw := strings.Repeat("a", 64)
			if kind == "truncated" {
				raw = "broken"
			}
			if kind == "symlink" {
				dest = filepath.Join(dir, "target")
				if err := os.Symlink(dest, path); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(dest, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if kind == "public" {
				if err := os.Chmod(dest, 0644); err != nil {
					t.Fatal(err)
				}
			}
			f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
			if guardRequest(t, f, "GET", "sessions", "", adminCookie(t, f), nil).StatusCode != 404 {
				t.Fatal("unsafe key accepted")
			}
			after, err := os.ReadFile(path)
			if err != nil || string(after) != raw {
				t.Fatal("invalid key overwritten")
			}
		})
	}
}
