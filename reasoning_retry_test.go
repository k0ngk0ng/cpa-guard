package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestReasoningStreamHTTP(t *testing.T) {
	frame := func(v any) string { b, _ := json.Marshal(v); return "data: " + string(b) + "\n\n" }
	added := func(index int, id, kind string) string {
		return frame(map[string]any{"type": "response.output_item.added", "output_index": index, "item": map[string]any{"id": id, "type": kind}})
	}
	reasoningEvent := func(kind string) string {
		return frame(map[string]any{"type": kind, "output_index": 0, "item_id": "r1", "text": strings.Repeat("x", 18000)})
	}
	done := frame(map[string]any{"type": "response.output_item.done", "output_index": 0, "item": map[string]any{"id": "r1", "type": "reasoning"}})
	reasoning := added(0, "r1", "reasoning")
	for _, kind := range []string{"response.reasoning_summary_part.added", "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.done", "response.reasoning_text.delta", "response.reasoning_text.done"} {
		reasoning += reasoningEvent(kind)
	}
	reasoning += done + added(1, "r2", "reasoning")
	failure := frame(map[string]any{"type": "response.failed", "response": map[string]any{"error": map[string]any{"code": "server_is_overloaded"}}})
	success := "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"output\":[]}}\n\n"
	for _, tc := range []struct {
		name, limit, first string
		disabled, exhaust  bool
		want               int
	}{
		{"reasoning_over_64k_retry", "", reasoning + failure, false, false, 2},
		{"server_error_retry", "", reasoning + strings.ReplaceAll(failure, "server_is_overloaded", "server_error"), false, false, 2},
		{"configured_64k_passthrough", "65536", reasoning + failure, false, false, 1},
		{"reasoning_success", "", reasoning + success, false, false, 1},
		{"reasoning_eof", "", reasoning, false, false, 1},
		{"disabled", "", reasoning + failure, true, false, 1},
		{"exhausted", "", reasoning + failure, false, true, 3},
		{"text_commits_stream", "", reasoning + added(2, "m1", "message") + failure, false, false, 1},
		{"complete_tool_commits_stream", "", reasoning + added(2, "t1", "function_call") + "data: {\"type\":\"response.function_call_arguments.done\"}\n\n" + failure, false, false, 1},
		{"orphan_reasoning_event", "", reasoningEvent("response.reasoning_summary_text.delta") + failure, false, false, 1},
		{"orphan_reasoning_done", "", done + failure, false, false, 1},
		{"unknown_reasoning_event", "", added(0, "r1", "reasoning") + reasoningEvent("response.reasoning_unknown") + failure, false, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STREAM_RETRY_BUFFER_BYTES", tc.limit)
			loaded, err := loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			if tc.limit == "" && loaded.StreamRetryBufferBytes != 1<<20 {
				t.Fatalf("default limit=%d", loaded.StreamRetryBufferBytes)
			}
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != "request" {
					t.Error("request body changed")
				}
				n := calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				if n == 1 || tc.exhaust {
					io.WriteString(w, tc.first)
				} else {
					io.WriteString(w, success)
				}
			}))
			defer upstream.Close()
			cfg := testConfig(t, upstream.URL)
			cfg.StreamRetryBufferBytes = loaded.StreamRetryBufferBytes
			cfg.MaxAttempts = 3
			if tc.disabled {
				cfg.RetryKeys = map[string]bool{}
			}
			guard := httptest.NewServer(newProxy(cfg))
			defer guard.Close()
			res, err := http.Post(guard.URL+"/v1/responses", "application/json", strings.NewReader("request"))
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			wantBody := tc.first
			if tc.want == 2 {
				wantBody = success
			}
			if int(calls.Load()) != tc.want || res.StatusCode != 200 || string(body) != wantBody {
				t.Fatalf("attempts=%d want=%d, status=%d, response_matches=%v", calls.Load(), tc.want, res.StatusCode, string(body) == wantBody)
			}
		})
	}
}

func TestStreamRetryBufferConfigInvalid(t *testing.T) {
	for _, value := range []string{"0", "-1", "invalid", "67108865"} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("STREAM_RETRY_BUFFER_BYTES", value)
			if _, err := loadConfig(); err == nil {
				t.Fatal("expected invalid buffer limit rejection")
			}
		})
	}
}
