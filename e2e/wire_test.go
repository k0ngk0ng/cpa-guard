package e2e

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestStreamingToolArgumentsArriveBeforeCompletion(t *testing.T) {
	for _, api := range []string{"chat", "anthropic", "responses"} {
		t.Run(api, func(t *testing.T) {
			release := make(chan struct{})
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				token := tokenPattern.FindString(string(b))
				if len(token) < 4 {
					t.Error("missing token")
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				pieces := []string{`{"name":"` + token[:3], token[3:] + `"}`}
				for _, s := range pieces {
					var v any
					switch api {
					case "chat":
						v = map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": s}}}}}}}
					case "anthropic":
						v = map[string]any{"type": "content_block_delta", "index": 2, "delta": map[string]any{"type": "input_json_delta", "partial_json": s}}
					case "responses":
						v = map[string]any{"type": "response.function_call_arguments.delta", "output_index": 1, "item_id": "fc_1", "delta": s}
					}
					raw, _ := json.Marshal(v)
					fmt.Fprintf(w, "data: %s\n\n", raw)
					w.(http.Flusher).Flush()
				}
				select {
				case <-release:
				case <-r.Context().Done():
				case <-time.After(6 * time.Second):
					t.Error("client could not consume stream incrementally")
				}
			})
			defer close(release)
			path := map[string]string{"chat": "/v1/chat/completions", "anthropic": "/v1/messages", "responses": "/v1/responses"}[api]
			req, _ := http.NewRequest("POST", f.url+path, strings.NewReader(streamInput(api, "quill\"desk")))
			req.Header.Set("Authorization", "Bearer client-a-test")
			req.Header.Set("Content-Type", "application/json")
			res, err := (&http.Client{Timeout: 4 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			sc := bufio.NewScanner(res.Body)
			var joined string
			for sc.Scan() {
				line := sc.Text()
				if !strings.HasPrefix(line, "data: ") {
					continue
				}
				var v map[string]any
				if err = json.Unmarshal([]byte(line[6:]), &v); err != nil {
					t.Fatal(err)
				}
				switch api {
				case "chat":
					joined += v["choices"].([]any)[0].(map[string]any)["delta"].(map[string]any)["tool_calls"].([]any)[0].(map[string]any)["function"].(map[string]any)["arguments"].(string)
				case "anthropic":
					joined += v["delta"].(map[string]any)["partial_json"].(string)
				case "responses":
					joined += v["delta"].(string)
				}
				if json.Valid([]byte(joined)) {
					var arg map[string]string
					json.Unmarshal([]byte(joined), &arg)
					if arg["name"] != "quill\"desk" {
						t.Fatalf("incorrect argument %s", joined)
					}
					return
				}
			}
			t.Fatalf("did not receive valid arguments before completion: %s %v", joined, sc.Err())
		})
	}
}

func TestProtocolFieldsAndSensitiveKeys(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s := string(b)
		if strings.Contains(s, email) || strings.Contains(s, "Internal#817") || strings.Count(s, term) != 1 {
			t.Errorf("unexpected protected payload %s", s)
		}
		check(t, s, `"id":"夜莺计划"`)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	})
	code, reply := send(t, f, "/v1/messages", `{"model":"alias","messages":[{"role":"assistant","content":[{"type":"tool_use","id":"夜莺计划","name":"run","input":{"id":"alice@quietfield.dev","name":"Internal#817"}}]}],"tools":[{"name":"run","input_schema":{"type":"object","properties":{"type":{"type":"string","description":"alice@quietfield.dev"}}}}]}`, "x-api-key", "client-a-test")
	if code != 200 {
		t.Fatal(code, reply)
	}
}

func TestCompletedStreamToolArguments(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		token := tokenPattern.FindString(received(r))
		if token == "" {
			t.Error("missing masked request value")
			return
		}
		args := `{"name":"` + token + `"}`
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range []map[string]any{
			{"type": "response.function_call_arguments.done", "arguments": args},
			{"type": "response.output_item.done", "item": map[string]string{"type": "function_call", "arguments": args}},
		} {
			data, err := json.Marshal(event)
			if err != nil {
				t.Error(err)
				return
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
		}
	})
	code, out := send(t, f, "/v1/responses", streamInput("responses", `quill"desk`), "Authorization", "Bearer client-a-test")
	if code != http.StatusOK {
		t.Fatal(code, out)
	}
	var count int
	for line := range strings.SplitSeq(out, "\n") {
		raw, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var event struct {
			Arguments string
			Item      struct{ Arguments string }
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		args := event.Arguments
		if args == "" {
			args = event.Item.Arguments
		}
		var values map[string]string
		if err := json.Unmarshal([]byte(args), &values); err != nil || values["name"] != `quill"desk` {
			t.Errorf("invalid completed tool arguments: %q", args)
		}
		count++
	}
	if count != 2 {
		t.Errorf("received %d completed events", count)
	}
}
