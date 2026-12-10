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
	run("eval", fmt.Sprintf(`if(document.body.textContent.includes(%q)||document.querySelectorAll('details').length!==9||!document.body.textContent.includes(%q))throw Error('all-request view or upstream IDs missing');true`, original, cpaRequestOne))
	artifacts := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS")
	if artifacts == "" {
		t.Fatal("missing artifact directory")
	}
	run("screenshot", "--full", filepath.Join(artifacts, "mask-admin-desktop.png"))
	run("select", `select[name="refresh"]`, "0")
	run("click", `button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('select[name="refresh"]').value==='0'&&!document.querySelector('meta[http-equiv="refresh"]')`)
	run("select", `select[name="filter"]`, "masked")
	run("select", `select[name="refresh"]`, "30")
	run("click", `#guard-controls button[type="submit"]`)
	run("wait", "--fn", `document.querySelectorAll('details').length===1&&document.querySelector('meta[http-equiv="refresh"]').content==='30'`)
	run("eval", fmt.Sprintf(`if(![...document.querySelectorAll('a')].some(a=>a.pathname==='/usage/events'&&new URL(a.href).searchParams.get('request_id')===%q))throw Error('usage deep link missing');true`, cpaRequestTwo))
	run("click", "summary")
	run("click", `button[aria-label="查看完整原值"]`)
	run("wait", `button[aria-label="隐藏完整原值"]`)
	run("eval", fmt.Sprintf(`if(!document.body.textContent.includes(%q)||!document.querySelector('button[aria-label="隐藏完整原值"]')||document.querySelector('meta[http-equiv="refresh"]'))throw Error('original not revealed');true`, original))
	run("screenshot", "--full", filepath.Join(artifacts, "mask-admin-revealed.png"))
	run("click", `button[aria-label="隐藏完整原值"]`)
	run("wait", "--fn", `document.querySelector('meta[http-equiv="refresh"]')!==null`)
	run("click", "summary")
	run("wait", `button[aria-label="查看完整原值"]`)
	run("eval", fmt.Sprintf(`if(document.body.textContent.includes(%q)||!document.querySelector('meta[http-equiv="refresh"]'))throw Error('original not hidden');true`, original))
	run("set", "viewport", "390", "844")
	run("eval", `if(document.body.scrollWidth>innerWidth)throw Error('mobile page overflow');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "mask-admin-mobile.png"))
	if calls.Load() != 10 {
		t.Fatal("administrator actions changed upstream delivery count", calls.Load())
	}
}
