package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

type feedReply struct {
	RowsHTML, StatsHTML, FocusHTML string
	Page, Pages, Total             int
	FocusExpired                   bool
}

func guardFeed(t *testing.T, f *fixture, body string, authenticated bool) (int, feedReply) {
	t.Helper()
	req, _ := http.NewRequest("POST", f.url+"/guard/data", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if authenticated {
		req.SetBasicAuth("admin", "admin-test-password")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var reply feedReply
	if res.StatusCode == 200 {
		if json.NewDecoder(res.Body).Decode(&reply) != nil {
			t.Fatal("invalid feed response")
		}
	}
	return res.StatusCode, reply
}
func TestGuardDataPaginationAndPinnedDetail(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	monitored(t, f)
	for range 117 {
		if n, _ := ask(t, f, "ordinary feed request", "feed-test-key"); n != 200 {
			t.Fatal(n)
		}
	}
	if status, _ := guardFeed(t, f, `{}`, false); status != 401 {
		t.Fatal("unprotected feed", status)
	}
	status, first := guardFeed(t, f, `{"filter":"all","page":1}`, true)
	if status != 200 || first.Total != 117 || first.Pages != 2 || strings.Count(first.RowsHTML, `<tr data-request-id="`) != 100 {
		t.Fatal("incorrect initial page", status, first.Total)
	}
	match := regexp.MustCompile(`data-request-id="([^"]+)"`).FindStringSubmatch(first.RowsHTML)
	if len(match) != 2 {
		t.Fatal("missing row identity")
	}
	if n, _ := ask(t, f, term, "feed-test-key"); n != 200 {
		t.Fatal(n)
	}
	_, next := guardFeed(t, f, fmt.Sprintf(`{"filter":"all","page":2,"focus":%q}`, match[1]), true)
	if strings.Count(next.RowsHTML, `<tr data-request-id="`) != 18 || !strings.Contains(next.FocusHTML, match[1]) || next.FocusExpired {
		t.Fatal("page change lost pinned detail")
	}
	_, expired := guardFeed(t, f, `{"focus":"missing-record"}`, true)
	if !expired.FocusExpired {
		t.Fatal("unknown detail is not marked expired")
	}
	page := adminQuery(t, f, "")
	check(t, page, "request-modal", `/guard/app.js`, `data-request-id=`)
	if strings.Contains(page, `http-equiv="refresh"`) {
		t.Fatal("full page refresh remains")
	}
	if f.requests.Load() != 118 {
		t.Fatal("feed polling reached upstream")
	}
}
