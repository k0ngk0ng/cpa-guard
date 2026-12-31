package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func openGuardBrowser(t *testing.T, cli string, f *fixture) (func(...string), string) {
	t.Helper()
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
	artifacts := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS")
	if artifacts == "" {
		t.Fatal("missing artifact directory")
	}
	run("open", f.url+"/guard/")
	run("wait", `input[name="password"]`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-login.png"))
	run("fill", `input[name="password"]`, "admin-test-password")
	run("click", `form[action="/guard/login"] button`)
	run("wait", "#guard-rows")
	run("set", "viewport", "1280", "900")
	return run, artifacts
}

func TestAuditBrowserKeyRefresh(t *testing.T) {
	cli := os.Getenv("CPA_GUARD_TEST_BROWSER")
	if cli == "" {
		t.Skip("make test-admin-ui enables the browser")
	}
	const key = "browser-refresh-key"
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		webSocketEcho(t, w, r, nil)
	})
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": key, "concurrency": 2}, csrf); n != 200 {
		t.Fatal(n)
	}
	run, artifacts := openGuardBrowser(t, cli, f)
	run("select", `select[name="refresh"]`, "0")
	run("click", `[data-view="keys"]`)
	run("wait", "#key-rows [data-edit-key]")
	active := func(want int) {
		t.Helper()
		run("wait", "--timeout", "7500", "--fn", fmt.Sprintf(`document.querySelector('#key-rows td[data-label="当前并发"]')?.textContent==='%d'`, want))
	}
	open := func() func() {
		t.Helper()
		conn, reader, res := openWebSocket(t, f, "/v1/responses", key, nil, nil)
		requireWebSocketUpgrade(t, res, 1)
		readWebSocketFrame(t, reader)
		return func() { conn.Close() }
	}
	active(0)
	closeFirst := open()
	active(1)
	run("eval", `if(document.querySelector("#guard-stats dd").textContent!=="1"||!document.querySelector("#key-updated").dateTime)throw Error("stale request count or refresh time");true`)
	run("screenshot", filepath.Join(artifacts, "guard-concurrency-live.png"))
	run("click", "#key-rows [data-edit-key]")
	run("fill", "#key-form input[name=label]", "未保存的修改")
	closeFirst()
	active(0)
	run("eval", `if(!document.querySelector('#key-modal').open || document.querySelector('#key-form input[name=label]').value!=='未保存的修改')throw Error('refresh discarded draft');true`)
	run("click", `button[data-close="key-modal"]`)
	run("select", "#key-refresh-interval", "0")
	closeSecond := open()
	run("click", "#view-refresh")
	active(1)
	run("eval", `if(document.querySelector("#guard-stats dd").textContent!=="2")throw Error("manual refresh left stale request count");true`)
	run("set", "viewport", "390", "844")
	run("screenshot", filepath.Join(artifacts, "guard-concurrency-mobile.png"))
	closeSecond()
	run("select", "#key-refresh-interval", "60")
	run("eval", `document.dispatchEvent(new Event('visibilitychange'));true`)
	active(0)
	run("click", `[data-view="requests"]`)
	run("eval", `if(document.querySelector('select[name=refresh]').value!=='0')throw Error('request interval changed');true`)
	run("click", `[data-view="keys"]`)
	run("eval", `if(document.querySelector('#key-refresh-interval').value!=='60'||document.body.scrollWidth>innerWidth)throw Error('lost key interval or overflow');true`)
	if f.requests.Load() != 2 {
		t.Fatal("refresh reached the upstream", f.requests.Load())
	}
}

func TestAuditBrowserRevealAndCPACorrelation(t *testing.T) {
	cli := os.Getenv("CPA_GUARD_TEST_BROWSER")
	if cli == "" {
		t.Skip("make test-admin-ui enables the browser")
	}
	const original = "REVEAL-ORIGINAL-TEST-94531"
	var calls atomic.Int32
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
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
		if strings.Contains(wire, "browser-cancel") {
			time.Sleep(250 * time.Millisecond)
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"delta\":\"hello\"}\n\n")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(wire, "browser-metered") {
			fmt.Fprint(w, `{"usage":{"total_tokens":12}}`)
			return
		}
		fmt.Fprint(w, wire)
	}, true, "[models.\"team/gpt-test-v2\"]\nallow_keys=[]\n")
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
	run, artifacts := openGuardBrowser(t, cli, f)
	checkVersion := func() {
		t.Helper()
		run("eval", `{const version=document.querySelector('header #guard-version');if(!version?.innerText.trim()||!version.checkVisibility()||version.getBoundingClientRect().right>innerWidth||document.body.scrollWidth>innerWidth)throw Error('dashboard version missing or overflowing');}true`)
	}
	checkTimeline := func() {
		t.Helper()
		run("eval", `{
			const steps = [...document.querySelectorAll("#request-details .steps li")];
			if (steps.length < 2) throw Error("missing timeline");
			const first = steps[0].querySelector(".track").getBoundingClientRect();
			for (const step of steps) {
				const track = step.querySelector(".track");
				const bounds = track.getBoundingClientRect();
				const dot = track.querySelector(".point").getBoundingClientRect();
				const percent = parseFloat(track.style.getPropertyValue("--at"));
				const x = first.left + first.width * percent / 100;
				if (!Number.isFinite(x) || !dot.width || first.width < 140 || Math.abs(bounds.left-first.left)>1 || Math.abs(bounds.width-first.width)>1 || Math.abs(dot.left+dot.width/2-x)>1) throw Error("event position does not match timeline scale");
				if (step.querySelector("strong").getBoundingClientRect().right > step.querySelector("time").getBoundingClientRect().left || step.scrollWidth>step.clientWidth) throw Error("timeline labels overlap or overflow");
			}
		}true`)
	}
	checkVersion()
	run("eval", fmt.Sprintf(`if(document.body.textContent.includes(%q)||document.querySelectorAll('#guard-rows>tr[data-request-id]').length!==9)throw Error('all-request table missing');true`, original))
	run("screenshot", "--full", filepath.Join(artifacts, "guard-table-desktop.png"))
	run("select", `select[name="refresh"]`, "0")
	run("click", `#guard-controls button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false'&&document.querySelector('main').dataset.refresh==='0'`)
	run("select", `select[name="filter"]`, "masked")
	run("wait", "--fn", `document.querySelectorAll('#guard-rows>tr[data-request-id]').length===1`)
	run("select", `select[name="refresh"]`, "5")
	run("click", `button[data-open]`)
	run("wait", `#request-modal[open]`)
	checkTimeline()
	run("eval", `if(!document.querySelector('#request-details').innerText.includes('等待响应头')||!document.querySelector('#guard-rows').innerText.includes('秒')||document.querySelector('#request-details').innerText.includes(' ms'))throw Error('timings missing');true`)
	run("eval", `window.guardModal=document.querySelector('#request-modal');window.guardDocument=document;true`)
	if n, _ := ask(t, f, original, "browser-test-key"); n != 200 {
		t.Fatal(n)
	}
	run("wait", "--fn", `document.querySelectorAll('#guard-rows>tr[data-request-id]').length===2`)
	run("eval", `if(document!==window.guardDocument||document.querySelector('#request-modal')!==window.guardModal||!window.guardModal.open)throw Error('automatic refresh closed or replaced the detail dialog');true`)
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false'`)
	run("eval", fmt.Sprintf(`if(!window.guardModal.open||![...document.querySelectorAll('#request-details a')].some(a=>new URL(a.href).searchParams.get('request_id')===%q))throw Error('manual refresh lost dialog or usage link');true`, cpaRequestOne))
	run("screenshot", filepath.Join(artifacts, "guard-timeline.png"))
	run("click", `#request-details button[aria-label="查看完整原值"]`)
	run("wait", `#request-details button[aria-label="隐藏完整原值"]`)
	run("eval", fmt.Sprintf(`if(!document.querySelector('#request-details').textContent.includes(%q)||document.querySelector('main').dataset.guardPaused!=='true')throw Error('reveal or refresh pause failed');true`, original))
	run("screenshot", "--full", filepath.Join(artifacts, "guard-detail-revealed.png"))
	run("click", `#request-details button[aria-label="隐藏完整原值"]`)
	run("eval", fmt.Sprintf(`if(document.querySelector('#request-details').textContent.includes(%q)||!window.guardModal.open||document.querySelector('main').dataset.guardPaused!=='false')throw Error('hide did not restore live dialog');true`, original))
	run("set", "viewport", "390", "844")
	checkTimeline()
	run("eval", `if(document.body.scrollWidth>innerWidth||window.guardModal.scrollWidth>window.guardModal.clientWidth)throw Error('mobile overflow');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-detail-mobile.png"))
	run("click", `button[data-close="request-modal"]`)
	run("click", `button[data-view="keys"]`)
	checkVersion()
	run("wait", `#key-rows button[data-edit-key]`)
	run("click", "#manage-plans")
	run("wait", "#plan-modal[open]")
	run("fill", "#plan-form input[name=name]", "开发组订阅")
	run("fill", "#plan-form input[name=weeklyTokenQuota]", "160M")
	run("fill", "#plan-form input[name=tokenQuota]", "1B")
	run("eval", `{const rates=[...document.querySelectorAll("#plan-rates input[data-rate]")].map(i=>Number(i.value));if(![1,20,80].every(n=>rates.includes(n)))throw Error("missing default prices");}true`)
	checkCapacity := func(want string) {
		t.Helper()
		run("eval", fmt.Sprintf(`{const values=Array.from(document.querySelectorAll("#plan-rates output")).slice(0,3).map(node=>node.value).join("|");if(values!==%q)throw Error("wrong token capacity "+values);}true`, want))
	}
	checkCapacity("160,000,000|8,000,000|2,000,000")
	run("fill", "#plan-form input[name=tokenQuota]", "80,000,000")
	checkCapacity("80,000,000|4,000,000|1,000,000")
	run("fill", "#plan-form input[name=tokenQuota]", "1B")
	run("click", "#add-rate")
	run("fill", "#plan-rates [data-rate-row]:last-child input[data-model]", "team/custom")
	run("fill", "#plan-rates [data-rate-row]:last-child input[data-rate]", "5")
	run("eval", `{const f=document.querySelector("#plan-form");if(f.elements.weeklyTokenQuota.value!=="160,000,000"||f.elements.tokenQuota.value!=="1,000,000,000"||!document.querySelector("#plan-preview").innerText.includes("160,000,000"))throw Error("missing grouped amounts");}true`)
	run("screenshot", filepath.Join(artifacts, "guard-credit-plan.png"))
	run("set", "viewport", "390", "844")
	run("eval", `{const d=document.querySelector("#plan-modal");if(d.scrollWidth>d.clientWidth)throw Error("plan overflow");}true`)
	run("screenshot", filepath.Join(artifacts, "guard-credit-plan-mobile.png"))
	run("click", "#plan-form button[type=submit]")
	run("wait", "--fn", `!document.querySelector("#plan-modal").open`)
	run("set", "viewport", "1280", "900")
	run("click", "#key-rows button[data-edit-key]")
	run("eval", `{const s=document.querySelector("#key-form select[name=planId]");s.value=[...s.options].find(o=>o.text==="开发组订阅").value;s.dispatchEvent(new Event("change"));}true`)
	run("click", "#key-form button[type=submit]")
	run("wait", "--fn", `!document.querySelector("#key-modal").open&&document.querySelector("#key-rows").innerText.includes("开发组订阅")`)
	run("click", "#manage-plans")
	run("wait", "#plan-modal[open]")
	run("eval", `{const f=document.querySelector("#plan-form");if(!f.innerText.includes("1 个 Key")||!Array.from(f.querySelectorAll("[data-model]")).some(i=>i.value==="team/custom"))throw Error("lost plan assignments or prices");}true`)
	run("screenshot", filepath.Join(artifacts, "guard-credit-plan-used.png"))
	run("fill", "#plan-form input[name=tokenQuota]", "9223372036854775808")
	run("click", "#plan-form button[type=submit]")
	run("eval", `if(!document.querySelector("#plan-modal").open||document.querySelector("#plan-form input[name=tokenQuota]").validity.valid)throw Error("accepted overflow");true`)
	run("fill", "#plan-form input[name=tokenQuota]", "9007199254740993")
	run("click", "#plan-form button[type=submit]")
	run("wait", "--fn", `!document.querySelector("#plan-modal").open && document.querySelector("#key-rows").innerText.includes("9,007,199,254,740,993")`)
	run("click", "#manage-plans")
	run("wait", "#plan-modal[open]")
	run("eval", `if(document.querySelector("#plan-form input[name=tokenQuota]").value!=="9,007,199,254,740,993")throw Error("rounded plan limit");true`)
	run("click", `button[data-close="plan-modal"]`)
	run("click", "#key-rows button[data-edit-key]")
	run("eval", `{const s=document.querySelector("#key-form select[name=planId]");s.value="";s.dispatchEvent(new Event("change"));}true`)
	run("fill", "#key-form input[name=weeklyTokenQuota]", "0")
	run("fill", "#key-form input[name=tokenQuota]", "0")
	run("click", "#key-form button[type=submit]")
	run("wait", "--fn", `!document.querySelector("#key-modal").open&&!document.querySelector("#key-rows").innerText.includes("开发组订阅")`)
	run("eval", `if(document.querySelector('[data-edit-key]').textContent!=='编辑'||document.querySelector('[data-delete-key]').textContent!=='删除')throw Error('missing key actions');true`)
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
	run("select", `#key-form select[name="status"]`, "disabled")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows').textContent.includes('禁用')`)
	if n, _ := ask(t, f, "hello", "browser-test-key"); n != 403 {
		t.Fatal("browser disable did not enforce policy", n)
	}
	run("click", `#key-rows button[data-edit-key]`)
	run("select", `#key-form select[name="status"]`, "locked")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows').innerText.includes('锁定（429）')`)
	if n, _ := ask(t, f, "hello", "browser-test-key"); n != 429 {
		t.Fatal("browser lock did not enforce policy", n)
	}
	run("screenshot", "--full", filepath.Join(artifacts, "guard-key-locked.png"))
	run("click", `#key-rows button[data-edit-key]`)
	run("eval", `if(document.querySelector('#key-form select[name="status"]').value!=='locked'||document.querySelector('#key-form input[name="rpm"]').value!=='120'||document.querySelector('#key-form input[name="concurrency"]').value!=='2')throw Error('lock state or limits lost');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-key-lock-settings.png"))
	run("select", `#key-form select[name="status"]`, "enabled")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows').innerText.includes('启用')`)
	const addedKey = "sk-pending-browser-6293"
	run("click", "#add-key")
	run("wait", `#key-modal[open] input[name="key"][type="password"]`)
	run("eval", `{const fields=document.querySelector('#key-form').elements;if(fields.key.value||fields.label.value||fields.status.value!=='enabled'||fields.rpm.value!=='0'||fields.concurrency.value!=='0'||fields.tokenQuota.value!=='0')throw Error('new key inherited previous settings');}true`)
	run("fill", `#key-form input[name="key"]`, addedKey)
	run("fill", `#key-form input[name="label"]`, "研发组")
	run("select", `#key-form select[name="status"]`, "locked")
	run("fill", `#key-form input[name="rpm"]`, "30")
	run("fill", `#key-form input[name="tokenQuota"]`, "12")
	run("fill", `#key-form input[name="weeklyTokenQuota"]`, "2M")
	run("eval", `{const day=document.querySelector('#key-form input[name="tokenResetDay"]');if(day.value!=='1'||day.min!=='1'||day.max!=='31')throw Error('wrong default schedule');}true`)
	run("fill", `#key-form input[name="tokenResetDay"]`, "31")
	run("set", "viewport", "390", "844")
	run("eval", `const dialog=document.querySelector('#key-modal');if(dialog.scrollWidth>dialog.clientWidth)throw Error('add key overflow');true`)
	run("screenshot", filepath.Join(artifacts, "guard-add-key-mobile.png"))
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&document.querySelector('#key-rows [data-status="locked"]')?.innerText.includes('sk-p****6293')`)
	run("eval", fmt.Sprintf(`if(document.querySelector('#key-form input[name="key"]').value||document.body.textContent.includes(%q)||!document.querySelector('#key-rows').innerText.includes('研发组'))throw Error('key not cleared or label missing');true`, addedKey))
	run("eval", `{const table=document.querySelector('#keys-view .table-wrap');if(table.scrollWidth>table.clientWidth||table.querySelector('[data-edit-key]').getBoundingClientRect().right>innerWidth)throw Error('key settings outside mobile viewport');}true`)
	run("screenshot", filepath.Join(artifacts, "guard-added-key-mobile.png"))
	run("set", "viewport", "1280", "900")
	run("screenshot", "--full", filepath.Join(artifacts, "guard-added-key.png"))
	run("click", "#add-key")
	run("fill", `#key-form input[name="key"]`, addedKey)
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('#key-edit-status').innerText.includes('已存在')`)
	run("click", `button[data-close="key-modal"]`)
	run("click", `#key-rows [data-status="locked"] button[data-edit-key]`)
	run("eval", `if(document.querySelector('#key-form input[name="tokenResetDay"]').value!=='31')throw Error('lost reset day');true`)
	run("eval", `{const fields=document.querySelector('#key-form').elements;if(!fields.key.readOnly||fields.key.value!=='sk-p****6293'||fields.rpm.value!=='30'||fields.tokenQuota.value!=='12'||fields.status.value!=='locked')throw Error('added key not editable by masked identity');}true`)
	run("click", `button[data-close="key-modal"]`)
	if n, _ := ask(t, f, "first request", addedKey); n != 429 {
		t.Fatal("added key was not locked before first request", n)
	}
	run("click", `#key-rows [data-status="locked"] button[data-edit-key]`)
	run("select", `#key-form select[name="status"]`, "enabled")
	run("click", `#key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#key-modal').open&&!document.querySelector('#key-rows [data-status="locked"]')`)
	for _, want := range []int{200, 429} {
		if n, _ := ask(t, f, "browser-metered", addedKey); n != want {
			t.Fatal("dashboard quota not enforced", n)
		}
	}
	run("click", `button[data-view="keys"]`)
	run("wait", `#key-rows [data-status="exhausted"] button[data-top-up]`)
	run("eval", `{const row=document.querySelector('#key-rows [data-status="exhausted"]');if(!row.querySelector('progress[aria-label="周额度已用比例"]')||!row.querySelector('progress[aria-label="月额度已用比例"]')||!row.innerText.includes("2,000,000"))throw Error('both periods required');}true`)
	run("eval", `if(!document.querySelector('#key-rows [data-status="exhausted"]').innerText.includes('额度耗尽'))throw Error('missing quota status');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-token-quota.png"))
	run("set", "viewport", "390", "844")
	run("click", `#key-rows button[data-top-up]`)
	run("eval", `if(!document.querySelector('#top-up-modal').innerText.includes('本期'))throw Error('top-up term missing');true`)
	run("fill", `#top-up-form input[name="addTokens"]`, "120K")
	run("eval", `if(!document.querySelector("#top-up-balance").value.includes("120,000"))throw Error("ungrouped top-up");true`)
	run("screenshot", filepath.Join(artifacts, "guard-token-top-up.png"))
	run("click", `#top-up-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#top-up-modal').open&&document.querySelector('#key-rows').innerText.includes('120,012')&&!document.querySelector('#key-rows [data-status="exhausted"]')`)
	run("eval", `{const table=document.querySelector('#keys-view .table-wrap');if(table.scrollWidth>table.clientWidth||!table.querySelector('[data-top-up]').closest('tr').innerText.includes('120,000'))throw Error('remaining quota missing or overflowing');}true`)
	run("screenshot", filepath.Join(artifacts, "guard-token-quota-mobile.png"))
	run("click", `#key-rows [data-top-up] + [data-edit-key]`)
	run("eval", `{const f=document.querySelector('#key-form').elements;if(f.tokenQuota.value!=='12'||f.tokenResetDay.value!=='31')throw Error('top-up modified the monthly schedule');}true`)
	run("click", `button[data-close="key-modal"]`)
	if n, _ := ask(t, f, "browser-metered", addedKey); n != 200 {
		t.Fatal("top-up did not restore access", n)
	}
	run("click", `#key-rows [data-top-up] ~ [data-delete-key]`)
	run("wait", "#delete-key-modal[open]")
	run("eval", `{const d=document.querySelector('#delete-key-modal');if(!d.innerText.includes('sk-p****6293')||d.scrollWidth>d.clientWidth)throw Error('wrong delete target or overflow');}true`)
	run("screenshot", filepath.Join(artifacts, "guard-delete-key-mobile.png"))
	run("click", `button[data-close="delete-key-modal"]`)
	run("click", `#key-rows [data-top-up] ~ [data-delete-key]`)
	run("click", `#delete-key-form button[type="submit"]`)
	run("wait", "--fn", `!document.querySelector('#delete-key-modal').open&&!document.querySelector('#key-rows').innerText.includes('sk-p****6293')`)
	run("set", "viewport", "1280", "900")
	run("click", `button[data-view="requests"]`)
	run("select", `select[name="refresh"]`, "0")
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"browser-cancel","stream":true}`))
	req.Header.Set("Authorization", "Bearer browser-test-key")
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatal("streaming browser fixture failed", res.StatusCode)
	}
	if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	run("select", `select[name="filter"]`, "all")
	run("wait", "--fn", `document.querySelector('#guard-rows .outcome').innerText.includes('回传中')`)
	run("click", `#guard-rows tr:first-child button[data-open]`)
	run("wait", `#request-modal[open]`)
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false'`)
	run("eval", `if(document.querySelector('#guard-rows .numeric').innerText!==document.querySelector('#request-details .summary dd').innerText)throw Error('list and details out of sync');true`)
	res.Body.Close()
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('#request-details').innerText.includes('客户端取消')`)
	checkTimeline()
	run("eval", `if(!document.querySelector('#request-details').innerText.includes('回传中断')||document.querySelector('#request-details').innerText.includes('发送完成'))throw Error('cancelled transfer marked complete');true`)
	run("screenshot", "--full", filepath.Join(artifacts, "guard-cancelled.png"))
	run("click", `button[data-close="request-modal"]`)
	run("set", "viewport", "390", "844")
	run("screenshot", filepath.Join(artifacts, "guard-table-mobile.png"))
	denied, _ := http.NewRequest("GET", f.url+"/v1/responses", nil)
	denied.Header.Set("Authorization", "Bearer browser-test-key")
	rejection, err := http.DefaultClient.Do(denied)
	if err != nil {
		t.Fatal(err)
	}
	rejection.Body.Close()
	if rejection.StatusCode != 403 {
		t.Fatal("expected ACL rejection", rejection.StatusCode)
	}
	run("click", `#guard-controls button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('#guard-rows .outcome').innerText.includes('ACL 拒绝')`)
	run("click", `#guard-rows tr:first-child button[data-open]`)
	run("wait", "--fn", `document.querySelector('#request-details').innerText.includes('POST /v1/responses')`)
	run("wait", "--fn", `document.querySelector('#request-details').innerText.includes('未获取')`)
	run("screenshot", filepath.Join(artifacts, "guard-acl-mobile.png"))
	run("set", "viewport", "1280", "900")
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false' && document.querySelector('#request-details').innerText.includes('拒绝原因')`)
	run("screenshot", filepath.Join(artifacts, "guard-acl-details.png"))
	run("click", `button[data-close="request-modal"]`)
	if n, _ := send(t, f, "/v1/responses", `{"model":"team/gpt-test-v2","input":"test"}`, "Authorization", "Bearer browser-test-key"); n != 403 {
		t.Fatal("model denial expected", n)
	}
	run("click", `#guard-controls button[type="submit"]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false' && document.querySelector('#guard-rows .method').innerText==='POST'`)
	run("click", `#guard-rows tr:first-child button[data-open]`)
	run("wait", "--fn", `document.querySelector('#request-details').innerText.includes('team/gpt-test-v2')`)
	run("click", `button[data-refresh-detail]`)
	run("wait", "--fn", `document.querySelector('main').getAttribute('aria-busy')==='false' && document.querySelector('#request-details').innerText.includes('team/gpt-test-v2')`)
	run("screenshot", filepath.Join(artifacts, "guard-model-denied.png"))
	run("set", "viewport", "390", "844")
	run("eval", `if(window.guardModal.scrollWidth>window.guardModal.clientWidth)throw Error('mobile overflow');true`)
	run("screenshot", filepath.Join(artifacts, "guard-model-denied-mobile.png"))
	run("click", `button[data-close="request-modal"]`)
	run("click", `form[action="/guard/logout"] button`)
	run("wait", `input[name="password"]`)
	run("open", f.url+"/guard/")
	run("wait", `input[name="password"]`)
	if calls.Load() != 14 {
		t.Fatal("admin actions changed upstream delivery count", calls.Load())
	}
}
