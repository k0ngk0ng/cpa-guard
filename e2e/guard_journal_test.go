package e2e

import (
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGuardDashboardVersion(t *testing.T) {
	f := start(t, func(http.ResponseWriter, *http.Request) { t.Error("dashboard reached upstream") })
	monitored(t, f)
	logs, err := os.ReadFile(filepath.Join(filepath.Dir(f.logPath), "stdout.log"))
	if err != nil {
		t.Fatal(err)
	}
	startup := strings.Fields(string(logs))
	if len(startup) < 3 || startup[0] != "cpa-guard" || startup[2] != "listening" {
		t.Fatal("missing startup version")
	}
	version := startup[1]
	if version[0] >= '0' && version[0] <= '9' {
		version = "v" + version
	}
	login := guardRequest(t, f, "GET", "", "", nil, nil)
	body, err := io.ReadAll(login.Body)
	if err != nil || strings.Contains(string(body), `id="guard-version"`) {
		t.Fatal("version should only appear after login", err)
	}
	page := html.UnescapeString(adminQuery(t, f, ""))
	check(t, page, `id="guard-version">`+version+`</small>`)
	cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "--version")
	cmd.Env = append(os.Environ(), "CONFIG_FILE=missing-version-test.toml")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "cpa-guard "+version {
		t.Fatalf("version command disagrees with dashboard: %s %v", out, err)
	}
}

func TestGuardDashboardIncludesAllRequestsAndMaskFilter(t *testing.T) {
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	}, true, "[models.denied]\nallow_keys=[]\n")
	monitored(t, f)
	for _, input := range []string{"ordinary request text", term} {
		if n, _ := ask(t, f, input, "guard-journal-key"); n != 200 {
			t.Fatal(n)
		}
	}
	if n, _ := send(t, f, "/v1/responses", `{"model":"denied","input":"ordinary text"}`, "Authorization", "Bearer guard-journal-key"); n != 403 {
		t.Fatal(n)
	}
	page := adminQuery(t, f, "")
	check(t, page, "未提交上游", "共 3 条", `name="filter"`, "全部请求", "403", "upstream request_id")
	if strings.Count(page, `<tr data-request-id="`) != 3 {
		t.Fatal("guard journal did not include plain, masked and denied requests")
	}
	masked := adminQuery(t, f, "?filter=masked")
	if strings.Count(masked, `<tr data-request-id="`) != 1 || len(detailRows(t, masked)) != 1 {
		t.Fatal("mask filter did not select only transformed requests")
	}
	plain := adminQuery(t, f, "?filter=plain")
	if strings.Count(plain, `<tr data-request-id="`) != 2 || len(detailRows(t, plain)) != 0 {
		t.Fatal("plain filter did not include non-masked or denied requests")
	}
	if f.requests.Load() != 2 {
		t.Fatal("guard rejected or replayed the wrong requests")
	}
}

func TestGuardTimingRecordsActualRequestBoundaries(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		time.Sleep(45 * time.Millisecond)
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		time.Sleep(45 * time.Millisecond)
		fmt.Fprint(w, wire)
	})
	monitored(t, f)
	if n, out := ask(t, f, term, "timing-test-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal(n, out)
	}
	page := adminQuery(t, f, "")
	checkTimelineScale(t, page)
	check(t, page, "收到用户请求", "首次提交上游", "收到上游响应头", "开始回传", "发送完成", "总耗时", "上游耗时", "等待响应头", "Mask 处理")
	logs, err := os.ReadFile(filepath.Join(filepath.Dir(f.logPath), "stdout.log"))
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, line := range strings.Split(string(logs), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) != nil || row["event"] != "request" {
			continue
		}
		var previous time.Time
		for _, field := range []string{"received_at", "upstream_submitted_at", "upstream_response_at", "response_started_at", "response_completed_at"} {
			value, _ := row[field].(string)
			stamp, err := time.Parse(time.RFC3339Nano, value)
			if err != nil || stamp.Before(previous) {
				t.Fatal("missing or out-of-order boundary", field, value)
			}
			previous = stamp
		}
		if row["duration_ms"].(float64) < 80 || row["before_upstream_ms"].(float64) < 0 || row["after_upstream_headers_ms"].(float64) < 35 {
			t.Fatal("guard timing omitted upload, upstream wait or response transfer", row)
		}
		if _, ok := row["mask_duration_ms"].(float64); !ok {
			t.Fatal("missing measured mask duration")
		}
		received, err := time.Parse(time.RFC3339Nano, row["received_at"].(string))
		local := received.In(time.FixedZone("UTC+8", 8*3600))
		if err != nil || !strings.HasSuffix(row["received_at"].(string), "Z") || !strings.Contains(page, local.Format("01-02 15:04:05")) {
			t.Fatal("dashboard must display the recorded UTC timestamp in Shanghai time")
		}
		check(t, html.UnescapeString(page), "收到请求（UTC+8）", "请求时间线 · UTC+8", "提交（UTC+8）", local.Format("15:04:05.000"), local.Format(time.RFC3339Nano))
		attempts, _ := row["upstream_attempts"].([]any)
		if len(attempts) != 1 || attempts[0].(map[string]any)["request_id"] != cpaRequestOne {
			t.Fatal("timing record lost upstream correlation")
		}
		found = true
	}
	if !found {
		t.Fatal("guard request completion log missing")
	}
}

func TestGuardDashboardTimezone(t *testing.T) {
	f := startUnified(t, "[guard]\ntimezone='Asia/Kathmandu'\n"+quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{}`)
	}, "GUARD_TIMEZONE=UTC")
	before := time.Now()
	if n, _ := ask(t, f, "hello", quotaKey); n != 200 {
		t.Fatal(n)
	}
	after := time.Now()
	page := html.UnescapeString(adminQuery(t, f, ""))
	check(t, page, `data-timezone="Asia/Kathmandu"`, "收到请求（Asia/Kathmandu）")
	_, feed := guardFeed(t, f, `{"pageSize":1}`, true)
	for _, body := range []string{page, html.UnescapeString(feed.RowsHTML)} {
		shown := false
		for at := before.Truncate(time.Second); !at.After(after); at = at.Add(time.Second) {
			shown = shown || strings.Contains(body, at.UTC().Add(345*time.Minute).Format("01-02 15:04:05"))
		}
		if !shown || !strings.Contains(body, "+05:45") {
			t.Fatal("wrong display time in initial or refreshed request list")
		}
	}
}

func TestGuardDashboardWorksWhenMaskIsDisabled(t *testing.T) {
	f := startUnified(t, "[mask]\nenabled=false\nadmin_key='admin-test-password'", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	if n, _ := send(t, f, "/v1/responses", `{"input":"ordinary text"}`, "", ""); n != 200 {
		t.Fatal(n)
	}
	page := adminQuery(t, f, "")
	check(t, page, "未执行", "上游耗时", `id="guard-version"`)
	if strings.Count(page, `<tr data-request-id="`) != 1 || !strings.Contains(page, "共 1 条") {
		t.Fatal("guard journal depends on masking being enabled")
	}
}
