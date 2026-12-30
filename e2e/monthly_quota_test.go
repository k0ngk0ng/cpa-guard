package e2e

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestTokenQuotaMonthlySettings(t *testing.T) {
	dir := t.TempDir()
	serve := func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"usage":{"total_tokens":8}}`)
	}
	cfg := "[guard]\ntimezone='Asia/Kathmandu'\n" + quotaAdmin
	t.Run("configure", func(t *testing.T) {
		f := startUnifiedIn(t, dir, cfg, serve)
		_, csrf := listedKeys(t, f)
		for _, day := range []any{-1, 0, 32, 1.5, "15"} {
			if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": 8, "tokenResetDay": day}, csrf); n != 400 {
				t.Fatal("invalid reset day", day, n)
			}
		}
		if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": 8, "tokenResetDay": 31}, csrf); n != 200 {
			t.Fatal("cannot create monthly allowance", n)
		}
		item := checkQuota(t, f, 8, 0)
		if item.TokenResetDay != 31 || item.NextResetAt.IsZero() {
			t.Fatal(item)
		}
		if n, _ := ask(t, f, "charge", quotaKey); n != 200 {
			t.Fatal(n)
		}
		expectQuotaRejection(t, f)
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 1, "tokenResetDay": 4}, csrf); n != 400 {
			t.Fatal("combined schedule and top-up accepted", n)
		}
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 4}, csrf); n != 200 {
			t.Fatal(n)
		}
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "enabled": true, "rpm": 0, "concurrency": 0, "tokenResetDay": 15}, csrf); n != 200 {
			t.Fatal(n)
		}
		if n := saveKey(t, f, item, csrf); n != 200 {
			t.Fatal(n)
		}
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "enabled": true, "rpm": 0, "concurrency": 0, "tokenQuota": int64(1<<53 - 1)}, csrf); n != 400 {
			t.Fatal("monthly allowance plus top-up exceeds safe range", n)
		}
	})
	f := startUnifiedIn(t, dir, cfg, serve)
	item := checkQuota(t, f, 12, 8)
	_, offset := item.NextResetAt.Zone()
	if item.TokenQuota != 8 || item.TokenTopUp != 4 || item.TokenResetDay != 15 || offset != 20700 || item.NextResetAt.Day() != 15 || item.NextResetAt.Hour() != 0 || !item.NextResetAt.After(time.Now()) {
		t.Fatal(item)
	}
	if n, _ := ask(t, f, "after restart", quotaKey); n != 200 {
		t.Fatal(n)
	}
	checkQuota(t, f, 12, 16)
	expectQuotaRejection(t, f)
	path := filepath.Join(dir, "state", "keys.toml.usage.sqlite")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("permissions", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !bytes.HasPrefix(raw, []byte("SQLite format 3")) || bytes.Contains(raw, []byte(quotaKey)) {
		t.Fatal("expected SQLite without raw key", err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var used, extra int64
	if err := db.QueryRow("SELECT used, top_up FROM token_usage WHERE key_id=?", item.ID).Scan(&used, &extra); err != nil || used != 16 || extra != 4 {
		t.Fatal("incorrect persisted balance", used, extra, err)
	}
}

func TestTokenQuotaMigrateUsage(t *testing.T) {
	dir := t.TempDir()
	state := filepath.Join(dir, "state", "keys.toml")
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(quotaKey)))
	legacy := filepath.Join(state+".usage", id)
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(state, fmt.Sprintf("[keys.%s]\nenabled=true\nmasked_key='sk-f****9381'\ntoken_quota=10\n", id))
	write(filepath.Join(dir, "config.toml"), quotaAdmin)
	validate := func(want bool) {
		t.Helper()
		cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-check-config")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CONFIG_FILE=")
		if out, err := cmd.CombinedOutput(); (err == nil) != want {
			t.Fatal("config validation", want, err, string(out))
		}
	}
	validate(false)
	write(legacy, "broken")
	validate(false)
	write(legacy, "6\n")
	validate(true)
	if _, err := os.Stat(state + ".usage.sqlite"); !os.IsNotExist(err) {
		t.Fatal("config validation modified storage", err)
	}
	t.Run("import", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"usage":{"total_tokens":4}}`)
		})
		item := checkQuota(t, f, 10, 6)
		if item.TokenResetDay != 1 || item.NextResetAt.Day() != 1 {
			t.Fatal("wrong default cycle", item)
		}
		if n, _ := ask(t, f, "first", quotaKey); n != 200 {
			t.Fatal(n)
		}
		checkQuota(t, f, 10, 10)
	})
	if data, err := os.ReadFile(legacy); err != nil || string(data) != "6\n" {
		t.Fatal("changed migration source", err)
	}
	t.Run("restart", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, func(w http.ResponseWriter, r *http.Request) { t.Error("quota was reimported") })
		expectQuotaRejection(t, f)
		checkQuota(t, f, 10, 10)
	})
	if err := os.Rename(state+".usage.sqlite", state+".saved"); err != nil {
		t.Fatal(err)
	}
	validate(false)
	write(state+".usage.sqlite", "broken")
	validate(false)
}
