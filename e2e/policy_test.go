package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestBuiltinSecretsAndPersonalData(t *testing.T) {
	vals := []string{"sk-proj-DemoTest12345678901234567890", "13800138000", "11010519491231002X", "4111 1111 1111 1111", "pA55w0rd-test-value", "tokDemoPass123"}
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
