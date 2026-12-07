package e2e

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCPAProxyRoundTrip(t *testing.T) {
	exe := os.Getenv("PAGOR_MASK_TEST_CPA")
	if exe == "" {
		t.Skip("set PAGOR_MASK_TEST_CPA to the cpa-guard executable")
	}
	raw, err := os.ReadFile("../config.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var example map[string]any
	if err := json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	service := example["upstreams"].(map[string]any)["openai"].(map[string]any)
	if service["base_url"] != "http://127.0.0.1:8217" || service["key_env"] != "CPA_API_KEY" {
		t.Fatal("example must target the CPA guard with its upstream credential")
	}
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		token := tokenPattern.FindString(wire)
		if token == "" || strings.Contains(wire, term) || r.Header.Get("Authorization") != "Bearer vendor-test-key" {
			t.Error("upstream did not receive the masked request and expected CPA credential")
		}
		if fwd := r.URL.Path; fwd != "/up/v1/responses" {
			t.Errorf("unexpected upstream path %s", fwd)
		}
		fmt.Fprintf(w, `{"output_text":"%s"}`, token)
	})
	config := settingsOf(t, f)
	target := config["upstreams"].(map[string]any)["openai"].(map[string]any)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(exe)
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "LISTEN_ADDR="+address, "UPSTREAM_URL="+target["base_url"].(string), "BODY_DIR="+filepath.Join(cmd.Dir, "tmp"), "MODEL_ACL_FILE=")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	url := "http://" + address
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(8 * time.Second)
	for {
		res, err := client.Get(url + "/healthz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("CPA guard failed to become ready")
		}
		time.Sleep(20 * time.Millisecond)
	}
	target["base_url"] = url
	saveSettings(t, f, config)
	code, out := ask(t, f, term, "client-a-test")
	if code != http.StatusOK || !strings.Contains(out, term) || f.requests.Load() != 1 {
		t.Fatalf("CPA round trip failed: status %d, response %s", code, out)
	}
}
