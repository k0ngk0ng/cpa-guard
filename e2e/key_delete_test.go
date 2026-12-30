package e2e

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuardKeyDeleteWhileRequestIsActive(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		select {
		case <-release:
			fmt.Fprint(w, `{"usage":{"total_tokens":8}}`)
		case <-r.Context().Done():
		}
	})
	item, csrf := allocateQuota(t, f, 8)
	complete := make(chan int, 1)
	go func() {
		n, _ := ask(t, f, "pending", quotaKey)
		complete <- n
	}()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("upstream did not receive request")
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "delete": true}, csrf); n != 200 {
		t.Fatal("delete failed", n)
	}
	allocateQuota(t, f, 15)
	close(release)
	select {
	case n := <-complete:
		if n != 200 {
			t.Fatal("active request interrupted", n)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("active request did not finish")
	}
	checkQuota(t, f, 15, 0)
}

func TestGuardKeyDelete(t *testing.T) {
	dir := t.TempDir()
	serve := func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"usage":{"total_tokens":6}}`) }
	t.Run("configured", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, serve)
		item, csrf := allocateQuota(t, f, 6)
		if n, _ := ask(t, f, "charge", quotaKey); n != 200 {
			t.Fatal(n)
		}
		expectQuotaRejection(t, f)
		remove := map[string]any{"id": item.ID, "delete": true}
		if n := postKeySettings(t, f, remove, ""); n != 403 {
			t.Fatal("delete without CSRF", n)
		}
		for _, bad := range []map[string]any{
			{"delete": true}, {"id": item.ID, "delete": true, "key": quotaKey}, {"id": item.ID, "delete": true, "label": "other"}, {"id": item.ID, "delete": true, "addTokens": 12},
		} {
			if n := postKeySettings(t, f, bad, csrf); n != 400 {
				t.Fatal("ambiguous delete", n)
			}
		}
		checkQuota(t, f, 6, 6)
		db, err := sql.Open("sqlite3", filepath.Join(dir, "state", "keys.toml.usage.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec("CREATE TRIGGER deny_delete BEFORE DELETE ON token_usage BEGIN SELECT RAISE(ABORT, 'delete failed'); END"); err != nil {
			t.Fatal(err)
		}
		if n := postKeySettings(t, f, remove, csrf); n != 500 {
			t.Fatal("delete should have failed", n)
		}
		expectQuotaRejection(t, f)
		if _, err := db.Exec("DROP TRIGGER deny_delete"); err != nil {
			t.Fatal(err)
		}
		if n := postKeySettings(t, f, remove, csrf); n != 200 {
			t.Fatal("delete", n)
		}
		if items, _ := listedKeys(t, f); len(items) != 0 {
			t.Fatal("old journal resurrected key", items)
		}
		if n := postKeySettings(t, f, remove, csrf); n != 404 {
			t.Fatal("repeated delete", n)
		}
		if !strings.Contains(adminQuery(t, f, ""), item.MaskedKey) {
			t.Fatal("request history was removed")
		}
		var rows int
		if err := db.QueryRow("SELECT COUNT(*) FROM token_usage WHERE key_id=?", item.ID).Scan(&rows); err != nil || rows != 0 {
			t.Fatal("usage not removed", rows, err)
		}
	})
	f := startUnifiedIn(t, dir, quotaAdmin, serve)
	if items, _ := listedKeys(t, f); len(items) != 0 {
		t.Fatal("policy survived restart", items)
	}
	if n, _ := ask(t, f, "new request", quotaKey); n != 200 {
		t.Fatal(n)
	}
	items, csrf := listedKeys(t, f)
	if len(items) != 1 || items[0].TokenQuota != 0 || items[0].TokensUsed != 0 {
		t.Fatal("expected a recent key without a policy", items)
	}
	if n := postKeySettings(t, f, map[string]any{"id": items[0].ID, "delete": true}, csrf); n != 200 {
		t.Fatal("remove recent key", n)
	}
	if items, _ := listedKeys(t, f); len(items) != 0 {
		t.Fatal("recent key remained", items)
	}
	allocateQuota(t, f, 8)
}
