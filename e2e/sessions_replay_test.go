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

func TestSessionConcurrentForksAndRollout(t *testing.T) {
	f := startUnified(t, sessionConfig, sessionUpstream, archiveEnv)
	c := adminCookie(t, f)
	var wg sync.WaitGroup
	ids := make([]string, 16)
	for i := range ids {
		wg.Go(func() {
			body := fmt.Sprintf(`{"model":"alias","input":[%s,%s,{"type":"function_call_output","call_id":"call-1","output":"branch-%02d"}],"client_metadata":{"session_id":"concurrent","thread_id":"thread-%d","originator":"codex_vscode"}}`, userItem, callItem, i, i)
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+recordingKey)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			io.Copy(io.Discard, res.Body)
			ids[i] = res.Header.Get("X-Cpa-Guard-Request-ID")
		})
	}
	wg.Wait()
	list := sessionIndex(t, f, c, len(ids))
	if len(list.Items) != 1 || list.Items[0].Items != 2+2*len(ids) {
		t.Fatal("fork records lost", list)
	}
	full := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	if strings.Count(full, "检查夜莺计划") != 1 {
		t.Fatal("inherited context duplicated")
	}
	for _, i := range []int{0, 9, 15} {
		body, _ := json.Marshal(map[string]any{"action": "rollout", "request": ids[i], "id": list.Items[0].ID})
		res := guardRequest(t, f, "POST", "sessions", string(body), c, http.Header{"X-Guard-Csrf": {list.Token}})
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || bytes.Count(raw, []byte("branch-")) != 1 || bytes.Count(raw, []byte(`"type":"response_item"`)) != 4 {
			t.Fatal("unexpected branch", res.StatusCode, string(raw))
		}
		check(t, string(raw), fmt.Sprintf("branch-%02d", i), "session_meta", "检查夜莺计划")
		if strings.Contains(string(raw), `"id":"thread-`) || !strings.Contains(string(raw), `"source":"cli"`) || !strings.Contains(string(raw), `"model_provider":"openai"`) {
			t.Fatal("unusable Codex metadata")
		}
		if i == 9 && os.Getenv("PAGOR_MASK_TEST_ARTIFACTS") != "" {
			if err := os.WriteFile(filepath.Join(os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"), "session-branch.jsonl"), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestSessionHeaderIdentityAndTiming(t *testing.T) {
	config := strings.Replace(sessionConfig, "[mask]", "[mask]\nenabled=true\nseed='unified-seed-with-at-least-thirty-two-bytes'\npolicy.words=['夜莺计划']", 1)
	f := startUnified(t, config, func(w http.ResponseWriter, r *http.Request) {
		raw := received(r)
		ph := tokenPattern.FindString(raw)
		if ph == "" {
			t.Error("missing substitution")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"json-result","output":[{"role":"assistant","content":%q}]}`, ph)
	}, archiveEnv)
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划","instructions":"task instructions","tools":[],"model":"gpt-5"}`))
	req.Header.Set("Authorization", "Bearer "+recordingKey)
	req.Header.Set("Session-Id", "affinity")
	req.Header.Set("Originator", "codex_cli_rs")
	req.Header.Set("Thread-Id", "json-thread")
	req.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"json-session","turn_id":"json-turn"}`)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !bytes.Contains(payload, []byte(term)) {
		t.Fatal("wrong JSON returned")
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, "json-session", "json-turn", "json-thread", "task instructions", "json-result")
	parts := strings.Split(strings.TrimSpace(raw), "\n")
	var entry struct{ Payload map[string]any }
	if json.Unmarshal([]byte(parts[len(parts)-1]), &entry) != nil {
		t.Fatal("bad request record")
	}
	var last time.Time
	for _, name := range []string{"received_at", "mask_started_at", "mask_finished_at", "restore_first_at", "restore_last_at", "completed_at"} {
		ts, err := time.Parse(time.RFC3339Nano, fmt.Sprint(entry.Payload[name]))
		if err != nil || ts.Before(last) {
			t.Fatal(name, err)
		}
		last = ts
	}
	if strings.Count(raw, term) != 2 || strings.Contains(raw, "affinity") {
		t.Fatal("wrong before/after content", raw)
	}
}

func TestSessionRecoveryAfterTornWrite(t *testing.T) {
	dir := t.TempDir()
	config := sessionConfig + fmt.Sprintf("\ndirectory=%q\n", dir)
	t.Run("first", func(t *testing.T) {
		f := startUnified(t, config, sessionUpstream, archiveEnv)
		codexPost(t, f, recordingKey, "torn", `{"input":"first input"}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
	})
	paths, _ := filepath.Glob(filepath.Join(dir, "archives", "*", "rollout.jsonl"))
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	file, err := os.OpenFile(paths[0], os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteString(`{"v":1,"data":"incom`); err != nil {
		t.Fatal(err)
	}
	file.Close()
	f := startUnified(t, config, sessionUpstream, archiveEnv)
	codexPost(t, f, recordingKey, "torn", `{"input":"first input"}`)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 2)
	if len(list.Items) != 1 || list.Items[0].Items != 2 {
		t.Fatal(list)
	}
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	if strings.Count(raw, "first input") != 1 || strings.Count(raw, `"type":"request"`) != 2 {
		t.Fatal(raw)
	}
}

func TestSessionDisabledAndStorageFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, config := range []string{strings.Replace(sessionConfig, "enabled = true", "enabled = false", 1), sessionConfig + fmt.Sprintf("\ndirectory = %q", path)} {
		f := startUnified(t, config, sessionUpstream, archiveEnv)
		_, out := codexPost(t, f, recordingKey, "test", `{"input":"client message"}`)
		if !strings.Contains(out, "call-1") {
			t.Fatal("archive changed forwarding")
		}
		if _, err := os.Stat(filepath.Join(filepath.Dir(f.configPath), "state", "sessions")); !os.IsNotExist(err) {
			t.Fatal("unexpected directory")
		}
		if guardRequest(t, f, "GET", "sessions", "", adminCookie(t, f), nil).StatusCode != 404 {
			t.Fatal("archive unexpectedly available")
		}
	}
	if data, _ := os.ReadFile(path); string(data) != "original" {
		t.Fatal("file overwritten")
	}
}

func TestSessionWrongKeyPreservesHistory(t *testing.T) {
	dir := t.TempDir()
	config := sessionConfig + fmt.Sprintf("\ndirectory=%q\n", dir)
	t.Run("first", func(t *testing.T) {
		f := startUnified(t, config, sessionUpstream, archiveEnv)
		codexPost(t, f, recordingKey, "saved", `{"input":"original history"}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
	})
	t.Run("wrong", func(t *testing.T) {
		f := startUnified(t, config, sessionUpstream, archiveEnv+"-changed")
		_, out := codexPost(t, f, recordingKey, "other", `{"input":"wrong key"}`)
		if !strings.Contains(out, "call-1") {
			t.Fatal("forwarding failed")
		}
		if guardRequest(t, f, "GET", "sessions", "", adminCookie(t, f), nil).StatusCode != 404 {
			t.Fatal("opened an archive with another encryption key")
		}
	})
	f := startUnified(t, config, sessionUpstream, archiveEnv)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, "original history")
}

func TestSessionRejectsUnauthorizedAndUnrelatedRoute(t *testing.T) {
	f := startUnified(t, sessionConfig+"\n[models.denied]\nallow_keys=[]", sessionUpstream, archiveEnv)
	for _, test := range []struct {
		path, model string
		status      int
	}{
		{"/v1/responses", "denied", 403}, {"/v1/chat/completions", "allowed", 200}, {"/v1/messages", "allowed", 200},
	} {
		req, _ := http.NewRequest("POST", f.url+test.path, strings.NewReader(fmt.Sprintf(`{"model":"%s","input":"ignored"}`, test.model)))
		req.Header.Set("Authorization", "Bearer "+recordingKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Originator", "codex_cli_rs")
		req.Header.Set("Session-Id", "S")
		res, err := http.DefaultClient.Do(req)
		if err != nil || res.StatusCode != test.status {
			t.Fatal(test.path, err)
		}
		res.Body.Close()
	}
	codexPost(t, f, recordingKey, "S", `{"model":"allowed","input":"accepted"}`)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	if strings.Contains(raw, "ignored") || !strings.Contains(raw, "accepted") || f.requests.Load() != 3 {
		t.Fatal("wrong capture scope")
	}
}
