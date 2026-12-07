package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestModelRevision(t *testing.T) {
	result, err := exec.Command(os.Getenv("PAGOR_MASK_TEST_BINARY"), "-model-revision").Output()
	if err != nil || !regexp.MustCompile("^[0-9a-f]{40}\n$").Match(result) {
		t.Fatalf("invalid model revision: %q (%v)", result, err)
	}
}

func settingsOf(t *testing.T, f *fixture) map[string]any {
	t.Helper()
	b, e := os.ReadFile(f.configPath)
	if e != nil {
		t.Fatal(e)
	}
	var c map[string]any
	if e = json.Unmarshal(b, &c); e != nil {
		t.Fatal(e)
	}
	return c
}
func replaceSettings(t *testing.T, f *fixture, b []byte) {
	t.Helper()
	tmp := f.configPath + ".new"
	if e := os.WriteFile(tmp, b, 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Rename(tmp, f.configPath); e != nil {
		t.Fatal(e)
	}
}
func saveSettings(t *testing.T, f *fixture, c map[string]any) {
	t.Helper()
	b, e := json.Marshal(c)
	if e != nil {
		t.Fatal(e)
	}
	replaceSettings(t, f, b)
}
func ask(t *testing.T, f *fixture, txt, key string) (int, string) {
	t.Helper()
	b, _ := json.Marshal(map[string]string{"model": "alias", "input": txt})
	return send(t, f, "/v1/responses", string(b), "Authorization", "Bearer "+key)
}
func received(r *http.Request) string { b, _ := io.ReadAll(r.Body); return string(b) }
func TestReloadNextRequest(t *testing.T) {
	var prev atomic.Value
	seen := make(chan string, 10)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		seen <- wire
		p := tokenPattern.FindString(wire)
		if p != "" && prev.Load() == nil {
			prev.Store(p)
		}
		s, _ := prev.Load().(string)
		fmt.Fprintf(w, `{"output_text":"%s"}`, s)
	})
	if n, o := ask(t, f, term, "client-a-test"); n != 200 || !strings.Contains(o, term) {
		t.Fatal(n, o)
	}
	<-seen
	c := settingsOf(t, f)
	policy := c["policy"].(map[string]any)
	policy["words"] = []string{"银杏工程"}
	c["upstreams"].(map[string]any)["openai"].(map[string]any)["models"] = map[string]string{"alias": "changed-model"}
	saveSettings(t, f, c)
	if n, o := ask(t, f, "请看银杏工程", "client-a-test"); n != 200 || !strings.Contains(o, term) {
		t.Fatal("map lost on reload", n, o)
	}
	s := <-seen
	if strings.Contains(s, "银杏工程") || !strings.Contains(s, "{{TERM_") || !strings.Contains(s, "changed-model") {
		t.Fatal("next request missed edit", s)
	}
	for _, invalid := range []string{`{"policy":`, `{}`} {
		replaceSettings(t, f, []byte(invalid))
		if n, _ := ask(t, f, "请看银杏工程", "client-a-test"); n != 200 {
			t.Fatal(n)
		}
		if s := <-seen; strings.Contains(s, "银杏工程") {
			t.Fatal("invalid edit discarded policy")
		}
	}
	c["clients"] = map[string]string{"a": "PM_E2E_B"}
	saveSettings(t, f, c)
	if n, _ := ask(t, f, term, "client-a-test"); n != 401 {
		t.Fatal("revoked key", n)
	}
	if n, o := ask(t, f, "continue", "client-b-test"); n != 200 || !strings.Contains(o, term) {
		t.Fatal("same customer rotated credential", n, o)
	}
	<-seen
}
func TestModelFailureHoldsRequests(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	c := settingsOf(t, f)
	dir := t.TempDir()
	c["local_model"] = map[string]any{"directory": dir}
	saveSettings(t, f, c)
	for i := 0; i < 2; i++ {
		if i == 1 {
			for _, name := range []string{"model_int8.onnx", "model_int8.onnx_data", "tokenizer.json"} {
				if e := os.WriteFile(filepath.Join(dir, name), []byte("damaged"), 0600); e != nil {
					t.Fatal(e)
				}
			}
		}
		if n, o := ask(t, f, "联系人：张三", "client-a-test"); n != 503 || strings.Contains(o, "张三") {
			t.Fatal(n, o)
		}
	}
	if f.requests.Load() != 0 {
		t.Fatal("request left gateway without a usable model")
	}
	delete(c, "local_model")
	saveSettings(t, f, c)
	if n, _ := ask(t, f, "hello", "client-a-test"); n != 200 {
		t.Fatal(n)
	}
}
func TestAstrLinkModelRoundTrip(t *testing.T) {
	dir := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if dir == "" {
		t.Skip("make test-model runs inference with the pinned weights")
	}
	const name = "张三"
	seen := make(chan string, 8)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		seen <- wire
		fmt.Fprintf(w, `{"output_text":"%s"}`, tokenPattern.FindString(wire))
	})
	c := settingsOf(t, f)
	for _, enabled := range []bool{false, true, false} {
		if enabled {
			c["local_model"] = map[string]any{"directory": dir, "min_score": 0.8}
		} else {
			delete(c, "local_model")
		}
		saveSettings(t, f, c)
		n, o := ask(t, f, "联系人：张三，电话 13800138000，邮箱 zhangsan@example.com。", "client-a-test")
		if n != 200 {
			t.Fatal(n, o)
		}
		wire := <-seen
		if enabled {
			if strings.Contains(wire, name) || !strings.Contains(wire, "{{PERSON_") || !strings.Contains(o, name) {
				t.Fatal("real model round trip", wire, o)
			}
		} else if !strings.Contains(wire, name) {
			t.Fatal("disabled model replaced unlisted name")
		}
	}
}

func TestReloadDuringStream(t *testing.T) {
	release := make(chan struct{})
	arrived := make(chan struct{})
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		token := tokenPattern.FindString(wire)
		if token == "" {
			t.Error("expected masked request")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", token[:8])
		w.(http.Flusher).Flush()
		close(arrived)
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\n", token[8:])
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	var once sync.Once
	resume := func() { once.Do(func() { close(release) }) }
	defer resume()
	type answer struct {
		body string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		req, err := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"夜莺计划","stream":true}`))
		if err != nil {
			done <- answer{"", err}
			return
		}
		req.Header.Set("Authorization", "Bearer client-a-test")
		req.Header.Set("Content-Type", "application/json")
		res, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
		if err != nil {
			done <- answer{"", err}
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		done <- answer{string(b), err}
	}()
	select {
	case <-arrived:
	case <-time.After(4 * time.Second):
		t.Fatal("stream did not start")
	}
	c := settingsOf(t, f)
	c["clients"] = map[string]string{"b": "PM_E2E_B"}
	saveSettings(t, f, c)
	if n, _ := ask(t, f, term, "client-a-test"); n != 401 {
		t.Fatal("revocation did not take effect during stream", n)
	}
	resume()
	out := <-done
	if out.err != nil || !strings.Contains(out.body, term) || strings.Contains(out.body, "{{") {
		t.Fatal("in-flight stream lost its mapping", out)
	}
}

func TestAstrLinkOverlapAndToolArguments(t *testing.T) {
	dir := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if dir == "" {
		t.Skip("make test-model supplies the pinned weights")
	}
	const text = "联系人：张三，电话 13800138000，邮箱 zhangsan@example.com。"
	observed := make(chan string, 1)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		observed <- wire
		var m struct {
			Input []struct {
				Arguments string `json:"arguments"`
			} `json:"input"`
		}
		if json.Unmarshal([]byte(wire), &m) != nil || len(m.Input) != 1 {
			t.Error("invalid request")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{"output": []any{map[string]any{"type": "function_call", "name": "save", "arguments": m.Input[0].Arguments}}})
	})
	c := settingsOf(t, f)
	c["local_model"] = map[string]any{"directory": dir}
	c["policy"].(map[string]any)["words"] = []string{"联系人：张"}
	saveSettings(t, f, c)
	inner, _ := json.Marshal(map[string]string{"message": text})
	body, _ := json.Marshal(map[string]any{"model": "alias", "input": []any{map[string]any{"type": "function_call", "call_id": "call_1", "name": "save", "arguments": string(inner)}}})
	n, out := send(t, f, "/v1/responses", string(body), "Authorization", "Bearer client-a-test")
	if n != 200 {
		t.Fatal(n, out)
	}
	if wire := <-observed; strings.Contains(wire, "三") || strings.Contains(wire, "联系人") {
		t.Fatal("overlapping rules exposed part of model span", wire)
	}
	if !strings.Contains(out, text) {
		t.Fatal("tool args not restored", out)
	}
}
