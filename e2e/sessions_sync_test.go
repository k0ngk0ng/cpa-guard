package e2e

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/ncruces/go-sqlite3/driver"
)

const fixtureSyncToken = "synthetic-sync-token-for-end-to-end-tests"
const syncSessions = autoSessions + "sync_token = '" + fixtureSyncToken + "'\n"
const apiPath = "/guard/api/v1/sessions"

type syncEntry struct {
	ID         string `json:"id"`
	Session    string `json:"session_id"`
	Generation string `json:"generation"`
	Requests   int    `json:"requests"`
	Deleted    bool   `json:"deleted"`
}
type syncResult struct {
	Items  []syncEntry `json:"items"`
	Cursor string      `json:"next_cursor"`
	More   bool        `json:"has_more"`
}

func syncCall(t *testing.T, f *fixture, path string, token string, want int) (string, http.Header) {
	t.Helper()
	req, err := http.NewRequest("GET", f.url+apiPath+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" || bytes.Contains(b, []byte(fixtureSyncToken)) || bytes.Contains(b, []byte(recordingKey)) {
		t.Fatalf("unexpected sync response %d (want %d), %v", res.StatusCode, want, err)
	}
	return string(b), res.Header
}

func changes(t *testing.T, f *fixture, cursor string, limit int) syncResult {
	t.Helper()
	data, _ := syncCall(t, f, fmt.Sprintf("?cursor=%s&limit=%d", url.QueryEscape(cursor), limit), fixtureSyncToken, 200)
	var page syncResult
	if json.Unmarshal([]byte(data), &page) != nil || page.Cursor == "" || strings.Contains(data, "original-message") || strings.Contains(data, "csrfToken") {
		t.Fatal("invalid or unsafe sync list", data)
	}
	return page
}

func TestSessionSyncAccess(t *testing.T) {
	disabled := startUnified(t, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	syncCall(t, disabled, "", fixtureSyncToken, 404)
	f := startUnified(t, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	for _, token := range []string{"", recordingKey, "admin-test-password", "invalid"} {
		syncCall(t, f, "", token, 401)
	}
	syncCall(t, f, "?token="+fixtureSyncToken, "", 401)
	for _, path := range []string{"?limit=-1", "?limit=0", "?limit=201", "?limit=2&limit=3", "?cursor=invalid", "?unknown=true"} {
		syncCall(t, f, path, fixtureSyncToken, 400)
	}
	for _, method := range []string{"POST", "DELETE", "PUT"} {
		req, _ := http.NewRequest(method, f.url+apiPath, nil)
		req.Header.Set("Authorization", "Bearer "+fixtureSyncToken)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 405 {
			t.Fatal("sync token allowed a write", method, res.StatusCode)
		}
	}
	req, _ := http.NewRequest("GET", f.url+apiPath, nil)
	req.AddCookie(adminCookie(t, f))
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Bearer" {
		t.Fatal("sync endpoint requires a bearer token")
	}
	if res := guardRequest(t, f, "GET", "sessions", "", nil, http.Header{"Authorization": {"Bearer " + fixtureSyncToken}}); res.StatusCode != 401 {
		t.Fatal("sync token grants dashboard access")
	}
	if page := changes(t, f, "", 30); len(page.Items) != 0 || page.More {
		t.Fatal(page)
	}
	if f.requests.Load() != 0 {
		t.Fatal("sync requests reached upstream")
	}
}

func TestSessionSyncIncremental(t *testing.T) {
	f := startUnified(t, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	c := adminCookie(t, f)
	initial := changes(t, f, "", 1)
	first, _ := codexPost(t, f, recordingKey, "alpha", `{"input":"original-message-one"}`)
	codexPost(t, f, recordingKey, "beta", `{"input":"original-message-two"}`)
	sessionIndex(t, f, c, 2)
	one := changes(t, f, initial.Cursor, 1)
	if !one.More || len(one.Items) != 1 || one.Items[0].Session != "alpha" || one.Items[0].Generation == "" {
		t.Fatal(one)
	}
	a := one.Items[0]
	codexPost(t, f, recordingKey, "alpha", `{"input":"third-message"}`)
	list := sessionIndex(t, f, c, 3)
	two := changes(t, f, one.Cursor, 1)
	three := changes(t, f, two.Cursor, 1)
	if !two.More || len(two.Items) != 1 || two.Items[0].Session != "beta" || three.More || len(three.Items) != 1 || three.Items[0].ID != a.ID || three.Items[0].Requests != 2 || three.Items[0].Generation != a.Generation {
		t.Fatal("missed concurrent update", two, three)
	}
	if idle := changes(t, f, three.Cursor, 1); idle.More || len(idle.Items) != 0 || idle.Cursor != three.Cursor {
		t.Fatal(idle)
	}
	base := "/" + a.ID + "/archive.jsonl"
	gen := "generation=" + a.Generation
	part, h := syncCall(t, f, base+"?"+gen+"&through=1", fixtureSyncToken, 200)
	if h.Get("X-Guard-Through") != "1" || h.Get("X-Guard-Generation") != a.Generation || !strings.Contains(part, "original-message-one") || strings.Contains(part, "third-message") {
		t.Fatal("wrong snapshot")
	}
	tail, _ := syncCall(t, f, base+"?"+gen+"&after=1&through=2", fixtureSyncToken, 200)
	full, _ := syncCall(t, f, base, fixtureSyncToken, 200)
	if part+tail != full || strings.Contains(tail, "session_meta") || !strings.Contains(tail, "third-message") || full != sessionAction(t, f, c, list.Token, a.ID, "export", 200) {
		t.Fatal("incremental results differ from full archive")
	}
	if data, _ := syncCall(t, f, base+"?"+gen+"&after=2", fixtureSyncToken, 200); data != "" {
		t.Fatal("expected empty delta")
	}
	syncCall(t, f, base+"?after=1", fixtureSyncToken, 400)
	syncCall(t, f, base+"?"+gen+"&through=3", fixtureSyncToken, 409)
	syncCall(t, f, base+"?"+gen+"&after=2&through=1", fixtureSyncToken, 400)
	syncCall(t, f, "/bad/archive.jsonl", fixtureSyncToken, 404)
	rollout, h := syncCall(t, f, "/"+a.ID+"/rollout.jsonl?request_id="+first+"&model_provider=fixture", fixtureSyncToken, 200)
	if strings.Contains(rollout, "third-message") || !strings.Contains(rollout, "original-message-one") || !strings.Contains(rollout, `"model_provider":"fixture"`) || !strings.Contains(h.Get("Content-Disposition"), "rollout-") {
		t.Fatal("wrong rollout branch")
	}
	sessionAction(t, f, c, list.Token, a.ID, "delete", 200)
	deleted := changes(t, f, three.Cursor, 10)
	if len(deleted.Items) != 1 || !deleted.Items[0].Deleted || deleted.Items[0].ID != a.ID {
		t.Fatal("missing deletion", deleted)
	}
	syncCall(t, f, base, fixtureSyncToken, 404)
	codexPost(t, f, recordingKey, "alpha", `{"input":"reborn"}`)
	sessionIndex(t, f, c, 2)
	fresh := changes(t, f, deleted.Cursor, 10)
	if len(fresh.Items) != 1 || fresh.Items[0].Generation == a.Generation || fresh.Items[0].ID != a.ID {
		t.Fatal("recreated session ambiguous", fresh)
	}
	syncCall(t, f, base+"?"+gen+"&after=1", fixtureSyncToken, 409)
	if f.requests.Load() != 4 {
		t.Fatal("unexpected forwarding")
	}
}

func TestSessionSyncRestartAndReindex(t *testing.T) {
	dir := t.TempDir()
	var cursor string
	t.Run("original", func(t *testing.T) {
		f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		codexPost(t, f, recordingKey, "restart", `{"input":"original-message"}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
		cursor = changes(t, f, "", 50).Cursor
	})
	if t.Failed() {
		return
	}
	t.Run("restart", func(t *testing.T) {
		f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		if page := changes(t, f, cursor, 50); len(page.Items) != 0 {
			t.Fatal("duplicate after restart")
		}
		codexPost(t, f, recordingKey, "restart", `{"input":"next"}`)
		sessionIndex(t, f, adminCookie(t, f), 2)
		if page := changes(t, f, cursor, 50); len(page.Items) != 1 || page.Items[0].Requests != 2 {
			t.Fatal("lost update")
		}
	})
	if err := os.Remove(filepath.Join(dir, "state", "sessions", "index.sqlite")); err != nil {
		t.Fatal(err)
	}
	f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	syncCall(t, f, "?cursor="+url.QueryEscape(cursor), fixtureSyncToken, 409)
	if page := changes(t, f, "", 50); len(page.Items) != 1 || page.Items[0].Requests != 2 {
		t.Fatal("cannot resync")
	}
}

func TestSessionRowDetailsIsolated(t *testing.T) {
	f := maskedSession(t)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 2)
	id := list.Items[0].ID
	data := sessionAction(t, f, c, list.Token, id, "summary", 200)
	var page struct {
		History []struct {
			Request string `json:"request_id"`
		}
	}
	if json.Unmarshal([]byte(data), &page) != nil || len(page.History) != 2 || strings.Contains(data, "call-1") || strings.Contains(data, term) || strings.Contains(data, "masked_items") || strings.Contains(data, "messages") {
		t.Fatal("summary returned full content")
	}
	input, _ := json.Marshal(map[string]string{"action": "reveal", "id": id, "request": page.History[0].Request})
	res := guardRequest(t, f, "POST", "sessions", string(input), c, http.Header{"X-Guard-Csrf": {list.Token}})
	raw, _ := io.ReadAll(res.Body)
	if !bytes.Contains(raw, []byte("检查夜莺计划")) || bytes.Contains(raw, []byte("login.go")) || bytes.Contains(raw, []byte("已检查夜莺计划")) {
		t.Fatal("revealing one request returned another request")
	}
}

func TestSessionSyncUpgradeAndExpiry(t *testing.T) {
	dir := t.TempDir()
	t.Run("seed", func(t *testing.T) {
		if old := os.Getenv("CPA_GUARD_PRE_SYNC_BINARY"); old != "" {
			t.Setenv("CPA_GUARD_TEST_BINARY", old)
			t.Log("seed with pre-sync binary")
		}
		f := startUnifiedIn(t, dir, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		codexPost(t, f, recordingKey, "upgrade", `{"input":"old session"}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
	})
	if t.Failed() {
		return
	}
	update := func(stmt string) {
		t.Helper()
		db, err := sql.Open("sqlite3", filepath.Join(dir, "state", "sessions", "index.sqlite"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("CPA_GUARD_PRE_SYNC_BINARY") == "" {
		update("DROP TABLE sync_state;DROP TABLE session_changes")
	}
	var cursor string
	t.Run("discover existing archive", func(t *testing.T) {
		f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		page := changes(t, f, "", 10)
		if len(page.Items) != 1 || page.Items[0].Session != "upgrade" {
			t.Fatal("existing archive missing", page)
		}
		cursor = page.Cursor
		raw, _ := syncCall(t, f, "/"+page.Items[0].ID+"/archive.jsonl", fixtureSyncToken, 200)
		check(t, raw, "old session")
	})
	if t.Failed() {
		return
	}
	update("UPDATE sessions SET updated=1")
	t.Run("expired", func(t *testing.T) {
		f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
		page := changes(t, f, cursor, 10)
		if len(page.Items) != 1 || !page.Items[0].Deleted || page.Items[0].Session != "" {
			t.Fatal("missing expiry marker", page)
		}
	})
	update("UPDATE session_changes SET removed=1")
	f := startUnifiedIn(t, dir, syncSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	data, _ := syncCall(t, f, "?cursor="+url.QueryEscape(cursor), fixtureSyncToken, 409)
	check(t, data, "reset_cursor")
	if page := changes(t, f, "", 10); len(page.Items) != 0 {
		t.Fatal("expired markers retained")
	}
}
