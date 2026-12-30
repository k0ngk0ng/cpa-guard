package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestTokenQuotaCalendar(t *testing.T) {
	for _, tc := range []struct {
		name, zone, first, second, third string
		day                              int
	}{
		{"default", "", "2000-02-01T00:00:00+08:00", "2000-03-01T00:00:00+08:00", "2001-01-01T00:00:00+08:00", 1},
		{"short months", "Asia/Shanghai", "2000-01-31T00:00:00+08:00", "2000-02-29T00:00:00+08:00", "2001-02-28T00:00:00+08:00", 31},
		{"custom", "America/New_York", "2000-01-15T00:00:00-05:00", "2000-02-15T00:00:00-05:00", "2000-07-15T00:00:00-04:00", 15},
		{"weekly", "Asia/Shanghai", "2000-01-08T12:32:01+08:00", "2000-01-15T12:32:01+08:00", "2000-02-04T00:00:00+08:00", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			cfg := "[mask]\nenabled=false\nadmin_key='admin-test-password'\n"
			if tc.zone != "" {
				cfg += "[guard]\ntimezone='" + tc.zone + "'\n"
			}
			if err := os.WriteFile(path, []byte(cfg), 0600); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CONFIG_FILE", path)
			synctest.Test(t, func(t *testing.T) {
				open := func() *Proxy {
					loaded, err := loadConfig()
					if err != nil {
						t.Fatal(err)
					}
					p := newProxy(loaded)
					p.client.Transport = roundTripperFunc(func(r *http.Request) (*http.Response, error) {
						return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"usage":{"total_tokens":5}}`))}, nil
					})
					return p
				}
				p := open()
				defer func() { p.cfg.KeyControls.Close() }()
				request := func(uri, body string, cookie *http.Cookie, csrf string, want int) *httptest.ResponseRecorder {
					t.Helper()
					method := "POST"
					if body == "" {
						method = "GET"
					}
					r := httptest.NewRequest(method, uri, strings.NewReader(body))
					r.Header.Set("Content-Type", "application/json")
					if uri == "/guard/login" {
						r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					}
					if cookie != nil {
						r.AddCookie(cookie)
					}
					r.Header.Set("X-Guard-CSRF", csrf)
					if uri == "/v1/responses" {
						r.Header.Set("Authorization", "Bearer monthly-key")
					}
					out := httptest.NewRecorder()
					p.ServeHTTP(out, r)
					if out.Code != want {
						t.Fatalf("%s at %v: want %d, got %d %s", uri, time.Now(), want, out.Code, out.Body.String())
					}
					return out
				}
				type key struct {
					ID                                                   string
					TokenQuota, TokenTopUp, TokensUsed, TokenLimit       int64
					NextResetAt                                          time.Time
					WeeklyNextResetAt                                    time.Time
					WeeklyTokensUsed, WeeklyTokenTopUp, WeeklyTokenLimit int64
				}
				keys := func(edit string) key {
					t.Helper()
					cookie := request("/guard/login", "password=admin-test-password", nil, "", 303).Result().Cookies()[0]
					var response struct {
						Items     []key
						CSRFToken string
					}
					read := func() {
						if err := json.Unmarshal(request("/guard/keys", "", cookie, "", 200).Body.Bytes(), &response); err != nil {
							t.Fatal(err)
						}
					}
					read()
					if edit != "" {
						request("/guard/keys", edit, cookie, response.CSRFToken, 200)
						read()
					}
					return response.Items[0]
				}
				move := func(date string, offset time.Duration) {
					t.Helper()
					at, err := time.Parse(time.RFC3339, date)
					if err != nil || at.Add(offset).Before(time.Now()) {
						t.Fatal(date, err)
					}
					time.Sleep(time.Until(at.Add(offset)))
				}
				invoke := func(status int) { t.Helper(); request("/v1/responses", "{}", nil, "", status) }
				if tc.name == "weekly" {
					item := keys(`{"key":"monthly-key","weeklyTokenQuota":5,"tokenQuota":10,"tokenResetDay":4}`)
					if !item.WeeklyNextResetAt.IsZero() {
						t.Fatal(item)
					}
					move(tc.first, -7*24*time.Hour)
					invoke(200)
					invoke(429)
					item = keys(fmt.Sprintf(`{"id":%q,"period":"week","addTokens":5}`, item.ID))
					if item.WeeklyNextResetAt.Format(time.RFC3339) != tc.first || item.WeeklyTokenLimit != 10 {
						t.Fatal(item)
					}
					invoke(200)
					move(tc.first, -time.Second)
					p.cfg.KeyControls.Close()
					p = open()
					req := request("/v1/responses", "{}", nil, "", 429)
					if req.Header().Get("Retry-After") != "1" || keys("").TokensUsed != 0 {
						t.Fatal(req.Body.String())
					}
					move(tc.first, 0)
					invoke(200)
					item = keys("")
					if item.WeeklyNextResetAt.Format(time.RFC3339) != tc.second || item.WeeklyTokenTopUp != 0 || item.WeeklyTokensUsed != 5 || item.TokensUsed != 5 {
						t.Fatal(item)
					}
					move(tc.second, 0)
					invoke(200)
					invoke(429)
					move("2000-01-30T20:00:00+08:00", 0)
					item = keys("")
					if item.WeeklyTokensUsed != 0 || item.TokensUsed != 10 || item.WeeklyNextResetAt.Format(time.RFC3339) != "2000-02-05T12:32:01+08:00" {
						t.Fatal(item)
					}
					invoke(429)
					move(tc.third, 0)
					invoke(200)
					return
				}
				item := keys(fmt.Sprintf("{\"key\":\"monthly-key\",\"tokenQuota\":5,\"tokenResetDay\":%d}", tc.day))
				if item.NextResetAt.Format(time.RFC3339) != tc.first {
					t.Fatal("next reset", item)
				}
				invoke(200)
				invoke(429)
				item = keys(fmt.Sprintf("{\"id\":%q,\"addTokens\":5}", item.ID))
				if item.TokenQuota != 5 || item.TokenLimit != 10 || item.TokenTopUp != 5 || item.TokensUsed != 5 {
					t.Fatal(item)
				}
				invoke(200)
				move(tc.first, -time.Second)
				invoke(429)
				move(tc.first, 0)
				invoke(200)
				invoke(429)
				item = keys("")
				if item.TokenLimit != 5 || item.TokenTopUp != 0 || item.TokensUsed != 5 || item.NextResetAt.Format(time.RFC3339) != tc.second {
					t.Fatal(item)
				}
				move(tc.second, -time.Second)
				invoke(429)
				move(tc.second, 0)
				item = keys("")
				if item.TokensUsed != 0 || item.TokenLimit != 5 {
					t.Fatal("dashboard did not roll over", item)
				}
				invoke(200)
				p.cfg.KeyControls.Close()
				move(tc.third, -time.Second)
				p = open()
				invoke(200)
				invoke(429)
				move(tc.third, 0)
				invoke(200)
				invoke(429)
			})
		})
	}
}
