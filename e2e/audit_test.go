package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type auditRow struct {
	Event, Action, Reason, Client string
	RequestID                     string `json:"request_id"`
	Kinds                         map[string]int
	UpstreamAttempted             bool `json:"upstream_attempted"`
}

func adminPage(t *testing.T, f *fixture, password string, filter ...string) (int, string) {
	t.Helper()
	address := f.url + "/guard/"
	if len(filter) > 0 {
		address += "?filter=" + filter[0]
	}
	req, _ := http.NewRequest("GET", address, nil)
	if password != "" {
		req.AddCookie(loginCookie(t, f, password, nil))
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b)
}

func TestAuditLogAndPage(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"output_text":"done"}`)
	})
	if n, _ := adminPage(t, f, ""); n != 404 {
		t.Fatal("dashboard not opt-in", n)
	}
	c := settingsOf(t, f)
	c["admin_key_env"] = "PM_E2E_ADMIN"
	saveSettings(t, f, c)
	if n := guardRequest(t, f, "POST", "login", "password=client-a-test", nil, nil).StatusCode; n != 401 {
		t.Fatal("customer saw audit", n)
	}
	if n, _ := ask(t, f, "no sensitive content", "client-a-test"); n != 200 {
		t.Fatal(n)
	}
	if n, _ := ask(t, f, term+" "+term+" "+email, "client-a-test"); n != 200 {
		t.Fatal(n)
	}
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"HOLD-945"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-a-test")
	res, e := http.DefaultClient.Do(req)
	if e != nil {
		t.Fatal(e)
	}
	res.Body.Close()
	id := res.Header.Get("X-Pagor-Request-Id")
	if res.StatusCode != 200 || id == "" {
		t.Fatal("forwarded request lacks correlation ID", res.StatusCode)
	}
	c["local_model"] = map[string]string{"directory": t.TempDir()}
	saveSettings(t, f, c)
	if n, _ := ask(t, f, "private request text", "client-b-test"); n != 200 {
		t.Fatal(n)
	}
	n, page := adminPage(t, f, "admin-test-password")
	if n != 200 {
		t.Fatal(n, page)
	}
	check(t, page, "脱敏", "继续转发", "DENIED", "TERM", "EMAIL", id)
	if strings.Contains(page, "模型不可用") {
		t.Fatal("model diagnostic without confirmed matches appeared in dashboard")
	}
	raw, e := os.ReadFile(f.logPath)
	if e != nil {
		t.Fatal(e)
	}
	var rows []auditRow
	var lines []string
	for _, line := range strings.Split(string(raw), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) != nil || record["event"] != "masking" {
			continue
		}
		lines = append(lines, line)
		rows = append(rows, auditRow{})
		if err := json.Unmarshal([]byte(line), &rows[len(rows)-1]); err != nil {
			t.Fatal(err)
		}
	}
	if len(rows) != 3 {
		t.Fatalf("wanted three decision logs, found %d", len(rows))
	}
	if r := rows[0]; r.Action != "masked" || r.Kinds["TERM"] != 2 || r.Kinds["EMAIL"] != 1 || !r.UpstreamAttempted {
		t.Fatal(r)
	}
	if r := rows[1]; r.Action != "masked" || r.Reason != "matches" || r.Kinds["DENIED"] != 1 || !r.UpstreamAttempted || r.RequestID != id {
		t.Fatal(r)
	}
	if r := rows[2]; r.Reason != "model_unavailable" || r.Client == "" || r.Client == rows[0].Client || !r.UpstreamAttempted {
		t.Fatal(r)
	}
	for _, v := range []string{term, email, "HOLD-945", "vendor-test-key", "client-a-test", "admin-test-password", "private request text"} {
		if strings.Contains(page+string(raw), v) {
			t.Errorf("sensitive value in audit output: %q", v)
		}
	}
	if strings.Contains(string(raw), "{{") {
		t.Fatal("placeholder persisted in logs")
	}
	if f.requests.Load() != 4 {
		t.Fatal("incorrect upstream call count")
	}
	if dir := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"); dir != "" && !t.Failed() {
		for name, data := range map[string]string{"masking-sample.jsonl": strings.Join(lines, "\n") + "\n", "masking-preview.html": strings.Replace(page, `<meta http-equiv="refresh" content="10">`, "", 1)} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}

}
