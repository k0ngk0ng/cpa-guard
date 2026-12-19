package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestSessionOfficialCodexClients(t *testing.T) {
	const ios = "codex_chatgpt_ios_remote"
	const android = "codex_chatgpt_android_remote"
	const desktop = "codex_chatgpt_desktop"
	const root = "019a2b3c-4d5e-7f60-8a9b-0c1d2e3f4a5b"
	const child = "019a2b3c-4d5e-7f60-8a9b-0c1d2e3f4a5c"
	const config = `[mask]
admin_key="admin-test-password"
[sessions]
enabled=true
allow_keys=["*"]
`
	f := startUnified(t, config, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r_ok\",\"status\":\"completed\",\"output\":[{\"type\":\"message\",\"role\":\"assistant\",\"content\":[{\"type\":\"output_text\",\"text\":\"received\"}]}]}}\n\n")
	}, "GUARD_SESSION_KEY=")
	cases := []struct {
		label, origin, agent, client string
		full, record                 bool
	}{
		{"ios-main", ios, ios, ios, true, true},
		{"ios-child", ios, ios, ios, true, true},
		{"android-child", android, android, android, true, true},
		{"desktop", desktop, desktop, desktop, true, true},
		{"android-header", android, "", "", false, true},
		{"ios-agent", "", ios, "", false, true},
		{"android-body", "", "", android, false, true},
		{"unknown-product", ios + "_copy", ios + "_copy", "", true, false},
		{"other-product", "other_agent", ios, ios, true, false},
		{"other-body", ios, ios, "other_agent", true, false},
		{"generic-mobile", "", "android_remote", "", false, false},
		{"terminal", "codex-tui", "codex-tui", "codex-tui", true, true},
	}
	count := 0
	for i, test := range cases {
		thread := root
		fields := map[string]string{"session_id": root, "turn_id": fmt.Sprintf("turn-%d", i), "request_kind": "turn", "context_window_id": "019a2b3c-4d5e-7f60-8a9b-0c1d2e3f4a5d"}
		if strings.HasSuffix(test.label, "-child") {
			thread = child
			fields["parent_thread_id"] = root
		}
		fields["thread_id"] = thread
		encoded, _ := json.Marshal(fields)
		client := map[string]string{}
		if test.client != "" {
			client["originator"] = test.client
		}
		if test.full {
			client["x-codex-turn-metadata"] = string(encoded)
		}
		body, _ := json.Marshal(map[string]any{"model": "gpt-5-codex", "input": test.label, "client_metadata": client, "stream": true})
		req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(string(body)))
		req.Header.Set("Authorization", "Bearer "+recordingKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Session-Id", root)
		req.Header.Set("Thread-Id", thread)
		if test.origin != "" {
			req.Header.Set("Originator", test.origin)
		}
		if test.agent != "" {
			req.Header.Set("User-Agent", test.agent+"/0.177.4 (Mac OS; arm64)")
		}
		if test.full {
			req.Header.Set("X-Codex-Turn-Metadata", string(encoded))
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		text, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || !strings.Contains(string(text), "received") {
			t.Fatal("forwarding changed", test.label)
		}
		if test.record {
			count++
		}
	}
	c := adminCookie(t, f)
	list := sessionIndex(t, f, c, count)
	if len(list.Items) != 1 || list.Items[0].Requests != count {
		t.Fatal("client switches split a session")
	}
	raw := sessionAction(t, f, c, list.Token, list.Items[0].ID, "export", 200)
	for _, test := range cases {
		if strings.Contains(raw, `"text":"`+test.label+`"`) != test.record {
			t.Errorf("incorrect capture decision for %s", test.label)
		}
	}
	check(t, raw, `"parent_thread_id":"`+root+`"`, `"thread_id":"`+child+`"`)
	if f.requests.Load() != int32(len(cases)) {
		t.Fatal("unexpected upstream request count")
	}
}

func TestSessionSkipReason(t *testing.T) {
	f := startUnified(t, autoSessions, sessionUpstream, "GUARD_SESSION_KEY=")
	codexPost(t, f, "ignored-not-listed-key", "s", `{"input":"hidden"}`)
	send(t, f, "/v1/responses", `{"input":"other-agent-hidden"}`, "Authorization", "Bearer "+recordingKey)
	codexPost(t, f, recordingKey, "s", `{"input":"accepted"}`)
	sessionIndex(t, f, adminCookie(t, f), 1)
	page := adminQuery(t, f, "")
	check(t, page, "Key 不在采集名单", "未识别为 Codex", "查看会话")
	if strings.Contains(page, "other-agent-hidden") || strings.Contains(page, "ignored-not-listed-key") {
		t.Fatal("archive diagnostic exposed private input")
	}
}
