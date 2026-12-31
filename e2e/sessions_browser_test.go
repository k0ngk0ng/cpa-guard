package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAuditBrowserSessions(t *testing.T) {
	cli := os.Getenv("CPA_GUARD_TEST_BROWSER")
	if cli == "" {
		t.Skip("make test-admin-ui enables the browser")
	}
	f := maskedSession(t)
	dir := filepath.Dir(f.configPath)
	sessionName, err := exec.Command(cli, "session", "id", "--scope", "worktree", "--prefix", "guard-session-e2e").Output()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"--session", strings.TrimSpace(string(sessionName))}
	run := func(cmd ...string) {
		t.Helper()
		if out, err := exec.Command(cli, append(args, cmd...)...).CombinedOutput(); err != nil {
			snapshot, _ := exec.Command(cli, append(args, "snapshot")...).CombinedOutput()
			t.Fatalf("%s: %s %v\n%s", cmd[0], out, err, snapshot)
		}
	}
	t.Cleanup(func() { exec.Command(cli, append(args, "close")...).Run() })
	artifacts := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS")
	run("--profile", filepath.Join(dir, "profile"), "--download-path", filepath.Join(dir, "downloads"), "--no-webmcp", "--args", "--disable-gpu", "open", f.url+"/healthz")
	run("open", f.url+"/guard/")
	run("wait", "#password")
	run("fill", "#password", "admin-test-password")
	run("click", `form[action="/guard/login"] button`)
	run("wait", "#guard-rows")
	for _, width := range []string{"1280", "390", "320"} {
		run("set", "viewport", width, "900")
		run("eval", `window.refreshButton=document.querySelector("#view-refresh");window.refreshBox=window.refreshButton.getBoundingClientRect();true`)
		for _, view := range []string{"keys", "sessions", "requests"} {
			run("click", `[data-view="`+view+`"]`)
			run("eval", `{
				const button=document.querySelector("#view-refresh");
				const box=button.getBoundingClientRect();
				if(button!==window.refreshButton || !button.checkVisibility() || Math.abs(box.left-window.refreshBox.left)>1 || Math.abs(box.top-window.refreshBox.top)>1 || document.body.scrollWidth>innerWidth)throw Error("refresh moved or overflowed");
			}true`)
		}
	}
	run("set", "viewport", "1280", "900")
	run("click", `[data-view="sessions"]`)
	run("wait", "#session-rows button")
	run("eval", `window.oldRow=document.querySelector("#session-rows button");true`)
	run("click", "#view-refresh")
	run("wait", "--fn", `!window.oldRow.isConnected && document.querySelector("#session-rows button")!==null`)
	checkTime := func(selector string) {
		t.Helper()
		run("wait", selector)
		run("eval", fmt.Sprintf(`{const node=document.querySelector(%q);const local=new Date(Date.parse(node.dateTime)+28800000).toISOString().slice(0,19).replace("T"," ");if(node.textContent.trim()!==local)throw Error("wrong session time "+node.textContent+" expected "+local);}true`, selector))
	}
	checkTime("#session-rows time")
	run("screenshot", filepath.Join(artifacts, "guard-sessions.png"))
	run("click", "#session-rows button")
	run("wait", "#session-history article")
	run("eval", `window.oldEntry=document.querySelector("#session-history article");window.oldSession=document.querySelector("#session-title").textContent;true`)
	run("click", "#view-refresh")
	run("wait", "--fn", `!window.oldEntry.isConnected && document.querySelector("#session-history article")!==null && document.querySelector("#session-title").textContent===window.oldSession`)
	checkTime("#session-history article time")
	run("eval", `if (!document.querySelector("#session-history").innerText.includes("Thread main-thread") || !document.querySelector("#session-history").innerText.includes("Turn turn-1")) throw Error("missing Thread/Turn labels");true`)
	run("eval", `if(document.body.textContent.includes("夜莺计划"))throw Error("revealed by default");true`)
	run("eval", `if(document.querySelectorAll("#session-history article").length!==2||document.querySelector("#session-history .session-message")||[...document.querySelectorAll("#session-history article")].some(x=>x.getBoundingClientRect().height>55))throw Error("expected a compact row for each request");true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-session-history.png"))
	run("click", "#session-history article:last-child [data-entry]")
	run("wait", "#session-entry[open]")
	checkTime("#session-entry time")
	run("wait", "--fn", `document.querySelector("#session-entry").innerText.includes("已检查夜莺计划")`)
	run("eval", `if (document.querySelector("#session-entry").textContent.includes("read_file")||!document.querySelector("#session-entry").textContent.includes("已存历史输入 2 项"))throw Error("request boundary or prefix details incorrect");true`)
	run("screenshot", filepath.Join(artifacts, "guard-session-entry.png"))
	run("click", "#session-reveal")
	run("wait", "--fn", `!document.querySelector("#session-reveal").disabled&&!document.body.textContent.includes("夜莺计划")`)
	run("click", `button[data-close="session-entry"]`)
	run("wait", "--fn", `!document.querySelector("#session-entry").open`)
	run("set", "viewport", "390", "844")
	run("eval", `if(document.body.scrollWidth>innerWidth||[...document.querySelectorAll("#session-history article")].some(x=>x.getBoundingClientRect().height>55))throw Error("mobile row overflow");true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-session-mobile.png"))
	run("click", "#session-history [data-entry]")
	run("wait", "#session-entry[open] #session-reveal:enabled")
	run("click", "#session-entry [data-session-request]")
	run("wait", "#request-modal[open]")
	run("wait", "--fn", `document.querySelector("#request-details").innerText.includes("脱敏完成")`)
	run("click", `button[data-close="request-modal"]`)
	run("click", `button[data-close="session-entry"]`)
	run("wait", "--fn", `!document.body.textContent.includes("夜莺计划")`)
	run("click", `[data-view="requests"]`)
	run("click", "#guard-rows button[data-open]")
	run("wait", "#request-details [data-session]")
	run("click", "#request-details [data-session]")
	run("wait", "#session-history article")
	run("click", "#session-resume")
	run("wait", "#session-confirm[open]")
	run("wait", "#session-provider")
	run("fill", "#session-provider", "fixture")
	run("screenshot", filepath.Join(artifacts, "guard-session-provider.png"))
	branch := filepath.Join(dir, "branch.jsonl")
	run("download", "#session-confirm .primary-action", branch)
	run("wait", "#session-restore[open]")
	data, err := os.ReadFile(branch)
	if err != nil {
		t.Fatal(err)
	}
	var header struct {
		Payload struct {
			ID        string
			Timestamp time.Time
		}
	}
	if err := json.Unmarshal(bytes.Split(data, []byte("\n"))[0], &header); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte(`"model_provider":"fixture"`)) || len(header.Payload.ID) != 36 || !bytes.Contains(data, []byte("已检查夜莺计划")) {
		t.Fatal("browser did not download the selected branch")
	}
	run("eval", fmt.Sprintf(`if (!document.querySelector("#session-restore").innerText.includes(%q)||!document.querySelector("#session-restore").innerText.includes(%q))throw Error('wrong import path or resume command');true`, "~/.codex/sessions/"+header.Payload.Timestamp.UTC().Format("2006/01/02")+"/", "codex resume "+header.Payload.ID))
	name := "rollout-" + header.Payload.Timestamp.UTC().Format("2006-01-02T15-04-05") + "-" + header.Payload.ID + ".jsonl"
	run("eval", fmt.Sprintf(`if(document.querySelector("#session-filename").textContent!==%q)throw Error("wrong filename");true`, name))
	if cli := os.Getenv("CPA_GUARD_TEST_CODEX"); cli != "" {
		provider, requests := codexFixture(t)
		dst := isolatedCodex(t, cli, provider.url)
		id := dst.install(t, name, data)
		out := dst.run(t, "exec", "resume", "--skip-git-repo-check", "--json", id, nextQuestion)
		if !strings.Contains(out, id) || !strings.Contains(out, nextReply) {
			t.Fatal("did not resume browser export", out)
		}
		expectHistory(t, requests, `"检查夜莺计划"`, `"read_file"`, `"login.go"`, `"已检查夜莺计划"`, nextQuestion)
		t.Log("browser download restored original unmasked user message, function call, result and assistant response on", name)
		if err := os.WriteFile(filepath.Join(artifacts, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	run("screenshot", filepath.Join(artifacts, "guard-session-restore.png"))
	run("click", `button[data-close="session-restore"]`)
	run("click", "#session-history [data-rollout]")
	run("wait", "#session-confirm[open]")
	run("eval", `if(document.querySelector("#session-provider").value!=="fixture"||!document.querySelector("#session-confirm").innerText.includes("不含后续"))throw Error("missing provider default or export range");true`)
	earlier := filepath.Join(dir, "earlier.jsonl")
	run("download", "#session-confirm .primary-action", earlier)
	run("wait", "#session-restore[open]")
	prior, err := os.ReadFile(earlier)
	if err != nil || !bytes.Contains(prior, []byte("检查夜莺计划")) || bytes.Contains(prior, []byte("已检查夜莺计划")) || bytes.Contains(prior, []byte(header.Payload.ID)) {
		t.Fatal("earlier branch contains later history or reused the session ID", err)
	}
	run("click", `button[data-close="session-restore"]`)
	run("click", "#session-export")
	run("wait", "#session-confirm[open]")
	export := filepath.Join(dir, "export.jsonl")
	run("download", "#session-confirm .primary-action", export)
	raw, err := os.ReadFile(export)
	if err != nil || !strings.Contains(string(raw), "已检查夜莺计划") || strings.Contains(string(raw), recordingKey) {
		t.Fatal("invalid session download", err)
	}
	run("click", "#session-delete")
	run("click", `#session-confirm button[value="cancel"]`)
	run("wait", "#session-history article")
	run("click", "#session-delete")
	run("wait", "#session-confirm[open]")
	run("click", "#session-confirm .primary-action")
	run("wait", "--text", "暂无 Codex 会话")
}
