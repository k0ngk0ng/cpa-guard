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
	"sync/atomic"
	"testing"
	"time"
)

const autoSessions = `
[guard]
memory_body_bytes = 0
[mask]
admin_key = "admin-test-password"
[sessions]
enabled = true
allow_keys = ["mask-selected-key","second-recording-key"]
`
const sessionConfig = autoSessions + `encryption_key_env = "GUARD_E2E_ARCHIVE"
`
const archiveEnv = "GUARD_E2E_ARCHIVE=synthetic-encryption-password-for-fixture"
const recordingKey = "mask-selected-key"
const userItem = `{"type":"message","role":"user","content":[{"type":"input_text","text":"检查夜莺计划"}]}`
const callItem = `{"type":"function_call","name":"read_file","call_id":"call-1","arguments":"{}"}`
const toolResult = `{"type":"function_call_output","call_id":"call-1","output":"login.go"}`

type sessionList struct {
	Token string `json:"csrfToken"`
	Items []struct {
		ID                      string
		Requests, Items, Masked int
	}
}

func codexPost(t *testing.T, f *fixture, key, sid, raw string) (string, string) {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("User-Agent", "codex_cli_rs/0.98.0")
	req.Header.Set("Session_id", sid)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res.StatusCode, err)
	}
	return res.Header.Get("X-Cpa-Guard-Request-ID"), string(body)
}

func sessionIndex(t *testing.T, f *fixture, cookie *http.Cookie, want int) sessionList {
	t.Helper()
	for stop := time.Now().Add(10 * time.Second); ; {
		res := guardRequest(t, f, "GET", "sessions", "", cookie, nil)
		var list sessionList
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || json.Unmarshal(b, &list) != nil || list.Token == "" || bytes.Contains(b, []byte(term)) {
			t.Fatal("bad session list", res.StatusCode, string(b))
		}
		total := 0
		for _, item := range list.Items {
			total += item.Requests
		}
		if total == want {
			return list
		}
		if total > want || time.Now().After(stop) {
			t.Fatal("unexpected session count", string(b))
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func sessionAction(t *testing.T, f *fixture, cookie *http.Cookie, token, id, action string, want int) string {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"id": id, "action": action})
	res := guardRequest(t, f, "POST", "sessions", string(body), cookie, http.Header{"X-Guard-Csrf": {token}})
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatal("session action", action, res.StatusCode, err, string(b))
	}
	if action == "export" && want == 200 {
		if !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
			t.Fatal("export should download")
		}
		for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
			if !json.Valid(line) {
				t.Fatal("invalid JSONL", string(line))
			}
		}
	}
	return string(b)
}

func sessionUpstream(w http.ResponseWriter, r *http.Request) {
	received(r)
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"id":"r-1","output":[{"id":"wire-id","status":"completed","type":"function_call","name":"read_file","call_id":"call-1","arguments":"{}"}]}`)
}

func maskedSession(t *testing.T) *fixture {
	var calls atomic.Int32
	f := startUnified(t, strings.Replace(autoSessions, "[mask]", `[retry]
max_attempts=2
initial_backoff_ms=1
[mask]
enabled=true
seed="unified-seed-with-at-least-thirty-two-bytes"
allow_keys=["mask-selected-key"]
policy.words=["夜莺计划"]`, 1), func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 1 {
			sessionUpstream(w, r)
			return
		}
		raw := received(r)
		ph := tokenPattern.FindString(raw)
		if ph == "" || strings.Contains(raw, term) {
			t.Error("unmasked upstream input")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 2 {
			fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"id\":\"discard-me\"}}\n\ndata: {\"type\":\"error\",\"error\":{\"code\":\"server_error\"}}\n\n")
			return
		}
		item := fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":"已检查%s"}]}`, ph)
		for _, piece := range []string{"已检查" + ph[:len(ph)/2], ph[len(ph)/2:]} {
			fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":%q}\r\n\r\n", piece)
			w.(http.Flusher).Flush()
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.output_item.done\",\"item\":%s,\"output_index\":0}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"r-2\",\"output\":[%s],\"usage\":{\"output_tokens\":9}}}\n\n", item, item)
	}, "GUARD_SESSION_KEY=")
	for _, items := range []string{userItem, userItem + "," + callItem + "," + toolResult} {
		_, out := codexPost(t, f, recordingKey, "client-affinity", `{"model":"alias","client_metadata":{"originator":"codex_chatgpt_ios_remote","session_id":"session-A","thread_id":"main-thread","turn_id":"turn-1"},"input":[`+items+`]}`)
		if strings.Contains(items, toolResult) && (!strings.Contains(out, term) || strings.Contains(out, "discard-me")) {
			t.Fatal("unexpected client response", out)
		}
	}
	return f
}

func TestSessionRestoredStreamAndPrivacy(t *testing.T) {
	f := maskedSession(t)
	if guardRequest(t, f, "GET", "sessions", "", nil, nil).StatusCode != 401 {
		t.Fatal("unprotected recordings")
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 2)
	if len(list.Items) != 1 || list.Items[0].Items != 4 || list.Items[0].Masked != 2 {
		t.Fatal("prefix or SSE duplication", list)
	}
	id := list.Items[0].ID
	sessionAction(t, f, c, "", id, "export", 403)
	sessionAction(t, f, c, "", id, "delete", 403)
	sessionAction(t, f, c, list.Token, "../not-a-file", "export", 404)
	hidden := sessionAction(t, f, c, list.Token, id, "detail", 200)
	if strings.Contains(hidden, term) || strings.Contains(hidden, "login.go") {
		t.Fatal("default view exposed content")
	}
	visible := sessionAction(t, f, c, list.Token, id, "reveal", 200)
	check(t, visible, "已检查夜莺计划", "login.go", "turn-1", "main-thread")
	exported := sessionAction(t, f, c, list.Token, id, "export", 200)
	check(t, exported, `"type":"session_meta"`, "session-A", `"prefix":2`, `"attempts":2`, "output_tokens", "mask_started_at", "mask_finished_at", "restore_first_at", "restore_last_at", `"masked_items":[1]`, "TERM")
	if strings.Count(exported, "检查夜莺计划") != 2 || strings.Count(exported, `"type":"response_item"`) != 4 || strings.Contains(exported, recordingKey) || strings.Contains(exported, "discard-me") || tokenPattern.MatchString(exported) {
		t.Fatal("wrong client view", exported)
	}
	page := adminQuery(t, f, "")
	check(t, page, "开始脱敏", "脱敏完成", "首次还原", "data-session", id)
	root := filepath.Join(filepath.Dir(f.configPath), "state", "sessions")
	var lines int
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(b, []byte(term)) || bytes.Contains(b, []byte(recordingKey)) || bytes.Contains(b, []byte("login.go")) {
			t.Error("plaintext leaked", path)
		}
		if strings.HasSuffix(path, ".jsonl") {
			info, _ := entry.Info()
			if info.Mode().Perm() != 0600 {
				t.Error(info.Mode())
			}
			for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
				if !json.Valid(line) {
					t.Fatal("not jsonl")
				}
				lines++
			}
		}
		return nil
	})
	if err != nil || lines == 0 {
		t.Fatal("missing archive", err)
	}
	if dir := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"); dir != "" {
		if err := os.WriteFile(filepath.Join(dir, "session-sample.jsonl"), []byte(exported), 0600); err != nil {
			t.Fatal(err)
		}
	}
	sessionAction(t, f, c, list.Token, id, "delete", 200)
	sessionIndex(t, f, c, 0)
	sessionAction(t, f, c, list.Token, id, "export", 404)
}

func TestSessionCodexOnlyAndIsolation(t *testing.T) {
	f := startUnified(t, sessionConfig+"\n[models.denied]\nallow_keys=[]", sessionUpstream, archiveEnv)
	c := adminCookie(t, f)
	for _, agent := range []string{"other_agent", "claude-code", "not-codex", "openai-python", ""} {
		req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"gpt-5-codex","prompt_cache_key":"cache","client_metadata":{"session_id":"S","thread_id":"T"},"input":"ignored"}`))
		req.Header.Set("User-Agent", agent+"/1.0")
		req.Header.Set("Session-Id", "S")
		req.Header.Set("Authorization", "Bearer "+recordingKey)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil || res.StatusCode != 200 {
			t.Fatal(err)
		}
		res.Body.Close()
	}
	codexPost(t, f, "not-listed-key", "S", `{"model":"alias","input":"ignored"}`)
	for _, key := range []string{recordingKey, "second-recording-key"} {
		codexPost(t, f, key, "S", `{"model":"alias","input":"message-`+key[:4]+`"}`)
	}
	list := sessionIndex(t, f, c, 2)
	if len(list.Items) != 2 || list.Items[0].ID == list.Items[1].ID {
		t.Fatal("key isolation", list)
	}
	for _, row := range list.Items {
		raw := sessionAction(t, f, c, list.Token, row.ID, "export", 200)
		if strings.Contains(raw, "ignored") || strings.Contains(raw, "message-mask") == strings.Contains(raw, "message-seco") {
			t.Fatal("other agent captured", raw)
		}
	}
	if f.requests.Load() != 8 {
		t.Fatal("capture changed forwarding")
	}
}

func TestSessionBranchAndRebuild(t *testing.T) {
	dir := t.TempDir()
	config := sessionConfig + fmt.Sprintf("\ndirectory=%q\n", dir)
	t.Run("initial", func(t *testing.T) {
		f := startUnified(t, config, sessionUpstream, archiveEnv)
		codexPost(t, f, recordingKey, "tree", `{"input":[`+userItem+`]}`)
		sessionIndex(t, f, adminCookie(t, f), 1)
	})
	if err := os.Remove(filepath.Join(dir, "index.sqlite")); err != nil {
		t.Fatal(err)
	}
	f := startUnified(t, config, sessionUpstream, archiveEnv)
	c := adminCookie(t, f)
	for _, body := range []string{
		`{"input":[` + userItem + "," + callItem + "," + toolResult + `]}`,
		`{"input":[` + userItem + "," + userItem + `]}`,
		`{"input":[` + userItem + "," + callItem + `],"client_metadata":{"thread_id":"child","x-codex-turn-metadata":"{\"parent_thread_id\":\"tree\",\"request_kind\":\"compaction\"}"}}`,
		`{"input":[` + toolResult + `],"previous_response_id":"r-1"}`,
	} {
		codexPost(t, f, recordingKey, "tree", body)
	}
	list := sessionIndex(t, f, c, 5)
	if len(list.Items) != 1 {
		t.Fatal(list)
	}
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, `"prefix":2`, `"prefix":1`, `"parent_thread_id":"tree"`, "compaction", "child", "previous_response_id")
	if strings.Count(raw, "检查夜莺计划") != 2 {
		t.Fatal("prefix lost or repeated message merged", raw)
	}
}

func TestSessionPartialStreamAndAttachments(t *testing.T) {
	f := startUnified(t, sessionConfig, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"output_index\":0,\"delta\":\"partial answer\"}\n\ndata: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":1,\"delta\":\"partial tool\"}\n\n")
	}, archiveEnv)
	codexPost(t, f, recordingKey, "partial", `{"input":[{"type":"message","role":"user","content":[{"type":"input_image","image_url":"data:image/png;base64,NEVER_CAPTURE_PHOTO"}]}]}`)
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 1)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	check(t, raw, "partial answer", "partial tool", "incomplete", "attachment_omitted")
	if strings.Contains(raw, "NEVER_CAPTURE_PHOTO") {
		t.Fatal("unexpected attachment")
	}
}

func TestSessionPrefixStorage(t *testing.T) {
	f := startUnified(t, sessionConfig, sessionUpstream, archiveEnv)
	data := strings.Repeat("prefix-data", 8192)
	var history []string
	total := 0
	for i := range 12 {
		history = append(history, fmt.Sprintf(`{"role":"user","content":"%d %s"}`, i, data))
		request := `{"input":[` + strings.Join(history, ",") + `]}`
		total += len(request)
		codexPost(t, f, recordingKey, "long", request)
		history = append(history, callItem)
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, 12)
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	latest := sessionAction(t, f, c, list.Token, list.Items[0].ID, "rollout", 200)
	if !strings.Contains(latest, "11 "+data) || strings.Contains(latest, `"type":"request"`) {
		t.Fatal("latest rollout did not select the last recorded request across pages")
	}
	if strings.Count(raw, data) != 12 || len(raw) > total/4 {
		t.Fatal("prefix storage not incremental", len(raw), total)
	}
	t.Logf("uploaded=%d exported=%d items=%d", total, len(raw), list.Items[0].Items)
}
