package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestStructuredValuesAndSignedHistory(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(string(b), email) {
			t.Error("metadata exposed")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"content":[{"type":"thinking","signature":"sig","thinking":"%s"}]}`, tokenPattern.FindString(string(b)))
	})
	path := "/v1/messages"
	code, out := send(t, f, path, `{"model":"alias","metadata":{"user_id":"alice@quietfield.dev"},"messages":[{"role":"user","content":"hello"}]}`, "x-api-key", "client-a-test")
	if code != 200 || !tokenPattern.MatchString(out) {
		t.Fatal(code, out)
	}
	for _, b := range []string{
		`{"messages":[{"role":"assistant","content":[{"type":"thinking","signature":"sig","thinking":"夜莺计划"}]}]}`,
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"phone":13800138000}}]}]}`,
		`{"messages":[{"role":"assistant","content":[{"type":"tool_use","input":{"alice@quietfield.dev":"team"}}]}]}`,
	} {
		n, _ := send(t, f, path, b, "x-api-key", "client-a-test")
		if n != 400 {
			t.Errorf("unrepresentable value accepted: %d", n)
		}
	}
	if f.requests.Load() != 1 {
		t.Fatalf("unexpected forwarded requests: %d", f.requests.Load())
	}
}

func TestBuiltinSecretsAndPersonalData(t *testing.T) {
	vals := []string{"sk-proj-DemoTest12345678901234567890", "13800138000", "11010519491231002X", "4111 1111 1111 1111", "testSecret1234", "tokDemoPass123"}
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s := string(raw)
		for _, v := range vals {
			if strings.Contains(s, v) {
				t.Errorf("unmasked value %s", v)
			}
		}
		ps := tokenPattern.FindAllString(s, -1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s"}}]}`, strings.Join(ps, " "))
	})
	ask := strings.Join(vals[:4], ", ") + " DB_PASSWORD=" + vals[4] + " mongodb://u:" + vals[5] + "@db.local"
	code, out := send(t, f, "/v1/chat/completions", `{"model":"alias","messages":[{"role":"user","content":"`+ask+`"}]}`, "Authorization", "Bearer client-a-test")
	if code != 200 {
		t.Fatal(code, out)
	}
	check(t, out, vals...)
}

func TestBusinessInputInProviderTemplates(t *testing.T) {
	for _, tc := range []struct{ path, payload string }{
		{"/v1/messages", `{"model":"alias","messages":[{"role":"user","content":"use the example"}],"tools":[{"name":"save","input_schema":{"type":"object"},"input_examples":[{"name":"夜莺计划"}]}]}`},
		{"/v1/responses", `{"model":"alias","prompt":{"id":"pmpt_demo","variables":{"name":"夜莺计划"}}}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				body := received(r)
				tag := tokenPattern.FindString(body)
				if strings.Contains(body, term) || tag == "" {
					t.Error("provider received unmasked business input")
				}
				fmt.Fprintf(w, `{"output_text":"%s"}`, tag)
			})
			code, out := send(t, f, tc.path, tc.payload, "Authorization", "Bearer client-a-test")
			if code != http.StatusOK || !strings.Contains(out, term) {
				t.Fatal(code, out)
			}
		})
	}
}

func TestQuotedCredentialInText(t *testing.T) {
	const value = "demo secret, with spaces"
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		var input struct{ Input string }
		if err := json.Unmarshal([]byte(body), &input); err != nil {
			t.Error(err)
		}
		tag := tokenPattern.FindString(input.Input)
		if tag == "" || input.Input != `password="`+tag+`"` {
			t.Error("gateway did not mask the entire quoted credential")
		}
		fmt.Fprintf(w, `{"output_text":"%s"}`, tag)
	})
	code, out := ask(t, f, `password="`+value+`"`, "client-a-test")
	if code != http.StatusOK || !strings.Contains(out, value) {
		t.Fatal(code, out)
	}
}

func TestProtectLiteralTemplateIdentifier(t *testing.T) {
	const identifier = "{{ORDER_abcdefghijklmnop}}"
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		if strings.Contains(body, identifier) {
			t.Error("protected template identifier appeared at the provider")
		}
		fmt.Fprintf(w, `{"output_text":"%s"}`, tokenPattern.FindString(body))
	})
	config := settingsOf(t, f)
	config["policy"].(map[string]any)["words"] = []string{identifier}
	saveSettings(t, f, config)
	code, out := ask(t, f, identifier, "client-a-test")
	if code != http.StatusOK || !strings.Contains(out, identifier) {
		t.Fatal(code, out)
	}
}
