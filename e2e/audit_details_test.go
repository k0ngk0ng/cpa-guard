package e2e

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

type auditDetailRow struct {
	kind, original, replacement, count string
}

func detailRows(t *testing.T, page string) []auditDetailRow {
	t.Helper()
	document, err := html.Parse(strings.NewReader(page))
	if err != nil {
		t.Fatal(err)
	}
	var rows []auditDetailRow
	var text func(*html.Node) string
	text = func(node *html.Node) string {
		if node.Type == html.TextNode {
			return node.Data
		}
		var out strings.Builder
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			out.WriteString(text(child))
		}
		return out.String()
	}
	var visit func(*html.Node)
	visit = func(node *html.Node) {
		if node.Type == html.ElementNode && node.Data == "tr" {
			row := auditDetailRow{}
			for _, attr := range node.Attr {
				if attr.Key == "data-kind" {
					row.kind = attr.Val
				}
			}
			if row.kind != "" {
				for child := node.FirstChild; child != nil; child = child.NextSibling {
					for _, attr := range child.Attr {
						switch attr.Val {
						case "original":
							row.original = text(child)
						case "replacement":
							row.replacement = text(child)
						case "count":
							row.count = text(child)
						}
					}
				}
				rows = append(rows, row)
			}
		}
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
	}
	visit(document)
	return rows
}

func TestAuditShowsMaskedOriginalAndActualReplacement(t *testing.T) {
	seen := make(chan string, 4)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	saveSettings(t, f, config)
	input := term + " " + term + " " + email + " phone 13800138000 DB_PASSWORD=" + secret
	n, out := ask(t, f, input, "client-a-test")
	if n != 200 || !strings.Contains(out, email) || !strings.Contains(out, "13800138000") || f.requests.Load() != 1 {
		t.Fatal("ordinary matches did not continue forwarding and restoration", n, out)
	}
	wire := <-seen
	n, page := adminPage(t, f, "admin-test-password")
	if n != 200 {
		t.Fatal(n)
	}
	check(t, page, "<th>原值</th>", "实际替换值", "继续转发")
	rows := detailRows(t, page)
	if len(rows) != 4 {
		t.Fatal("missing per-value replacement rows", len(rows))
	}
	for _, row := range rows {
		if !strings.Contains(row.original, "*") || !strings.Contains(wire, row.replacement) || !tokenPattern.MatchString(row.replacement) {
			t.Fatal("audit detail did not match the actual upstream replacement", row)
		}
		if row.kind == "TERM" && row.count != "2" {
			t.Fatal("repeated matches were not grouped with their count", row)
		}
		if row.kind == "PHONE" && row.original != "138****8000" {
			t.Fatal("phone preview is not recognizable and safely masked", row.original)
		}
	}
	logs, _ := os.ReadFile(f.logPath)
	for _, value := range []string{term, email, "13800138000", secret, "client-a-test", "admin-test-password"} {
		if strings.Contains(page+string(logs), value) {
			t.Fatal("audit exposed an original value or credential")
		}
	}
	if strings.Contains(string(logs), "{{") || strings.Contains(string(logs), "138****8000") {
		t.Fatal("replacement details leaked into persistent logs")
	}
	if directory := os.Getenv("PAGOR_MASK_TEST_ARTIFACTS"); directory != "" && !t.Failed() {
		path := filepath.Join(directory, "masking-details-preview.html")
		if err := os.WriteFile(path, []byte(strings.Replace(page, `<meta http-equiv="refresh" content="10">`, "", 1)), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAuditCapturesStructuredPasswordReplacement(t *testing.T) {
	const password = "inner-json-password-1234567890"
	seen := make(chan string, 1)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	saveSettings(t, f, config)
	body := `{"model":"alias","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"toolu_example","name":"save","input":{"password":"` + password + `"}}]}]}`
	n, out := send(t, f, "/v1/messages", body, "X-Api-Key", "client-a-test")
	if n != 200 || !strings.Contains(out, password) {
		t.Fatal(n, out)
	}
	wire := <-seen
	_, page := adminPage(t, f, "admin-test-password")
	rows := detailRows(t, page)
	if len(rows) != 1 || rows[0].kind != "SECRET" || !strings.Contains(wire, rows[0].replacement) || !tokenPattern.MatchString(rows[0].replacement) || strings.Contains(page, password) {
		t.Fatal("structured password replacement was absent from audit", len(rows))
	}
}

func TestAuditReplacementActionsAndEscaping(t *testing.T) {
	for _, action := range []string{"mask", "warn", "block"} {
		t.Run(action, func(t *testing.T) {
			const value = `<script>alert("audit")</script>`
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, received(r))
			})
			config := settingsOf(t, f)
			config["admin_key_env"] = "PM_E2E_ADMIN"
			config["policy"] = map[string]any{"words": []string{value}, "actions": map[string]string{"TERM": action}}
			saveSettings(t, f, config)
			n, _ := ask(t, f, value, "audit-action-key")
			if n != 200 || f.requests.Load() != 1 {
				t.Fatal("audit action changed forwarding behavior", action, n, f.requests.Load())
			}
			_, page := adminPage(t, f, "admin-test-password")
			rows := detailRows(t, page)
			if len(rows) != 1 || strings.Contains(page, "<script>") || strings.Contains(page, "alert(") {
				t.Fatal("missing or unsafe audit preview", len(rows))
			}
			if action == "warn" && !strings.Contains(rows[0].replacement, "未替换") || action != "warn" && !tokenPattern.MatchString(rows[0].replacement) {
				t.Fatal("audit claimed a replacement was sent for warn/block", action, rows[0].replacement)
			}
		})
	}
}

func TestAuditReplacementDetailsRemainBounded(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	var words []string
	for i := 0; i < 400; i++ {
		words = append(words, "AUDITVALUE-"+strconv.Itoa(i)+"-END")
	}
	config["policy"] = map[string]any{"words": words}
	saveSettings(t, f, config)
	if n, _ := ask(t, f, strings.Join(words, " "), "audit-bounded-key"); n != 200 {
		t.Fatal(n)
	}
	_, page := adminPage(t, f, "admin-test-password")
	if rows := detailRows(t, page); len(rows) != 256 || !strings.Contains(page, "144") || len(page) > 200000 {
		t.Fatal("audit details grew without a bound or lost omitted count", len(rows), len(page))
	}
}

func TestUnifiedDashboardWorksWithMaskDisabled(t *testing.T) {
	text := "[mask]\nenabled=false\nadmin_key='admin-test-password'\nallow_keys=[]\n"
	f := startUnified(t, text, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(received(r), term) {
			t.Error("disabled masking changed a request")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{}`)
	})
	if n, out := adminPage(t, f, ""); n != 200 || !strings.Contains(out, "/guard/login") || strings.Contains(out, "invalid API key") {
		t.Fatal("dashboard fell through into CPA authentication", n, out)
	}
	n, page := adminPage(t, f, "admin-test-password")
	if n != 200 || !strings.Contains(page, "未启用") {
		t.Fatal("dashboard unavailable while masking disabled", n)
	}
	req, _ := http.NewRequest("GET", f.url+"/guard/", nil)
	req.AddCookie(adminCookie(t, f))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatal("dashboard alias or cache protection missing", res.StatusCode)
	}
	if n, _ := send(t, f, "/v1/responses", `{"input":"夜莺计划"}`, "", ""); n != 200 || f.requests.Load() != 1 {
		t.Fatal("dashboard activation imposed masking authentication on normal traffic", n)
	}
}

func TestUnifiedDisabledDashboardNeverReachesCPA(t *testing.T) {
	f := startUnified(t, "[mask]\nenabled=false\n[models.alias]\nallow_keys=[]", func(w http.ResponseWriter, r *http.Request) { t.Error("admin route reached CPA") })
	if n, _ := adminPage(t, f, ""); n != 404 || f.requests.Load() != 0 {
		t.Fatal("disabled dashboard was processed as a business API request", n)
	}
}
