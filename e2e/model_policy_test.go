package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func modelAsk(t *testing.T, f *fixture, input string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(fmt.Sprintf(`{"model":"alias","input":%q}`, input)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer model-policy-key")
	res, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body), res.Header.Get("X-Cpa-Guard-Mask-Model")
}

func TestModelAutoUnavailableUsesRules(t *testing.T) {
	seen := make(chan string, 1)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		seen <- wire
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, wire)
	})
	config := settingsOf(t, f)
	config["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "auto"}
	saveSettings(t, f, config)
	n, out, state := modelAsk(t, f, "mail "+email)
	if n != 200 || !strings.Contains(out, email) || state != "unavailable" {
		t.Fatal("automatic model failure did not preserve rule protection", n, out, state)
	}
	if wire := <-seen; strings.Contains(wire, email) {
		t.Fatal("rule match left unmasked during model failure", wire)
	}
}

func TestMagpieUninstalledAutoModelMatchesRulesOnly(t *testing.T) {
	seen := make(chan []byte, 2)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := []byte(received(r))
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		w.Write(body)
	})
	config := settingsOf(t, f)
	input := `{"model":"alias","input":"请通知小王，联系老李，负责人张先生，客户王小明。"}`
	config["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "auto"}
	saveSettings(t, f, config)
	if n, out := send(t, f, "/v1/responses", input, "Authorization", "Bearer unavailable-model-key"); n != 200 {
		t.Fatal(n, out)
	}
	withMissingModel := <-seen
	delete(config, "local_model")
	saveSettings(t, f, config)
	if n, out := send(t, f, "/v1/responses", input, "Authorization", "Bearer rules-only-key"); n != 200 {
		t.Fatal(n, out)
	}
	withoutModel := <-seen
	if canonicalParity(t, withMissingModel, true) != canonicalParity(t, withoutModel, true) {
		t.Fatalf("uninstalled automatic model changed Magpie's rule-only output: %s / %s", withMissingModel, withoutModel)
	}
}

func TestAstrLinkBoundedWaitAndBackgroundCache(t *testing.T) {
	directory := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if directory == "" {
		t.Skip("make test-model supplies the pinned weights")
	}
	cache := t.TempDir()
	seen := make(chan string, 128)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		seen <- wire
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, wire)
	})
	config := settingsOf(t, f)
	config["local_model"] = map[string]any{"directory": directory, "mode": "auto", "wait_ms": 1, "cache_directory": cache}
	saveSettings(t, f, config)
	input := strings.Repeat("联系人张三住在上海市徐汇区漕溪北路，请核对项目记录并保护个人信息。", 80) + " mail " + email
	began := time.Now()
	n, out, state := modelAsk(t, f, input)
	if n != 200 || !strings.Contains(out, email) || state != "partial" || time.Since(began) > 2*time.Second {
		t.Fatal("uncached text ignored its model wait budget", n, state, time.Since(began))
	}
	if wire := <-seen; strings.Contains(wire, email) {
		t.Fatal("partial inference bypassed rules")
	}
	deadline := time.Now().Add(time.Minute)
	for state != "complete" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		n, out, state = modelAsk(t, f, input)
		<-seen
		if n != 200 {
			t.Fatal("background inference blocked a request", n, out)
		}
	}
	if state != "complete" || !strings.Contains(out, "张三") {
		t.Fatal("background chunks were not cached for following requests", state)
	}
	deadline = time.Now().Add(4 * time.Second)
	var files []string
	for time.Now().Before(deadline) {
		files, _ = filepath.Glob(filepath.Join(cache, "*.bin"))
		if len(files) > 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(files) != 1 {
		t.Fatal("model cache was not persisted", files)
	}
	raw, err := os.ReadFile(files[0])
	if err != nil || strings.Contains(string(raw), "张三") || strings.Contains(string(raw), email) || strings.Contains(string(raw), "漕溪北路") {
		t.Fatal("persistent inference cache contains source text", err)
	}
}

func TestMagpieDisabledCategoriesDoNotInvokeModel(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		if !strings.Contains(body, email) || !strings.Contains(body, "pA55w0rd-test-value") {
			t.Error("disabled categories changed the input")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	config := settingsOf(t, f)
	config["policy"] = map[string]any{"secrets": false, "personal": false, "words": []string{}}
	config["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "strict"}
	saveSettings(t, f, config)
	n, out, state := modelAsk(t, f, "DB_PASSWORD=pA55w0rd-test-value mail "+email)
	if n != 200 || state != "off" || !strings.Contains(out, email) || f.requests.Load() != 1 {
		t.Fatal(n, out, state, f.requests.Load())
	}
}

func TestMagpieShortTextDoesNotInvokeModel(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	config := settingsOf(t, f)
	config["local_model"] = map[string]any{"directory": t.TempDir(), "mode": "strict"}
	saveSettings(t, f, config)
	n, out, state := modelAsk(t, f, "hi")
	if n != 200 || !strings.Contains(out, "hi") || state != "off" {
		t.Fatal("short text invoked the model", n, out, state)
	}
}

func TestAstrLinkMissingModelRecoversAfterInstall(t *testing.T) {
	directory := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if directory == "" {
		t.Skip("make test-model supplies the pinned weights")
	}
	installed := t.TempDir()
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, received(r))
	})
	config := settingsOf(t, f)
	config["local_model"] = map[string]any{"directory": installed, "mode": "strict"}
	saveSettings(t, f, config)
	n, _, state := modelAsk(t, f, "mail "+email)
	if n != 200 || state != "unavailable" {
		t.Fatal("missing strict model did not fall back to rules", n, state)
	}
	for _, name := range []string{"model_int8.onnx", "model_int8.onnx_data", "tokenizer.json"} {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(installed, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	n, out, state := modelAsk(t, f, "installed model: mail "+email)
	if n != 200 || state != "complete" || !strings.Contains(out, email) {
		t.Fatal("installed model remained behind a failure backoff", n, state, out)
	}
}
