package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const genericLimitBody = `{"error":{"message":"Too Many Requests","type":"cpa_guard_error"}}`
const genericLimitFrame = `{"error":{"message":"Too Many Requests","type":"cpa_guard_error"},"status":429,"type":"error"}`

type keyItem struct {
	ID, MaskedKey, Label                                 string
	Enabled, Locked                                      bool
	RPM, Concurrency, Active                             int
	TokenQuota, TokensUsed                               int64
	TokenTopUp, TokenLimit                               int64
	TokenResetDay                                        int
	NextResetAt                                          time.Time
	WeeklyTokenQuota, WeeklyTokenLimit, WeeklyTokenTopUp int64
	WeeklyTokensUsed                                     int64
	WeeklyTokensRemaining                                *int64
	WeeklyNextResetAt                                    time.Time
	PlanID                                               string
	TokensRemaining                                      *int64
}

func listedKeys(t *testing.T, f *fixture) ([]keyItem, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", f.url+"/guard/keys", nil)
	req.AddCookie(adminCookie(t, f))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var reply struct {
		Items     []keyItem
		CSRFToken string
	}
	if res.StatusCode != 200 || json.NewDecoder(res.Body).Decode(&reply) != nil {
		t.Fatal("key management unavailable", res.StatusCode)
	}
	return reply.Items, reply.CSRFToken
}

func saveKey(t *testing.T, f *fixture, item keyItem, token string) int {
	t.Helper()
	return postKeySettings(t, f, map[string]any{"id": item.ID, "enabled": item.Enabled, "locked": item.Locked, "rpm": item.RPM, "concurrency": item.Concurrency, "label": item.Label}, token)
}

func postKeySettings(t *testing.T, f *fixture, settings map[string]any, token string) int {
	t.Helper()
	body, _ := json.Marshal(settings)
	req, _ := http.NewRequest("POST", f.url+"/guard/keys", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Guard-CSRF", token)
	req.AddCookie(adminCookie(t, f))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode
}

func TestGuardKeyAddBeforeFirstRequest(t *testing.T) {
	const key = "sk-new-private-key-4392"
	f := startUnified(t, "[mask]\nenabled=false\nadmin_key='admin-test-password'", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	})
	items, token := listedKeys(t, f)
	if len(items) != 0 {
		t.Fatal("expected an empty dashboard")
	}
	settings := map[string]any{"key": "  " + key + " ", "label": " New team ", "enabled": true, "locked": true, "rpm": 1, "concurrency": 2}
	if n := postKeySettings(t, f, settings, ""); n != 403 {
		t.Fatal("creation without CSRF token", n)
	}
	if n := postKeySettings(t, f, settings, token); n != 200 {
		t.Fatal("could not add key", n)
	}
	if n := postKeySettings(t, f, map[string]any{"key": key, "locked": false}, token); n != 409 {
		t.Fatal("duplicate key should not overwrite policy", n)
	}
	items, _ = listedKeys(t, f)
	if len(items) != 1 || f.requests.Load() != 0 {
		t.Fatal("adding a key generated traffic or duplicate entries")
	}
	item := items[0]
	if len(item.ID) != 64 || item.MaskedKey != "sk-n****4392" || item.Label != "New team" || !item.Locked || item.RPM != 1 || item.Concurrency != 2 {
		t.Fatal("incorrect new key policy")
	}
	state := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml")
	raw, err := os.ReadFile(state)
	if err != nil || strings.Contains(string(raw), key) || !strings.Contains(string(raw), item.ID) {
		t.Fatal("key missing or stored in clear", err)
	}
	other := startGuardAt(t, func(http.ResponseWriter, *http.Request) { t.Error("locked key reached upstream after restart") }, false, "", "", "GUARD_KEY_STATE_FILE="+state)
	for _, server := range []*fixture{f, other} {
		if n, _ := ask(t, server, "first request", key); n != 429 || server.requests.Load() != 0 {
			t.Fatal("first request bypassed lock", n)
		}
	}
	item.Locked = false
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal("could not edit added key", n)
	}
	if n, _ := ask(t, f, "allowed", key); n != 200 {
		t.Fatal("unlock failed", n)
	}
	if n, body := ask(t, f, "limited", key); n != 429 || body != genericLimitBody || f.requests.Load() != 1 {
		t.Fatal("added key limits ignored", n)
	}
}

func TestGuardKeyAddValidation(t *testing.T) {
	f := start(t, func(http.ResponseWriter, *http.Request) { t.Error("management reached upstream") })
	monitored(t, f)
	_, token := listedKeys(t, f)
	for _, key := range []string{"", "  ", "*", "one two", "abc\x00def", "sk-t****4392"} {
		if n := postKeySettings(t, f, map[string]any{"key": key}, token); n != 400 {
			t.Fatal("invalid key accepted", n)
		}
	}
	if n := postKeySettings(t, f, map[string]any{"key": "short"}, token); n != 200 {
		t.Fatal("could not add key with default settings", n)
	}
	items, _ := listedKeys(t, f)
	if len(items) != 1 || items[0].MaskedKey != "****" || !items[0].Enabled || items[0].Locked || items[0].RPM != 0 || items[0].Concurrency != 0 {
		t.Fatal("invalid default settings or short key exposed")
	}
	if n := postKeySettings(t, f, map[string]any{"key": "another", "id": items[0].ID, "enabled": false, "rpm": 0, "concurrency": 0}, token); n != 400 {
		t.Fatal("ambiguous create and edit accepted", n)
	}
	if n := postKeySettings(t, f, map[string]any{"key": "another", "enabled": false}, token); n != 200 {
		t.Fatal("different key with the same masked display rejected", n)
	}
	if n, _ := ask(t, f, "blocked", "another"); n != 403 {
		t.Fatal("disabled key allowed", n)
	}
}

func TestGuardKeyLockUntilExplicitUnlock(t *testing.T) {
	const key = "lock-control-key-94531"
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }, true, "[models.denied]\nallow_keys=[]\n", "", "RETRY_429_ENABLED=true")
	monitored(t, f)
	if n, _ := ask(t, f, "before lock", key); n != 200 {
		t.Fatal(n)
	}
	items, token := listedKeys(t, f)
	if len(items) != 1 || items[0].Locked {
		t.Fatal("unexpected initial key status", items)
	}
	item := items[0]
	item.Locked, item.RPM, item.Concurrency = true, 1, 1
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal("lock failed", n)
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "enabled": true, "rpm": 1, "concurrency": 1, "label": "legacy edit"}, token); n != 200 {
		t.Fatal("old dashboard could not edit the key", n)
	}
	items, _ = listedKeys(t, f)
	if !items[0].Locked || items[0].Label != "legacy edit" {
		t.Fatal("omitting locked changed the lock", items)
	}
	for _, tc := range []struct{ method, path, header, value, body string }{
		{"POST", "/v1/responses", "Authorization", "Bearer " + key, `{"model":"alias","stream":true}`},
		{"POST", "/v1/messages", "X-Api-Key", key, `{"model":"denied"}`},
		{"GET", "/v1/models", "X-Goog-Api-Key", key, ""},
		{"POST", "/v1/responses", "Authorization", "Bearer " + key, "invalid"},
	} {
		req, err := http.NewRequest(tc.method, f.url+tc.path, strings.NewReader(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(tc.header, tc.value)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 429 || res.Header.Get("Retry-After") != "" || res.Header.Get("X-Cpa-Guard-Attempts") != "" || string(body) != genericLimitBody {
			t.Fatal("expected a permanent local 429", tc.path, res.StatusCode, string(body), err)
		}
	}
	_, feed := guardFeed(t, f, `{"pageSize":1}`, true)
	check(t, feed.RowsHTML, "Key 锁定", "HTTP 429", "未提交上游")
	if n, _ := ask(t, f, "another key", "lock-different-key-94531"); n != 200 || f.requests.Load() != 2 {
		t.Fatal("lock leaked across keys or reached upstream", n, f.requests.Load())
	}
	state := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml")
	other := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) { t.Error("locked key reached upstream after restart") }, false, "", "", "GUARD_KEY_STATE_FILE="+state)
	if n, _ := ask(t, other, "after restart", key); n != 429 || other.requests.Load() != 0 {
		t.Fatal("restart forgot key lock", n)
	}
	item.Locked = false
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal("unlock failed", n)
	}
	if n, _ := ask(t, f, "after unlock", key); n != 200 {
		t.Fatal("lock consumed quota or did not lift", n)
	}
	if n, body := ask(t, f, "over quota", key); n != 429 || body != genericLimitBody || f.requests.Load() != 3 {
		t.Fatal("unlock lost the RPM policy", n, body)
	}
}

func TestGuardKeyControlsDisableEnableAndRPM(t *testing.T) {
	const key = "key-control-original-94531"
	f := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true}`) })
	monitored(t, f)
	if n, _ := ask(t, f, "hello", key); n != 200 {
		t.Fatal(n)
	}
	items, token := listedKeys(t, f)
	if len(items) != 1 || len(items[0].ID) != 64 || !items[0].Enabled || strings.Contains(items[0].MaskedKey, key) {
		t.Fatal("key identity or defaults incorrect", items)
	}
	item := items[0]
	item.Enabled = false
	if n := saveKey(t, f, item, ""); n != 403 {
		t.Fatal("key mutation lacks CSRF protection", n)
	}
	unchanged, _ := listedKeys(t, f)
	if !unchanged[0].Enabled {
		t.Fatal("failed CSRF check changed policy")
	}
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal(n)
	}
	if n, _ := ask(t, f, "hello", key); n != 403 || f.requests.Load() != 1 {
		t.Fatal("disabled key reached upstream", n)
	}
	for _, query := range []bool{false, true} {
		address := f.url + "/v1/responses"
		if query {
			address += "?key=" + key
		}
		req, _ := http.NewRequest("POST", address, strings.NewReader(`{"input":"hello"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		if !query {
			req.Header.Set("X-Api-Key", key)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 401 || f.requests.Load() != 1 {
			t.Fatal("ambiguous credentials bypassed disabled key", res.StatusCode)
		}
	}
	item.Enabled = true
	item.RPM = 2
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal(n)
	}
	for range 2 {
		if n, _ := ask(t, f, "hello", key); n != 200 {
			t.Fatal("RPM blocked permitted traffic", n)
		}
	}
	if n, _ := ask(t, f, "hello", key); n != 429 || f.requests.Load() != 3 {
		t.Fatal("RPM limit did not reject excess traffic", n)
	}
	if n, _ := ask(t, f, "hello", "different-key-94531"); n != 200 {
		t.Fatal("limit leaked across keys", n)
	}
	item.RPM = 0
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal(n)
	}
	if n, _ := ask(t, f, "hello", key); n != 200 {
		t.Fatal("zero RPM did not restore unlimited traffic", n)
	}
	state := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml")
	raw, err := os.ReadFile(state)
	if err != nil || strings.Contains(string(raw), key) || !strings.Contains(string(raw), item.ID) {
		t.Fatal("key state missing or stores original credentials", err)
	}
}

func TestGuardKeyConcurrencyReleasesAfterStream(t *testing.T) {
	const key = "concurrency-key-94531"
	arrived, resume := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		if strings.Contains(body, "hold-open") {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {}\n\n")
			w.(http.Flusher).Flush()
			arrived <- struct{}{}
			<-resume
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, `{}`)
	})
	monitored(t, f)
	if n, _ := ask(t, f, "hello", key); n != 200 {
		t.Fatal(n)
	}
	items, token := listedKeys(t, f)
	item := items[0]
	item.Concurrency = 1
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal(n)
	}
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"hold-open","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	select {
	case <-arrived:
	case <-time.After(time.Second):
		t.Fatal("stream never arrived")
	}
	if n, body := ask(t, f, "hello", key); n != 429 || body != genericLimitBody {
		release()
		t.Fatal("concurrency did not cover active stream", n)
	}
	release()
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	if n, _ := ask(t, f, "hello", key); n != 200 {
		t.Fatal("concurrency slot leaked", n)
	}
}

func catalogRequest(t *testing.T, f *fixture, key, path string) *http.Response {
	t.Helper()
	req, err := http.NewRequest("GET", f.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestGuardKeyCatalogDuringWebSocket(t *testing.T) {
	const key = "catalog-during-socket"
	f := startUnified(t, quotaAdmin+"\n[models.hidden]\nallow_keys=[]", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/responses" {
			webSocketEcho(t, w, r, nil)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[{"id":"public"},{"id":"hidden"}]}`)
	})
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": key, "concurrency": 1}, csrf); n != 200 {
		t.Fatal(n)
	}
	conn, reader, upgrade := openWebSocket(t, f, "/v1/responses", key, nil, nil)
	requireWebSocketUpgrade(t, upgrade, 1)
	defer conn.Close()
	readWebSocketFrame(t, reader)
	for _, path := range []string{"/v1/models", "/v1/models?client_version=0.74.0"} {
		res := catalogRequest(t, f, key, path)
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || !bytes.Contains(body, []byte("public")) || bytes.Contains(body, []byte("hidden")) {
			t.Fatalf("catalog blocked or unfiltered while socket active: %s %d %s %v", path, res.StatusCode, body, err)
		}
	}
	items, _ := listedKeys(t, f)
	if len(items) != 1 || items[0].Active != 1 {
		t.Fatal("catalog changed connection count", items)
	}
	for _, path := range []string{"/v1/responses", "/v1/models", "/v1/models/alias:generateContent"} {
		if n, body := send(t, f, path, `{"model":"alias"}`, "Authorization", "Bearer "+key); n != 429 || body != genericLimitBody {
			t.Fatal("expected generic concurrency rejection for POST", path, n, body)
		}
	}
	_, _, denied := openWebSocket(t, f, "/v1/models", key, nil, nil)
	body, err := io.ReadAll(denied.Body)
	denied.Body.Close()
	if err != nil || denied.StatusCode != 429 || string(body) != genericLimitBody || denied.Header.Get("Retry-After") != "" || f.requests.Load() != 3 {
		t.Fatal("upgrade bypassed limit or disclosed the cause", denied.StatusCode, string(body), err, f.requests.Load())
	}
}

func TestGuardKeySlowCatalogCountsOnlyRPM(t *testing.T) {
	const key = "catalog-rpm-key"
	resume := make(chan struct{})
	defer close(resume)
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[`)
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-resume:
			}
			fmt.Fprint(w, `]}`)
			return
		}
		fmt.Fprint(w, `{}`)
	})
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": key, "concurrency": 1, "rpm": 2}, csrf); n != 200 {
		t.Fatal(n)
	}
	res := catalogRequest(t, f, key, "/v1/models?client_version=0.74.0")
	defer res.Body.Close()
	if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != nil || res.StatusCode != 200 {
		t.Fatal("catalog did not start", res.StatusCode, err)
	}
	items, _ := listedKeys(t, f)
	if len(items) != 1 || items[0].Active != 0 {
		t.Error("unfinished catalog counted against key concurrency", items)
	}
	if n, body := ask(t, f, "generate", key); n != 200 {
		t.Fatal("catalog held a generation slot", n, body)
	}
	limited := catalogRequest(t, f, key, "/v1/models")
	defer limited.Body.Close()
	body, err := io.ReadAll(limited.Body)
	if err != nil || limited.StatusCode != 429 || string(body) != genericLimitBody || f.requests.Load() != 2 {
		t.Fatal("catalog did not honor RPM", limited.StatusCode, string(body), err)
	}
}

func TestGuardKeyDisabledStateSurvivesNewProcess(t *testing.T) {
	const key = "persistent-key-94531"
	f := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	monitored(t, f)
	ask(t, f, "hello", key)
	items, token := listedKeys(t, f)
	item := items[0]
	item.Enabled = false
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal(n)
	}
	state := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml")
	other := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) { t.Error("disabled persistent key reached upstream") }, true, "", "", "GUARD_KEY_STATE_FILE="+state)
	if n, _ := ask(t, other, "hello", key); n != 403 || other.requests.Load() != 0 {
		t.Fatal("restart forgot disabled key", n)
	}
}
