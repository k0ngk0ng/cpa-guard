package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const cpaRequestOne = "01a259f3-772c-7ede-8f2a-81199bdbf92e"
const cpaRequestTwo = "01a259f3-772c-7ede-8f2a-81199bdbf92f"

func monitored(t *testing.T, f *fixture) {
	t.Helper()
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	saveSettings(t, f, config)
}

func cpaTrace(id string) string { return "20261209162530-auth-index-01-" + id }

func cpaRow(attempt int, id string) string {
	return fmt.Sprintf(`data-cpa-attempt="%d" data-cpa-request-id="%s"`, attempt, id)
}

func TestAuditCorrelatesCPAResponseRequestID(t *testing.T) {
	for _, id := range []string{cpaRequestOne, "1234abcd"} {
		t.Run(id, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				wire := received(r)
				if strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
					t.Error("correlation changed masking")
				}
				w.Header().Set("X-CPA-TRACE-ID", cpaTrace(id))
				w.Header().Set("X-Request-ID", "provider-request-not-cpa")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, wire)
			})
			monitored(t, f)
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer correlation-test-key")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			guardID := res.Header.Get("X-Pagor-Request-Id")
			if err != nil || res.StatusCode != 200 || !strings.Contains(string(out), term) || guardID == "" || guardID != res.Header.Get("X-Cpa-Guard-Request-ID") || res.Header.Get("X-CPA-TRACE-ID") != cpaTrace(id) {
				t.Fatal("correlation changed normal delivery", res.StatusCode, err)
			}
			_, page := adminPage(t, f, "admin-test-password")
			check(t, page, "upstream request_id", cpaRow(1, id), guardID, "Guard 请求")
			if strings.Contains(page, "provider-request-not-cpa") || strings.Contains(page, "等待 upstream 响应") {
				t.Fatal("dashboard confused provider and CPA identity or stayed pending")
			}
			logs, _ := os.ReadFile(f.logPath)
			matched := false
			for _, line := range strings.Split(string(logs), "\n") {
				var row struct {
					Event        string
					RequestID    string `json:"request_id"`
					CPARequestID string `json:"cpa_request_id"`
					CPATraceID   string `json:"cpa_trace_id"`
					Attempt      int
					Status       int
				}
				if json.Unmarshal([]byte(line), &row) == nil && row.Event == "masking_correlation" && row.RequestID == guardID && row.CPARequestID == id && row.CPATraceID == cpaTrace(id) && row.Attempt == 1 && row.Status == 200 {
					matched = true
				}
			}
			if !matched {
				t.Fatal("persistent correlation from guard to CPA was missing")
			}
		})
	}
}

func TestAuditCorrelatesEveryCPARetry(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			var attempts atomic.Int32
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				wire := received(r)
				if attempts.Add(1) == 1 {
					w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\"}}}\n\n")
					} else {
						w.WriteHeader(503)
					}
					return
				}
				w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestTwo))
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"delta\":%q}\n\ndata: [DONE]\n\n", tokenPattern.FindString(wire))
				} else {
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, wire)
				}
			})
			monitored(t, f)
			if n, out := ask(t, f, term, "correlation-test-key"); n != 200 || !strings.Contains(out, term) || attempts.Load() != 2 {
				t.Fatal("correlation changed retries or restoration", n, out)
			}
			_, page := adminPage(t, f, "admin-test-password")
			check(t, page, cpaRow(1, cpaRequestOne), cpaRow(2, cpaRequestTwo))
			if strings.Count(page, "data-cpa-attempt=") != 2 || strings.Count(page, `<tr data-request-id="`) != 1 {
				t.Fatal("retry IDs were lost or created duplicate masking events")
			}
			if directory := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"); directory != "" && !stream && !t.Failed() {
				page = strings.Replace(page, `<meta http-equiv="refresh" content="10">`, "", 1)
				if err := os.WriteFile(filepath.Join(directory, "masking-correlation-preview.html"), []byte(page), 0600); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestAuditMissingCPAIdentityNeverInventsRequestID(t *testing.T) {
	for _, trace := range []string{"", "not-a-cpa-trace-" + cpaRequestOne, cpaTrace(cpaRequestOne) + "-extra", "20261209162530-<script>-" + cpaRequestOne} {
		t.Run(trace, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("X-Request-ID", cpaRequestTwo)
				if trace != "" {
					w.Header().Set("X-CPA-TRACE-ID", trace)
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, received(r))
			})
			monitored(t, f)
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer correlation-test-key")
			req.Header.Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 200 || !strings.Contains(string(body), term) {
				t.Fatal("missing correlation interrupted normal delivery", err)
			}
			_, page := adminPage(t, f, "admin-test-password")
			check(t, page, "upstream 未返回可识别的 request_id", cpaRow(1, ""))
			if strings.Contains(page, cpaRequestOne) || strings.Contains(page, cpaRequestTwo) || strings.Contains(page, "<script>") || strings.Contains(page, "等待 upstream 响应") {
				t.Fatal("dashboard invented or accepted an unrelated CPA ID")
			}
		})
	}
}

func TestAuditCPAIdentityAppearsDuringActiveStream(t *testing.T) {
	resume := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	t.Cleanup(release)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		token := tokenPattern.FindString(received(r))
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"delta\":%q}\n\n", token)
		w.(http.Flusher).Flush()
		<-resume
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	monitored(t, f)
	defer release()
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer correlation-test-key")
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	_, page := adminPage(t, f, "admin-test-password")
	check(t, page, cpaRow(1, cpaRequestOne))
	release()
	body, err := io.ReadAll(res.Body)
	if err != nil || !strings.Contains(string(body), term) || !strings.Contains(string(body), "[DONE]") {
		t.Fatal("live correlation disrupted the stream", err)
	}
}
