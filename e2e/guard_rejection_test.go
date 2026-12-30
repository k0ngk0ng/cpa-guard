package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuardACLRejectionReasons(t *testing.T) {
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(403) }, true, "[models.restricted]\nallow_keys=[]\n")
	monitored(t, f)
	const key = "Bearer secret-guard-test-credential"
	for _, tc := range []struct {
		name, method, path, body, auth, extraHeader, extraValue string
		status                                                  int
		want                                                    string
	}{
		{"method", "GET", "/v1/responses", "", key, "", "", 403, "POST /v1/responses"},
		{"incomplete-upgrade", "GET", "/v1/responses", "", key, "Upgrade", "websocket", 403, "POST /v1/responses"},
		{"encoded", "GET", "/v1/%72esponses", "", key, "", "", 403, "编码路径"},
		{"query", "POST", "/v1/responses?x=secret-parameter", "{}", key, "", "", 403, "查询参数"},
		{"models", "GET", "/v1/models?x=secret-parameter", "", key, "", "", 403, "client_version"},
		{"route", "POST", "/v1/private", "{}", key, "", "", 403, "接口不在"},
		{"encoding", "POST", "/v1/responses", "{}", key, "Content-Encoding", "gzip", 403, "Content-Encoding"},
		{"media", "POST", "/v1/responses", "{}", key, "Content-Type", "text/plain", 415, "Content-Type 为 application/json"},
		{"ambiguous", "POST", "/v1/responses", `{"model":"a","model":"b"}`, key, "", "", 400, "重复字段"},
		{"spelling", "POST", "/v1/responses", `{"Model":"a"}`, key, "", "", 400, "小写"},
		{"missing-model", "POST", "/v1/responses", `{"input":"private-body"}`, key, "", "", 400, "非空字符串"},
		{"model", "POST", "/v1/responses", `{"model":"restricted","input":"private-body"}`, key, "", "", 403, "无权使用请求的模型"},
		{"missing-key", "POST", "/v1/responses", "{}", "", "", "", 401, "未提供 API Key"},
		{"bad-key", "POST", "/v1/responses", "{}", "Basic secret-token", "", "", 401, "Bearer"},
		{"duplicate", "POST", "/v1/responses", "{}", key, "X-Api-Key", "secret-token", 401, "多个"},
		{"query-key", "GET", "/v1/models?key=secret-token", "", "", "", "", 401, "URL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(tc.method, f.url+tc.path, strings.NewReader(tc.body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			if tc.auth != "" {
				req.Header.Set("Authorization", tc.auth)
			}
			if tc.extraHeader != "" {
				req.Header.Set(tc.extraHeader, tc.extraValue)
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != tc.status || strings.Contains(string(b), tc.want) || tc.status == 403 && !strings.Contains(string(b), "model or endpoint is not allowed for this API key") {
				t.Fatal("client response changed", res.StatusCode, err)
			}
			id := res.Header.Get("X-Cpa-Guard-Request-ID")
			status, feed := guardFeed(t, f, fmt.Sprintf(`{"focus":%q}`, id), true)
			if status != 200 || !strings.Contains(feed.FocusHTML, "拒绝原因") || !strings.Contains(feed.FocusHTML, tc.want) || !strings.Contains(feed.FocusHTML, "未提交上游") {
				t.Errorf("missing ACL detail %q", tc.want)
			}
			switch tc.name {
			case "model":
				if !strings.Contains(feed.FocusHTML, "请求模型") || !strings.Contains(feed.FocusHTML, "<code>restricted</code>") || strings.Contains(string(b), "restricted") {
					t.Error("missing denied model or model leaked to API client")
				}
			case "method", "incomplete-upgrade", "ambiguous", "missing-model", "bad-key":
				if !strings.Contains(feed.FocusHTML, "未获取") || strings.Contains(feed.FocusHTML, "<code>restricted</code>") {
					t.Error("invented a model or missing unavailable state")
				}
			}
			for _, s := range []string{"secret-parameter", "secret-token", "secret-guard-test-credential", "private-body"} {
				if strings.Contains(feed.RowsHTML+feed.FocusHTML, s) {
					t.Fatal("sensitive request data in rejection detail")
				}
			}
		})
	}
	if f.requests.Load() != 0 {
		t.Fatal("ACL rejection was forwarded")
	}
	if n, _ := ask(t, f, "hello", "test-guard-key"); n != 403 || f.requests.Load() != 1 {
		t.Fatal("upstream rejection did not reach guard")
	}
	_, last := guardFeed(t, f, `{"pageSize":1}`, true)
	if !strings.Contains(last.RowsHTML, "<code>alias</code>") {
		t.Error("missing requested model on upstream rejection")
	}
	if !strings.Contains(last.RowsHTML, "403") || strings.Contains(last.RowsHTML, "拒绝原因") || strings.Contains(last.RowsHTML, "ACL 拒绝") {
		t.Fatal("upstream 403 attributed to local ACL")
	}
}

func TestGuardRequestWindowEvictsOldest(t *testing.T) {
	f := startGuard(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream request") }, true, "[models.restricted]\nallow_keys=[]\n")
	monitored(t, f)
	var oldest, second string
	for i := 0; i < 1001; i++ {
		req, _ := http.NewRequest("GET", f.url+"/v1/responses", nil)
		req.Header.Set("Authorization", "Bearer window-test-key")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, res.Body)
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatal(res.StatusCode)
		}
		if i == 0 {
			oldest = res.Header.Get("X-Cpa-Guard-Request-ID")
		}
		if i == 1 {
			second = res.Header.Get("X-Cpa-Guard-Request-ID")
		}
	}
	status, feed := guardFeed(t, f, fmt.Sprintf(`{"page":1000,"pageSize":1,"focus":%q}`, oldest), true)
	if status != 200 || oldest == "" || second == "" || !feed.FocusExpired || feed.Total != 1000 || !strings.Contains(feed.RowsHTML, second) || strings.Contains(feed.RowsHTML, oldest) || !strings.Contains(feed.StatsHTML, "<dd>1,001</dd>") {
		t.Fatal("request journal failed to roll over", status, feed.Total, feed.FocusExpired)
	}
}

func TestGuardRejectedModelInDetails(t *testing.T) {
	f := startGuardAt(t, func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream request") }, true, "[models.\"team/gpt-test-v2\"]\nallow_keys=[]\n", "", "", "MEMORY_BODY_BYTES=1")
	monitored(t, f)
	const key = "test-guard-secret-key"
	for _, tc := range []struct{ method, path, body, want string }{
		{"POST", "/v1/responses", `{"model":"team/gpt-test-v2","input":"private-body"}`, "team/gpt-test-v2"},
		{"GET", "/v1/responses?model=handshake-model&x=hidden-query", "", "handshake-model"},
		{"GET", "/v1/responses?model=first&model=second", "", "未获取"},
		{"POST", "/v1/responses?x=hidden-query", `{"model":"requested-before-query-check"}`, "requested-before-query-check"},
		{"POST", "/v1beta/models/gemini-test:generateContent", `{"contents":[]}`, "gemini-test"},
	} {
		req, _ := http.NewRequest(tc.method, f.url+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		page := adminQuery(t, f, "?page_size=1")
		if res.StatusCode != 403 || !strings.Contains(page, "请求模型") || !strings.Contains(page, tc.want) || strings.Contains(page, "hidden-query") || strings.Contains(page, "private-body") || strings.Contains(page, key) {
			t.Errorf("wrong model in rejection details for %s, status %d", tc.want, res.StatusCode)
		}
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(f.logPath), "stdout.log"))
	if err != nil || strings.Contains(string(raw), "team/gpt-test-v2") || strings.Contains(string(raw), "handshake-model") {
		t.Fatal("dashboard model leaked into logs", err)
	}
}

func TestGuardDeniedModelEscapedAndBounded(t *testing.T) {
	f := startUnified(t, `[guard]
memory_body_bytes=1
[mask]
enabled=false
admin_key="admin-test-password"
[legacy_acl]
legacy=["permitted"]
`, func(http.ResponseWriter, *http.Request) { t.Error("unexpected upstream request") })
	for _, model := range []string{"a<script>hidden</script>", strings.Repeat("a", 10000)} {
		n, out := send(t, f, "/v1/responses", fmt.Sprintf(`{"model":%q,"input":"private-body"}`, model), "Authorization", "Bearer legacy")
		page := adminQuery(t, f, "?page_size=1")
		if n != 403 || strings.Contains(out, model) || strings.Contains(page, model) || strings.Contains(page, "private-body") || !strings.Contains(page, "请求模型") {
			t.Fatal("denied model was not bounded and escaped", n)
		}
		if len(model) < 100 && !strings.Contains(page, "a&lt;script&gt;hidden&lt;/script&gt;") {
			t.Error("special characters in model not escaped")
		}
	}
}

func TestGuardUpstreamDeniedModelWithoutACL(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.WriteHeader(403)
	})
	monitored(t, f)
	n, _ := send(t, f, "/v1/responses", `{"model":"remote-alias","input":"private-body"}`, "Authorization", "Bearer upstream-test-key")
	page := adminQuery(t, f, "")
	if n != 403 || !strings.Contains(page, "<code>remote-alias</code>") || strings.Contains(page, "private-body") || strings.Contains(page, "ACL 拒绝") {
		t.Fatal("upstream denial lost the requested model or was attributed to Guard", n)
	}
}
