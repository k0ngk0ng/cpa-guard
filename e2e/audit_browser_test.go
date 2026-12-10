package e2e

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAuditBrowserRevealAndCPACorrelation(t *testing.T) {
	cli := os.Getenv("CPA_GUARD_TEST_BROWSER")
	if cli == "" {
		t.Skip("make test-admin-ui enables the browser")
	}
	const original = "REVEAL-ORIGINAL-TEST-94531"
	var calls atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/up/favicon.ico" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		wire := received(r)
		if calls.Add(1) == 1 {
			w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
			w.WriteHeader(503)
			return
		}
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestTwo))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, wire)
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	config["policy"] = map[string]any{"words": []string{original}}
	saveSettings(t, f, config)
	if n, out := ask(t, f, original, "browser-test-key"); n != 200 || !strings.Contains(out, original) {
		t.Fatal("browser fixture did not complete masking", n)
	}
	for range 8 {
		if n, _ := ask(t, f, "ordinary browser request", "browser-test-key"); n != 200 {
			t.Fatal(n)
		}
	}
	directory := filepath.Dir(f.configPath)
	configPath := filepath.Join(directory, "browser.json")
	if err := os.WriteFile(configPath, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	identity, err := exec.Command(cli, "session", "id", "--scope", "worktree", "--prefix", "mask-admin-e2e").Output()
	if err != nil {
		t.Fatal(err)
	}
	session := strings.TrimSpace(string(identity))
	base := []string{"--session", session}
	t.Cleanup(func() { exec.Command(cli, append(base, "close")...).Run() })
	run := func(arguments ...string) {
		t.Helper()
		command := exec.Command(cli, append(append([]string(nil), base...), arguments...)...)
		if output, err := command.CombinedOutput(); err != nil {
			snapshot, _ := exec.Command(cli, append(append([]string(nil), base...), "snapshot")...).CombinedOutput()
			t.Fatalf("browser command failed: %v %s %s", arguments, output, snapshot)
		}
	}
	run("--config", configPath, "--profile", filepath.Join(directory, "browser-profile"), "--download-path", filepath.Join(directory, "downloads"), "--no-webmcp", "--args", "--disable-gpu", "open", f.url+"/healthz")
	run("set", "credentials", "admin", "admin-test-password")
	run("open", f.url+"/guard/")
	run("set", "viewport", "1280", "900")
	run("eval", fmt.Sprintf(`if(document.body.textContent.includes(%q)||document.querySelectorAll('#guard-rows>tr[data-request-id]').length!==9)throw Error('all-request table missing');true`, original))
	artifacts := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS")
	if artifacts == "" {
		t.Fatal("missing artifact directory")
	}
	run("screenshot", "--full", filepath.Join(artifacts, "guard-table-desktop.png"))
	run("select", `select[name="refresh"]`, "0")
	run("click", `#guard-controls button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false'&&document.querySelector('main').dataset.refresh==='0'`)
	run("select", `select[name="filter"]`, "masked")
	run("wait", "--fn", `document.querySelectorAll('#guard-rows>tr[data-request-id]').length===1`)
	run("select", `select[name="refresh"]`, "5")
	run("click", `button[data-open]`)
	run("wait", `#request-modal[open]`)
	run("eval", `window.guardModal=document.querySelector('#request-modal');window.guardDocument=document;true`)
	if n, _ := ask(t, f, original, "browser-test-key"); n != 200 {
		t.Fatal(n)
	}
	run("wait", "--fn", `document.querySelectorAll('#guard-rows>tr[data-request-id]').length===2`)
	run("eval", `if(document!==window.guardDocument||document.querySelector('#request-modal')!==window.guardModal||!window.guardModal.open)throw Error('automatic refresh closed or replaced the detail dialog');true`)
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false'`)
	run("eval", fmt.Sprintf(`if(!window.guardModal.open||![...document.querySelectorAll('#request-details a')].some(a=>new URL(a.href).searchParams.get('request_id')===%q))throw Error('manual refresh lost dialog or usage link');true`, cpaRequestOne))
	run("click", `#request-details button[aria-label="查看完整原值"]`)
	run("wait", `#request-details button[aria-label="隐藏完整原值"]`)
	run("eval", fmt.Sprintf(`if(!document.querySelector('#request-details').textContent.includes(%q)||document.querySelector('main').dataset.guardPaused!=='true')throw Error('reveal or refresh pause failed');true`, original))
	run("screenshot", "--full", filepath.Join(artifacts, "guard-detail-revealed.png"))
	run("click", `#request-details button[aria-label="隐藏完整原值"]`)
	run("eval", fmt.Sprintf(`if(document.querySelector('#request-details').textContent.includes(%q)||!window.guardModal.open||document.querySelector('main').dataset.guardPaused!=='false')throw Error('hide did not restore live dialog');true`, original))
	run("set", "viewport", "390", "844")
	run("eval", `if(document.body.scrollWidth>innerWidth)throw Error('mobile overflow');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-detail-mobile.png"))
	run("click", `button[data-close="request-modal"]`)
	run("click", `button[data-view="keys"]`)
	run("wait", `#key-rows button[data-edit-key]`)
	run("click", `#key-rows button[data-edit-key]`)
	run("wait", `#key-modal[open]`)
	run("fill", `#key-form input[name="rpm"]`, "120")
	run("fill", `#key-form input[name="concurrency"]`, "2")
	run("fill", `#key-form input[name="label"]`, "browser key")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows').textContent.includes('browser key')`)
	run("set", "viewport", "1280", "900")
	run("screenshot", "--full", filepath.Join(artifacts, "guard-key-controls.png"))
	run("click", `#key-rows button[data-edit-key]`)
	run("select", `#key-form select[name="enabled"]`, "false")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows').textContent.includes('禁用')`)
	if n, _ := ask(t, f, "hello", "browser-test-key"); n != 403 {
		t.Fatal("browser disable did not enforce policy", n)
	}
	run("click", `#key-rows button[data-edit-key]`)
	run("select", `#key-form select[name="enabled"]`, "true")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&!document.querySelector('#key-rows').textContent.includes('禁用')`)
	if calls.Load() != 11 {
		t.Fatal("admin actions changed upstream delivery count", calls.Load())
	}
}
