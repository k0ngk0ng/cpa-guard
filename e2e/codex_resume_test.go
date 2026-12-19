package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
)

const firstQuestion = "guard-origin-user-A731"
const firstReply = "guard-origin-answer-B952"
const nextQuestion = "guard-continue-user-C184"
const nextReply = "guard-continue-answer-D291"
const reopenQuestion = "guard-reopen-user-E530"

type codexClient struct {
	cli, home, dir string
	env            []string
}

func isolatedCodex(t *testing.T, cli, address string) codexClient {
	t.Helper()
	base, err := os.MkdirTemp("", "cx")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	home, dir := filepath.Join(base, ".codex"), filepath.Join(base, "project")
	for _, path := range []string{home, dir, filepath.Join(base, "tmp")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	config := fmt.Sprintf(`model = "gpt-5.4"
model_provider = "fixture"
check_for_update_on_startup = false
cli_auth_credentials_store = "file"
sandbox_mode = "read-only"
[analytics]
enabled = false
[model_providers.fixture]
name = "Local fixture"
base_url = %q
env_key = "GUARD_FIXTURE_KEY"
wire_api = "responses"
request_max_retries = 0
stream_max_retries = 0
[projects.%q]
trust_level = "trusted"
`, address+"/v1", dir)
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + base, "CODEX_HOME=" + home,
		"XDG_CONFIG_HOME=" + base, "XDG_CACHE_HOME=" + base, "TMPDIR=" + filepath.Join(base, "tmp"),
		"LANG=en_US.UTF-8", "TERM=xterm-256color", "NO_PROXY=localhost,127.0.0.1",
		"HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1",
		"GUARD_FIXTURE_KEY=" + recordingKey,
	}
	return codexClient{cli, home, dir, env}
}

func (c codexClient) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, c.cli, args...)
	cmd.Dir = c.dir
	cmd.Env = c.env
	return cmd
}

func (c codexClient) run(t *testing.T, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	out, err := c.command(ctx, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("codex %v %v\n%.2400s", args, err, out)
	}
	return string(out)
}

func codexFixture(t *testing.T) (*fixture, chan string) {
	t.Helper()
	requests := make(chan string, 12)
	f := startUnified(t, autoSessions, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Method != "POST" {
			http.NotFound(w, r)
			return
		}
		body := received(r)
		select {
		case requests <- body:
		default:
			t.Error("unexpected extra model calls")
		}
		answer := firstReply
		if strings.Contains(body, nextQuestion) {
			answer = nextReply
		}
		msg := map[string]any{"type": "message", "id": fmt.Sprintf("msg_local_%d", len(body)), "role": "assistant", "status": "completed", "phase": "final_answer", "content": []map[string]string{{"type": "output_text", "text": answer}}}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, e := range []any{
			map[string]any{"type": "response.created", "response": map[string]any{"id": "resp_" + answer, "status": "in_progress", "output": []any{}}},
			map[string]any{"type": "response.output_item.done", "output_index": 0, "item": msg},
			map[string]any{"type": "response.completed", "response": map[string]any{"id": "resp_" + answer, "status": "completed", "output": []any{msg}, "usage": map[string]int{"input_tokens": 80, "output_tokens": 5, "total_tokens": 85}}},
		} {
			b, _ := json.Marshal(e)
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
	}, "GUARD_SESSION_KEY=")
	return f, requests
}

func downloadBranch(t *testing.T, f *fixture, requestID string) (string, []byte) {
	t.Helper()
	cookie := adminCookie(t, f)
	list := sessionIndex(t, f, cookie, 1)
	id := list.Items[0].ID
	if requestID == "" {
		var page struct {
			History []struct {
				Request string `json:"request_id"`
			}
		}
		if json.Unmarshal([]byte(sessionAction(t, f, cookie, list.Token, id, "detail", 200)), &page) != nil || len(page.History) != 1 {
			t.Fatal("missing archived request")
		}
		requestID = page.History[0].Request
	}
	body, _ := json.Marshal(map[string]string{"action": "rollout", "id": id, "request": requestID, "provider": "fixture"})
	res := guardRequest(t, f, "POST", "sessions", string(body), cookie, http.Header{"X-Guard-Csrf": {list.Token}})
	defer res.Body.Close()
	file, err := io.ReadAll(res.Body)
	if res.StatusCode != 200 || err != nil {
		t.Fatal(res.StatusCode, err)
	}
	_, params, err := mime.ParseMediaType(res.Header.Get("Content-Disposition"))
	if err != nil {
		t.Fatal(err)
	}
	return params["filename"], file
}

var rolloutFile = regexp.MustCompile(`^rollout-(\d{4})-(\d\d)-(\d\d)T\d\d-\d\d-\d\d-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.jsonl$`)

func (c codexClient) install(t *testing.T, name string, file []byte) string {
	t.Helper()
	match := rolloutFile.FindStringSubmatch(name)
	if match == nil {
		t.Fatalf("Codex cannot discover the downloaded filename %q", name)
	}
	dir := filepath.Join(c.home, "sessions", match[1], match[2], match[3])
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), file, 0600); err != nil {
		t.Fatal(err)
	}
	return match[4]
}

func expectHistory(t *testing.T, requests chan string, markers ...string) {
	t.Helper()
	select {
	case body := <-requests:
		var req struct{ Input json.RawMessage }
		if json.Unmarshal([]byte(body), &req) != nil {
			t.Fatal("bad Responses request")
		}
		last := -1
		for _, marker := range markers {
			i := bytes.Index(req.Input, []byte(marker))
			if i <= last || bytes.Count(req.Input, []byte(marker)) != 1 {
				t.Fatalf("history item %s missing, out of order or repeated", marker)
			}
			last = i
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no request sent to the local provider")
	}
}

func TestCodexResumeFromGuard(t *testing.T) {
	cli := os.Getenv("CPA_GUARD_TEST_CODEX")
	if cli == "" {
		t.Skip("make test-codex-resume runs a real Codex CLI")
	}
	f, requests := codexFixture(t)
	src := isolatedCodex(t, cli, f.url)
	t.Log(strings.TrimSpace(src.run(t, "--version")))
	first := src.run(t, "exec", "--skip-git-repo-check", "--json", firstQuestion)
	if !strings.Contains(first, firstReply) {
		t.Fatal("missing initial response", first)
	}
	expectHistory(t, requests, firstQuestion)
	name, raw := downloadBranch(t, f, "")
	if !bytes.Contains(raw, []byte(firstQuestion)) || !bytes.Contains(raw, []byte(firstReply)) {
		t.Fatal("missing source messages")
	}
	dst := isolatedCodex(t, cli, f.url)
	id := dst.install(t, name, raw)
	if strings.Contains(first, id) {
		t.Fatal("restoring over the original UUID risks overwriting an existing local session")
	}
	output := dst.run(t, "exec", "resume", "--skip-git-repo-check", "--json", id, nextQuestion)
	if !strings.Contains(output, id) || !strings.Contains(output, nextReply) {
		t.Fatalf("different thread or no response: %.2000s", output)
	}
	expectHistory(t, requests, firstQuestion, firstReply, nextQuestion)
	t.Log("codex exec resume restored the original user input, response and follow-up on", name)
	again := dst.run(t, "exec", "resume", "--skip-git-repo-check", "--json", id, reopenQuestion)
	if !strings.Contains(again, id) || !strings.Contains(again, nextReply) {
		t.Fatal("reopening the restored thread failed")
	}
	expectHistory(t, requests, firstQuestion, firstReply, nextQuestion, nextReply, reopenQuestion)
	t.Log("reopening the imported thread preserved both completed turns")
	src.install(t, name, raw)
	existing := src.run(t, "exec", "resume", "--skip-git-repo-check", "--json", id, nextQuestion)
	if !strings.Contains(existing, id) || !strings.Contains(existing, nextReply) {
		t.Fatal("existing local history blocked import")
	}
	expectHistory(t, requests, firstQuestion, firstReply, nextQuestion)
	t.Log("import into an initialized Codex home kept a separate thread")
	interactive := isolatedCodex(t, cli, f.url)
	interactive.install(t, name, raw)
	interactive.resume(t, id, requests)
}

func (c codexClient) resume(t *testing.T, id string, requests chan string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()
	cmd := c.command(ctx, "resume", id)
	term, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 50, Cols: 150})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { term.Close(); cancel(); cmd.Wait() }()
	stream := make(chan string, 64)
	go func() {
		defer close(stream)
		buf := make([]byte, 8192)
		for {
			n, err := term.Read(buf)
			if n > 0 {
				select {
				case stream <- string(buf[:n]):
				case <-ctx.Done():
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var screen strings.Builder
	typed, sent := false, false
	clean := regexp.MustCompile("\x1b\\[[0-9;:?>=]*[ -/]*[@-~]")
	for part := range stream {
		if strings.Contains(part, "\x1b[6n") {
			io.WriteString(term, "\x1b[1;1R")
		}
		if strings.Contains(part, "\x1b]11;?") {
			io.WriteString(term, "\x1b]11;rgb:0000/0000/0000\x1b\\")
		}
		if strings.Contains(part, "\x1b]10;?") {
			io.WriteString(term, "\x1b]10;rgb:ffff/ffff/ffff\x1b\\")
		}
		screen.WriteString(clean.ReplaceAllString(part, ""))
		visible := screen.String()
		if !typed && strings.Contains(visible, firstQuestion) && strings.Contains(visible, firstReply) {
			t.Log("codex resume displayed both the previous question and answer")
			if _, err := io.WriteString(term, "\x1b[200~"+nextQuestion+"\x1b[201~"); err != nil {
				t.Fatal(err)
			}
			typed = true
		}
		if typed && !sent && strings.Contains(visible, nextQuestion) {
			if _, err := io.WriteString(term, "\r"); err != nil {
				t.Fatal(err)
			}
			sent = true
		}
		if sent && strings.Contains(visible, nextReply) {
			expectHistory(t, requests, firstQuestion, firstReply, nextQuestion)
			t.Log("codex resume continued with the expected context and displayed the new response")
			return
		}
	}
	visible := screen.String()
	t.Fatalf("interactive resume did not finish, sent=%t, last output: %q", sent, visible[max(0, len(visible)-1700):])
}
