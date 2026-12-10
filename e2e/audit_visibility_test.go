package e2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAuditDashboardOmitsRequestsWithoutConfirmedMatches(t *testing.T) {
	for _, tc := range []struct {
		name, path, body, reason string
		model                    bool
	}{
		{"scanned-no-match", "/v1/responses", `{"input":"ordinary request text"}`, "", false},
		{"unsupported-route", "/v1/custom-endpoint", `{"input":"夜莺计划"}`, "unsupported_payload", false},
		{"invalid-json", "/v1/responses", `{"input":`, "unsupported_payload", false},
		{"unsupported-query", "/v1/responses?custom=true", `{"input":"ordinary request text"}`, "unsupported_payload", false},
		{"processing-limit", "/v1/responses", `{"input":"` + strings.Repeat("z", 9<<20) + `"}`, "processing_limit", false},
		{"model-unavailable", "/v1/responses", `{"input":"ordinary request text"}`, "model_unavailable", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, received(r))
			})
			config := settingsOf(t, f)
			config["admin_key_env"] = "PM_E2E_ADMIN"
			if tc.model {
				config["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "strict"}
			}
			saveSettings(t, f, config)
			if n, out := send(t, f, tc.path, tc.body, "Authorization", "Bearer visibility-test-key"); n != 200 || out != tc.body || f.requests.Load() != 1 {
				t.Fatal("dashboard filtering changed request delivery", n, len(out))
			}
			n, page := adminPage(t, f, "admin-test-password", "masked")
			if n != 200 || strings.Contains(page, `<tr data-request-id="`) || len(detailRows(t, page)) != 0 || !strings.Contains(page, "尚无脱敏记录") {
				t.Fatal("request without confirmed matches appeared in dashboard", n)
			}
			if strings.Contains(page, "回退透传事件") || strings.Contains(page, "未处理，已透传") {
				t.Error("dashboard still presented bypass diagnostics as masking activity")
			}
			if tc.reason != "" {
				logs, err := os.ReadFile(f.logPath)
				if err != nil || !strings.Contains(string(logs), `"reason":"`+tc.reason+`"`) {
					t.Fatal("operational bypass diagnostic was lost", err)
				}
			}
		})
	}
}

func TestAuditUnmatchedTrafficDoesNotEvictConfirmedMatches(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	saveSettings(t, f, config)
	if n, out := ask(t, f, term, "visibility-test-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal("confirmed match did not complete forwarding", n)
	}
	_, before := adminPage(t, f, "admin-test-password", "masked")
	matched := detailRows(t, before)
	if len(matched) != 1 {
		t.Fatal("missing initial match")
	}
	for range 205 {
		if n, _ := send(t, f, "/v1/custom-endpoint", `{}`, "Authorization", "Bearer visibility-test-key"); n != 200 {
			t.Fatal("ordinary passthrough was interrupted", n)
		}
	}
	_, after := adminPage(t, f, "admin-test-password", "masked")
	rows := detailRows(t, after)
	if len(rows) != 1 || rows[0] != matched[0] || strings.Count(after, `<tr data-request-id="`) != 1 {
		t.Fatal("unmatched traffic evicted or obscured the confirmed match", len(rows))
	}
	config["policy"].(map[string]any)["actions"] = map[string]string{"TERM": "warn"}
	saveSettings(t, f, config)
	if n, out := ask(t, f, term, "visibility-test-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal("warn-only match did not continue forwarding", n)
	}
	_, page := adminPage(t, f, "admin-test-password")
	rows = detailRows(t, page)
	if len(rows) != 1 || rows[0].kind != "TERM" || rows[0].replacement != "未替换" {
		t.Fatal("warn-only confirmed match was hidden", len(rows))
	}
	check(t, page, "仅提醒请求", "<dd>1</dd>")
	if f.requests.Load() != 207 {
		t.Fatal("unexpected upstream delivery count", f.requests.Load())
	}
	if directory := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"); directory != "" && !t.Failed() {
		page = strings.Replace(page, `<meta http-equiv="refresh" content="10">`, "", 1)
		if err := os.WriteFile(filepath.Join(directory, "masking-visibility-preview.html"), []byte(page), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
