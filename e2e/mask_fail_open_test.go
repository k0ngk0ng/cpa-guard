package e2e

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestMaskFailuresKeepOriginalRequests(t *testing.T) {
	for _, tc := range []struct {
		name, path, contentType, body string
		chunked                       bool
	}{
		{"invalid-json", "/v1/responses", "application/json", `{"input":`, false},
		{"custom-route", "/v1/custom-endpoint", "application/json", `{"input":"夜莺计划"}`, false},
		{"query", "/v1/responses?custom=true", "application/json", `{"input":"夜莺计划"}`, false},
		{"plain-text", "/v1/responses", "text/plain", "original payload", false},
		{"large-known", "/v1/responses", "application/json", `{"input":"` + strings.Repeat("z", 9<<20) + `"}`, false},
		{"large-chunked", "/v1/responses", "application/json", `{"input":"` + strings.Repeat("z", 9<<20) + `"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan string, 1)
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				seen <- received(r)
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(202)
				fmt.Fprint(w, "original upstream response")
			})
			req, _ := http.NewRequest("POST", f.url+tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			req.Header.Set("Authorization", "Bearer fail-open-key")
			if tc.chunked {
				req.ContentLength = -1
				req.GetBody = nil
			}
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			out, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 202 || string(out) != "original upstream response" || f.requests.Load() != 1 {
				t.Fatal("mask processing blocked normal delivery", err, res.StatusCode, string(out))
			}
			if <-seen != tc.body {
				t.Fatal("mask failure changed the original request")
			}
		})
	}
}

func TestMaskNeverBlocksLegacyPolicies(t *testing.T) {
	for _, tc := range []struct {
		name, input string
		configure   func(map[string]any)
	}{
		{"block-action", "HOLD-945", func(c map[string]any) {}},
		{"attachments", "", func(c map[string]any) { c["policy"].(map[string]any)["allow_attachments"] = false }},
		{"strict-model", term + " " + email, func(c map[string]any) { c["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "strict"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, received(r))
			})
			config := settingsOf(t, f)
			tc.configure(config)
			saveSettings(t, f, config)
			body := fmt.Sprintf(`{"model":"alias","input":%q}`, tc.input)
			if tc.name == "attachments" {
				body = `{"model":"alias","input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="},{"type":"input_text","text":"夜莺计划"}]}`
			}
			n, out := send(t, f, "/v1/responses", body, "Authorization", "Bearer fail-open-key")
			if n != 200 || f.requests.Load() != 1 || !strings.Contains(out, tc.input) {
				t.Fatal("mask policy rejected a normal request", tc.name, n, out)
			}
		})
	}
}

func TestMaskDoesNotAddAuthenticationRequirements(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"ok":true}`) })
	if n, _ := send(t, f, "/v1/custom-endpoint", `{}`, "", ""); n != 200 || f.requests.Load() != 1 {
		t.Fatal("mask added an authentication rejection", n)
	}
}

func TestMaskInvalidSettingsDoNotStopProxy(t *testing.T) {
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }, true, "", "", "PAGOR_MASK_SEED=short")
	if n, _ := ask(t, f, "ordinary input", "fail-open-key"); n != 200 || f.requests.Load() != 1 {
		t.Fatal("mask-only configuration error stopped the proxy", n)
	}
}

func TestMaskRestorationFailuresPreserveResponses(t *testing.T) {
	var compressed bytes.Buffer
	zip := gzip.NewWriter(&compressed)
	zip.Write([]byte("compressed upstream response"))
	zip.Close()
	for _, tc := range []struct {
		name, contentType, encoding string
		status                      int
		body                        string
	}{
		{"upstream-error", "application/json", "", 422, `{"error":{"message":"original upstream validation"}}`},
		{"non-json", "text/plain", "", 201, "not a JSON response"},
		{"gzip", "application/octet-stream", "gzip", 200, compressed.String()},
		{"large-json", "application/json", "", 200, `{"text":"` + strings.Repeat("z", 17<<20) + `"}`},
		{"large-sse", "text/event-stream", "", 200, "data: {\"delta\":\"" + strings.Repeat("z", 3<<20) + "\"}\r\n\r\ndata: [DONE]\r\n\r\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.Header().Set("X-Upstream-Probe", "preserved")
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"夜莺计划"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer fail-open-key")
			client := &http.Client{Transport: &http.Transport{DisableCompression: true}}
			defer client.CloseIdleConnections()
			res, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != tc.status || string(body) != tc.body || res.Header.Get("X-Upstream-Probe") != "preserved" {
				t.Fatal("mask restoration altered or truncated the original response", tc.name, err, res.StatusCode, len(body), len(tc.body))
			}
		})
	}
}

func TestUnifiedMaskInvalidSettingsPreserveBusinessRules(t *testing.T) {
	for _, maskConfig := range []string{
		"enabled=true\nseed='short'",
		"enabled=true\nseed=123",
		"enabled=true\nseed='valid-seed-with-at-least-thirty-two-bytes'\nunknown_setting=true",
		"enabled=true\nseed='valid-seed-with-at-least-thirty-two-bytes'\n[mask.policy]\nrules=[{kind='BAD',regex='['}]",
	} {
		t.Run(maskConfig, func(t *testing.T) {
			config := "[models.restricted]\nallow_keys=['owner-key']\n[mask]\n" + maskConfig
			f := startUnified(t, config, func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(received(r), term) {
					t.Error("invalid mask changed the request")
				}
				fmt.Fprint(w, `{}`)
			})
			if n, _ := ask(t, f, term, "normal-key"); n != 200 || f.requests.Load() != 1 {
				t.Fatal("invalid mask configuration stopped normal proxying", n)
			}
			if n, _ := send(t, f, "/v1/responses", `{"model":"restricted","input":"夜莺计划"}`, "Authorization", "Bearer normal-key"); n != 403 || f.requests.Load() != 1 {
				t.Fatal("mask fallback changed the model ACL", n)
			}
		})
	}
}

func TestMaskOversizedStreamPreservesPendingContent(t *testing.T) {
	for _, newline := range []string{"\n", "\r\n"} {
		t.Run(fmt.Sprintf("newline-%d", len(newline)), func(t *testing.T) {
			expected := make(chan string, 1)
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				token := tokenPattern.FindString(received(r))
				if token == "" {
					t.Error("request was not masked")
					return
				}
				wire := fmt.Sprintf("data: {\"delta\":%q}%s%s", token[:10], newline, newline) + "data: " + strings.Repeat("z", 3<<20) + newline + newline + "data: [DONE]" + newline + newline
				w.Header().Set("Content-Type", "text/event-stream")
				expected <- wire
				io.WriteString(w, wire)
			})
			n, out := ask(t, f, term, "pending-stream-key")
			want := <-expected
			if n != 200 || out != want {
				t.Fatal("stream bypass lost pending content or changed framing", n, len(out), len(want))
			}
		})
	}
}
