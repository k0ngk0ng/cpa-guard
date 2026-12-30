package e2e

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const term = "夜莺计划"
const email = "alice@quietfield.dev"
const secret = "pA55w0rd-test-value"

var tokenPattern = regexp.MustCompile(`\{\{[A-Z][A-Z_0-9]*_[a-z2-7]{8,16}\}\}`)

type fixture struct {
	url        string
	configPath string
	logPath    string
	requests   atomic.Int32
}

func start(t *testing.T, serve http.HandlerFunc) *fixture {
	t.Helper()
	return startGuard(t, serve, true, "")
}

func startGuard(t *testing.T, serve http.HandlerFunc, masking bool, acl string) *fixture {
	t.Helper()
	return startGuardAt(t, serve, masking, acl, "")
}

func startGuardAt(t *testing.T, serve http.HandlerFunc, masking bool, acl, override string, extraEnv ...string) *fixture {
	t.Helper()
	f := &fixture{}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { f.requests.Add(1); serve(w, r) }))
	t.Cleanup(origin.Close)
	base := origin.URL + "/up"
	dir := t.TempDir()
	config := map[string]any{"policy": map[string]any{"words": []string{term, "quill\"desk", "Blue Olives"}, "ignore_case": true, "rules": []any{map[string]any{"kind": "DENIED", "pattern": "HOLD-[0-9]+", "action": "block"}, map[string]any{"kind": "PROJECT", "pattern": "Internal#[0-9]+"}}}}
	name := "config.json"
	if masking {
		name = "mask.json"
	}
	if override != "" {
		name = override
	}
	path := filepath.Join(dir, name)
	f.configPath = path
	b, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	exe := os.Getenv("CPA_GUARD_TEST_BINARY")
	if exe == "" {
		t.Fatal("run make test-e2e")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(exe)
	cmd.Dir = dir
	maskPath := ""
	if masking && override != "" {
		maskPath = path
	}
	aclPath := ""
	if acl != "" {
		aclPath = filepath.Join(dir, "model-acl.toml")
		if err := os.WriteFile(aclPath, []byte(acl), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd.Env = append(os.Environ(), "PAGOR_MASK_SEED=mock-seed-with-at-least-thirty-two-bytes", "PM_E2E_NEXT_SEED=another-seed-with-at-least-thirty-two-bytes", "CPA_API_KEY=", "PM_E2E_ADMIN=admin-test-password", "LISTEN_ADDR="+address, "UPSTREAM_URL="+base, "MASK_CONFIG_FILE="+maskPath, "MASK_ENABLED="+strconv.FormatBool(masking), "MODEL_ACL_FILE="+aclPath, "BODY_DIR="+dir, "MAX_ATTEMPTS=3", "INITIAL_BACKOFF_MS=0", "MAX_BACKOFF_MS=0", "RETRY_429_ENABLED=false", "METRICS_ENABLED=false")
	cmd.Env = append(cmd.Env, extraEnv...)
	stdout, err := os.Create(filepath.Join(dir, "stdout.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stdout.Close() })
	cmd.Stdout = stdout
	f.logPath = filepath.Join(dir, "stderr.log")
	stderr, err := os.Create(f.logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stderr.Close() })
	cmd.Stderr = stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		raw, _ := os.ReadFile(f.logPath)
		if s := string(raw); strings.Contains(s, "DATA RACE") || strings.Contains(s, term) || strings.Contains(s, email) || strings.Contains(s, secret) {
			t.Error("unsafe stderr or data race", s)
		}
	})
	f.url = "http://" + address
	deadline := time.Now().Add(10 * time.Second)
	for {
		res, err := (&http.Client{Timeout: time.Second}).Get(f.url + "/healthz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				break
			}
		}
		if time.Now().After(deadline) {
			log, _ := os.ReadFile(f.logPath)
			t.Fatalf("guard startup timeout: %s", log)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return f
}

func send(t *testing.T, f *fixture, path, body, header, key string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("POST", f.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if header != "" {
		req.Header.Set(header, key)
	}
	res, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(b)
}

func check(t *testing.T, got string, parts ...string) {
	t.Helper()
	for _, s := range parts {
		if !strings.Contains(got, s) {
			t.Errorf("missing %q in %s", s, got)
		}
	}
}

func TestProviderRoundTrip(t *testing.T) {
	for _, tc := range []struct{ name, path, header, key, bodyPart, reply string }{
		{"chat", "/v1/chat/completions", "Authorization", "Bearer client-a-test", `"messages":[{"role":"user","content":"TEXT"}]`, `{"choices":[{"message":{"role":"assistant","content":"WIRE"}}]}`},
		{"responses", "/v1/responses", "Authorization", "Bearer client-a-test", `"input":"TEXT"`, `{"output":[{"type":"message","content":[{"type":"output_text","text":"WIRE"}]}]}`},
		{"messages", "/v1/messages", "x-api-key", "client-a-test", `"messages":[{"role":"user","content":"TEXT"}],"max_tokens":20`, `{"content":[{"type":"text","text":"WIRE"}]}`},
		{"gemini", "/v1beta/models/alias:generateContent", "x-goog-api-key", "client-a-test", `"contents":[{"role":"user","parts":[{"text":"TEXT"}]}]`, `{"candidates":[{"content":{"parts":[{"text":"WIRE"}]}}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var previous string
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				s := string(b)
				for _, v := range []string{term, email, secret, "Internal#725"} {
					if strings.Contains(s, v) {
						t.Error("raw value at upstream", v)
					}
				}
				if !json.Valid(b) {
					t.Error("invalid upstream JSON")
				}
				if !strings.HasPrefix(r.URL.Path, "/up/") || strings.Contains(r.URL.RawQuery, "client-") {
					t.Error("wrong target", r.URL)
				}
				switch tc.name {
				case "gemini":
					if r.URL.Path != "/up/v1beta/models/alias:generateContent" || r.Header.Get("x-goog-api-key") != "client-a-test" {
						t.Error("wrong Gemini upstream")
					}
				case "messages":
					if r.Header.Get("x-api-key") != "client-a-test" {
						t.Error("wrong Anthropic key")
					}
				default:
					if r.Header.Get("Authorization") != "Bearer client-a-test" {
						t.Error("wrong OpenAI key")
					}
				}
				if tc.name != "gemini" {
					check(t, s, `"model":"alias"`)
				}
				tags := tokenPattern.FindAllString(s, -1)
				if len(tags) < 4 {
					t.Errorf("only %v in %s", tags, s)
				}
				wire := strings.Join(tags, " ")
				if previous != "" && previous != wire {
					t.Error("unstable history")
				}
				previous = wire
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, strings.Replace(tc.reply, "WIRE", wire, 1))
			})
			for range 2 {
				b := "{" + strings.Replace(tc.bodyPart, "TEXT", term+" "+email+" DB_PASSWORD="+secret+" Internal#725", 1)
				if tc.name != "gemini" {
					b += `,"model":"alias"`
				}
				status, reply := send(t, f, tc.path, b+"}", tc.header, tc.key)
				if status != 200 || !json.Valid([]byte(reply)) {
					t.Fatal(status, reply)
				}
				check(t, reply, term, email, secret, "Internal#725")
			}
		})
	}
}

func TestLegacyMaskDenialsContinueUpstream(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) })
	config := settingsOf(t, f)
	config["policy"].(map[string]any)["allow_attachments"] = false
	saveSettings(t, f, config)
	for _, tc := range []struct {
		path, body, key string
		status          int
	}{
		{"/v1/chat/completions", `{"messages":[]}`, "", 200},
		{"/v1/chat/completions", `{"input":`, "client-a-test", 200},
		{"/v1/chat/completions", `{"input":"HOLD-945","model":"alias"}`, "client-a-test", 200},
		{"/v1/responses", `{"input":[{"type":"input_image","image_url":"data:image/png;base64,AA=="}]}`, "client-a-test", 200},
		{"/v1/files", `{}`, "client-a-test", 200},
		{"/v1/responses", strings.Repeat(" ", (8<<20)+1), "client-a-test", 200},
	} {
		status, _ := send(t, f, tc.path, tc.body, "Authorization", "Bearer "+tc.key)
		if status != tc.status {
			t.Errorf("%s got %d want %d", tc.path, status, tc.status)
		}
	}
	if f.requests.Load() != 6 {
		t.Error("mask interrupted forwarding")
	}
}

func TestTenantAndHistory(t *testing.T) {
	var saved string
	var step atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch step.Add(1) {
		case 1:
			saved = tokenPattern.FindString(string(b))
			if saved == "" {
				t.Error("missing placeholder")
			}
		case 2:
			if strings.Contains(string(b), secret) || !strings.Contains(string(b), saved) {
				t.Error("history sent in plain text")
			}
		}
		fmt.Fprintf(w, `{"choices":[{"message":{"content":"%s"}}]}`, saved)
	})
	path := "/v1/chat/completions"
	for i, in := range []string{"DB_PASSWORD=" + secret, "the value was " + secret, "repeat prior answer", "repeat prior answer"} {
		key := "client-a-test"
		if i == 2 {
			key = "client-b-test"
		}
		code, out := send(t, f, path, `{"model":"alias","messages":[{"role":"user","content":"`+in+`"}]}`, "Authorization", "Bearer "+key)
		if code != 200 {
			t.Fatal(code, out)
		}
		if i == 2 {
			if strings.Contains(out, secret) {
				t.Fatal("cross-client disclosure")
			}
			check(t, out, "{{")
		} else {
			check(t, out, secret)
		}
	}
}

func TestStreams(t *testing.T) {
	for _, proto := range []string{"chat", "responses", "anthropic", "gemini"} {
		t.Run(proto, func(t *testing.T) {
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				p := tokenPattern.FindString(string(b))
				if len(p) < 12 {
					t.Error("not masked")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fl := w.(http.Flusher)
				for i, s := range []string{p[:4], p[4:12], p[12:]} {
					var v any
					switch proto {
					case "chat":
						v = map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": s}}}}
					case "responses":
						v = map[string]any{"type": "response.output_text.delta", "output_index": 0, "content_index": 0, "delta": s}
					case "anthropic":
						v = map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": s}}
					case "gemini":
						v = map[string]any{"candidates": []any{map[string]any{"index": 0, "content": map[string]any{"parts": []any{map[string]any{"text": s}}}}}}
					}
					j, _ := json.Marshal(v)
					fmt.Fprintf(w, "data: %s\r\n\r\n", j)
					fl.Flush()
					if i == 0 {
						fmt.Fprint(w, ": keepalive\n\n")
						fl.Flush()
					}
				}
				if proto == "chat" {
					fmt.Fprint(w, "data: [DONE]\n\n")
				}
			})
			path := map[string]string{"chat": "/v1/chat/completions", "responses": "/v1/responses", "anthropic": "/v1/messages", "gemini": "/v1beta/models/alias:streamGenerateContent?alt=sse"}[proto]
			code, out := send(t, f, path, streamInput(proto, term), "Authorization", "Bearer client-a-test")
			if code != 200 || strings.Contains(out, "{{") {
				t.Fatal(code, out)
			}
			check(t, out, term, ": keepalive")
			if proto == "chat" {
				check(t, out, "[DONE]")
			}
		})
	}
}

func TestToolArgumentsAndSchema(t *testing.T) {
	literal := "quill\"desk"
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var req struct {
			Messages []struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
			Tools []struct {
				Function struct {
					Name, Description string
					Parameters        struct{ Properties map[string]any }
				}
			}
		}
		if err := json.Unmarshal(b, &req); err != nil {
			t.Error(err)
			return
		}
		fn := req.Tools[0].Function
		if fn.Name != "Blue Olives" || fn.Parameters.Properties["Blue Olives"] == nil || strings.Contains(fn.Description, term) {
			t.Error("tool schema corrupted or description exposed")
		}
		args := req.Messages[0].ToolCalls[0].Function.Arguments
		if !json.Valid([]byte(args)) || !strings.Contains(args, "quill") || tokenPattern.MatchString(args) {
			t.Errorf("tool arguments differ from the Magpie reference: %s", args)
		}
		wire, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"tool_calls": []any{map[string]any{"type": "function", "function": map[string]any{"name": "Blue Olives", "arguments": args}}}}}}})
		w.Header().Set("Content-Type", "application/json")
		w.Write(wire)
	})
	body := `{"model":"alias","messages":[{"role":"assistant","tool_calls":[{"id":"call_1","type":"function","function":{"name":"Blue Olives","arguments":"{\"name\":\"quill\\\"desk\"}"}}]}],"tools":[{"type":"function","function":{"name":"Blue Olives","description":"夜莺计划","parameters":{"type":"object","properties":{"Blue Olives":{"type":"string"}}}}}]}`
	code, out := send(t, f, "/v1/chat/completions", body, "Authorization", "Bearer client-a-test")
	var decoded struct {
		Choices []struct {
			Message struct {
				Tools []struct{ Function struct{ Arguments string } } `json:"tool_calls"`
			}
		}
	}
	if code != 200 || json.Unmarshal([]byte(out), &decoded) != nil || len(decoded.Choices) == 0 {
		t.Fatal(code, out)
	}
	var obj map[string]string
	if err := json.Unmarshal([]byte(decoded.Choices[0].Message.Tools[0].Function.Arguments), &obj); err != nil || obj["name"] != literal {
		t.Fatal("bad inner JSON", out)
	}
}

func TestUpstreamFailure(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.Header().Set("X-Error-Reason", "private upstream reason")
		w.WriteHeader(429)
		fmt.Fprint(w, "internal vendor-test-key")
	})
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"hi"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-a-test")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 429 || string(out) != genericLimitBody || res.Header.Get("X-Error-Reason") != "" || res.Header.Get("Retry-After") != "" || f.requests.Load() != 1 {
		t.Fatal(res.StatusCode, string(out), err)
	}
}

func streamInput(proto, text string) string {
	m := map[string]any{"model": "alias", "stream": true}
	switch proto {
	case "responses":
		m["input"] = text
	case "gemini":
		m = map[string]any{"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]string{"text": text}}}}}
	default:
		m["messages"] = []map[string]string{{"role": "user", "content": text}}
		if proto == "anthropic" {
			m["max_tokens"] = 256
		}
	}
	raw, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(raw)
}
