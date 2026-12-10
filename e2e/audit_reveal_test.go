package e2e

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
)

var revealReference = regexp.MustCompile(`name="reveal" value="([A-Z2-7]{26})"`)

func revealPage(t *testing.T, f *fixture, reference, password string) (int, string, http.Header) {
	t.Helper()
	body := url.Values{"reveal": []string{reference}}.Encode()
	req, _ := http.NewRequest("POST", f.url+"/guard/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if password != "" {
		req.SetBasicAuth("admin", password)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(out), res.Header
}

func TestAuditOriginalValueRequiresExplicitAdministratorReveal(t *testing.T) {
	for _, action := range []string{"mask", "warn"} {
		t.Run(action, func(t *testing.T) {
			const original = `<script>alert("CONFIDENTIAL-VALUE-94531")</script>`
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, received(r))
			})
			config := settingsOf(t, f)
			config["admin_key_env"] = "PM_E2E_ADMIN"
			config["policy"] = map[string]any{"words": []string{original}, "actions": map[string]string{"TERM": action}}
			saveSettings(t, f, config)
			if n, _ := ask(t, f, original, "reveal-test-key"); n != 200 {
				t.Fatal(n)
			}
			_, masked := adminPage(t, f, "admin-test-password")
			if strings.Contains(masked, "CONFIDENTIAL-VALUE-94531") || !strings.Contains(masked, "查看完整原值") {
				t.Fatal("default page exposed the original or omitted the eye button")
			}
			match := revealReference.FindStringSubmatch(masked)
			if len(match) != 2 {
				t.Fatal("missing bounded original-value reference")
			}
			for _, password := range []string{"", "incorrect-admin-password"} {
				if n, out, _ := revealPage(t, f, match[1], password); n != 401 || strings.Contains(out, "CONFIDENTIAL-VALUE-94531") {
					t.Fatal("original was available without administrator authentication", n)
				}
			}
			n, visible, headers := revealPage(t, f, match[1], "admin-test-password")
			if n != 200 || !strings.Contains(visible, html.EscapeString(original)) || strings.Contains(visible, "<script>") || !strings.Contains(visible, "隐藏完整原值") {
				t.Fatal("explicit reveal did not show the safely escaped complete value", n)
			}
			if headers.Get("Cache-Control") != "no-store" || headers.Get("Referrer-Policy") != "no-referrer" || strings.Contains(visible, `http-equiv="refresh"`) {
				t.Fatal("revealed page can cache, leak, or automatically hide the value")
			}
			_, hidden := adminPage(t, f, "admin-test-password")
			if strings.Contains(hidden, "CONFIDENTIAL-VALUE-94531") || !strings.Contains(hidden, `http-equiv="refresh"`) {
				t.Fatal("hiding did not restore masked defaults and refresh")
			}
			logs, err := os.ReadFile(f.logPath)
			if err != nil || strings.Contains(string(logs), "CONFIDENTIAL-VALUE-94531") || f.requests.Load() != 1 {
				t.Fatal("reveal logged the original or reached the business upstream", err)
			}
			if n, out, _ := revealPage(t, f, strings.Repeat("A", 26), "admin-test-password"); n != 410 || strings.Contains(out, "CONFIDENTIAL-VALUE-94531") {
				t.Fatal("missing reference did not expire safely", n)
			}
		})
	}
}

func TestAuditOriginalValuesExpireWithTheirHistory(t *testing.T) {
	const original = "PRIVATE-OLDEST-94531"
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	config["policy"] = map[string]any{"words": []string{original, term}}
	saveSettings(t, f, config)
	if n, _ := ask(t, f, original, "reveal-test-key"); n != 200 {
		t.Fatal(n)
	}
	_, page := adminPage(t, f, "admin-test-password")
	match := revealReference.FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("missing original-value reference")
	}
	for range 200 {
		if n, _ := ask(t, f, term, "reveal-test-key"); n != 200 {
			t.Fatal(n)
		}
	}
	if n, out, _ := revealPage(t, f, match[1], "admin-test-password"); n != 410 || strings.Contains(out, original) {
		t.Fatal("expired history retained a revealable original", n)
	}
}
