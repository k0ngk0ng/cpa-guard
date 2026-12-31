package e2e

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func adminQuery(t *testing.T, f *fixture, query string) string {
	t.Helper()
	req, _ := http.NewRequest("GET", f.url+"/guard/"+query, nil)
	req.AddCookie(adminCookie(t, f))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 200 {
		t.Fatal("administrator controls failed", res.StatusCode, err)
	}
	return string(body)
}

func TestAuditDashboardPaginationRefreshAndUsageLinks(t *testing.T) {
	idFor := func(n int) string { return fmt.Sprintf("01a259f3-772c-7ede-8f2a-%012x", n) }
	var calls atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(idFor(int(calls.Add(1)))))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	monitored(t, f)
	for n := 1; n <= 117; n++ {
		body := fmt.Sprintf(`{"input":"夜莺计划","request_number":%d}`, n)
		if status, _ := send(t, f, "/v1/responses", body, "Authorization", "Bearer controls-test-key"); status != 200 {
			t.Fatal(status)
		}
	}
	page := adminQuery(t, f, "")
	if strings.Count(page, `id="view-refresh"`) != 1 || !strings.Contains(page, `id="key-refresh-interval"`) {
		t.Fatal("missing shared refresh button or independent key refresh interval")
	}
	check(t, page, "手动刷新", `name="refresh"`, `name="page_size"`, "共 117 条", "第 1 / 2 页", `data-refresh="10"`)
	if strings.Count(page, `<tr data-request-id="`) != 100 || !strings.Contains(page, idFor(117)) || strings.Contains(page, idFor(17)) || strings.Contains(page, "<details open") {
		t.Fatal("default pagination or compact collapsed rows are incorrect")
	}
	check(t, page, `/usage/events?range=all&amp;request_id=`+idFor(117))
	second := adminQuery(t, f, "?page=2&page_size=100&refresh=30")
	check(t, second, "第 2 / 2 页", `data-refresh="30"`, idFor(1), `name="page" value="2"`)
	if strings.Count(second, `<tr data-request-id="`) != 17 || strings.Contains(second, idFor(18)) {
		t.Fatal("second page contains the wrong history window")
	}
	stopped := adminQuery(t, f, "?page_size=50&refresh=0")
	check(t, stopped, "第 1 / 3 页", `name="page_size"`, `value="50" selected`)
	if strings.Contains(stopped, `http-equiv="refresh"`) || strings.Count(stopped, `<tr data-request-id="`) != 50 {
		t.Fatal("auto-refresh disable or page-size selection failed")
	}
	clamped := adminQuery(t, f, "?page=999&page_size=100")
	check(t, clamped, "第 2 / 2 页")
	match := revealReference.FindStringSubmatch(second)
	if len(match) != 2 {
		t.Fatal("second-page reveal control missing")
	}
	values := url.Values{"reveal": []string{match[1]}, "page": []string{"2"}, "page_size": []string{"100"}, "refresh": []string{"30"}}
	req, _ := http.NewRequest("POST", f.url+"/guard/", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(adminCookie(t, f))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	visible := string(body)
	if err != nil || res.StatusCode != 200 || strings.Count(visible, `<tr data-request-id="`) != 17 || strings.Contains(visible, `http-equiv="refresh"`) {
		t.Fatal("reveal lost pagination or resumed auto-refresh", res.StatusCode, err)
	}
	check(t, visible, "第 2 / 2 页", "隐藏完整原值", `name="refresh" value="30"`)
	if f.requests.Load() != 117 {
		t.Fatal("controls or pagination reached CPA", f.requests.Load())
	}
}
