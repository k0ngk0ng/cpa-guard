package e2e

import (
	"bytes"
	"compress/gzip"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
	"golang.org/x/net/websocket"
)

const quotaAdmin = "[mask]\nenabled=false\nadmin_key='admin-test-password'"
const quotaKey = "sk-first-private-quota-9381"

func allocateQuota(t *testing.T, f *fixture, amount int64) (keyItem, string) {
	t.Helper()
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": amount}, csrf); n != 200 {
		t.Fatal("allocating token quota", n)
	}
	return checkQuota(t, f, amount, 0), csrf
}

func checkQuota(t *testing.T, f *fixture, amount, used int64) keyItem {
	t.Helper()
	items, _ := listedKeys(t, f)
	for _, item := range items {
		if item.MaskedKey != "sk-f****9381" || item.TokenQuota == 0 && item.TokensUsed == 0 {
			continue
		}
		if item.TokenLimit != amount || item.TokensUsed != used || amount > 0 && (item.TokenQuota+item.TokenTopUp != amount || item.TokensRemaining == nil || *item.TokensRemaining != max(0, amount-used)) || amount == 0 && item.TokensRemaining != nil {
			t.Fatalf("want quota=%d used=%d, got %+v", amount, used, item)
		}
		return item
	}
	t.Fatal("quota key missing")
	return keyItem{}
}

func TestTokenQuotaFinalResponseOnly(t *testing.T) {
	var attempts atomic.Int32
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.Contains(wire, "error"):
			w.WriteHeader(400)
			fmt.Fprint(w, `{"usage":{"total_tokens":100}}`)
		case strings.Contains(wire, "missing"):
			fmt.Fprint(w, `{"output":[{"usage":{"total_tokens":100}}]}`)
		case strings.Contains(wire, "malformed"):
			fmt.Fprint(w, `{"usage":{"total_tokens":-100}}`)
		default:
			switch attempts.Add(1) {
			case 1:
				w.WriteHeader(503)
				fmt.Fprint(w, `{"usage":{"total_tokens":100}}`)
			case 2:
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\"},\"usage\":{\"total_tokens\":100}}}\n\n")
			default:
				if strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
					t.Error("lost masking")
				}
				fmt.Fprintf(w, `{"output_text":%q,"usage":{"total_tokens":7}}`, tokenPattern.FindString(wire))
			}
		}
	})
	monitored(t, f)
	allocateQuota(t, f, 7)
	for _, tc := range []struct {
		input  string
		status int
	}{{"error", 400}, {"malformed", 200}, {"missing", 200}} {
		if n, _ := ask(t, f, tc.input, quotaKey); n != tc.status {
			t.Fatal(tc.input, n)
		}
	}
	checkQuota(t, f, 7, 0)
	_, feed := guardFeed(t, f, `{"pageSize":1}`, true)
	check(t, feed.RowsHTML, "未获取 Token 用量")
	if n, out := ask(t, f, term, quotaKey); n != 200 || !strings.Contains(out, term) || attempts.Load() != 3 {
		t.Fatal("final retry or restoration", n, out, attempts.Load())
	}
	checkQuota(t, f, 7, 7)
	expectQuotaRejection(t, f)
}

func TestTokenQuotaLiveStream(t *testing.T) {
	resume, finish := make(chan struct{}), make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(resume) }) }
	defer release()
	defer close(finish)
	const first = "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n"
	const last = "data: {\"choices\":[],\"usage\":{\"total_tokens\":10}}\n\ndata: {\"usage\":{\"total_tokens\":10}}\n\ndata: [DONE]\n\n"
	f := startUnified(t, "[guard]\nmemory_body_bytes=1\n"+quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			StreamOptions struct {
				IncludeUsage bool `json:"include_usage"`
				Custom       bool `json:"custom"`
			} `json:"stream_options"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil || !body.StreamOptions.Custom || !body.StreamOptions.IncludeUsage || r.Header.Get("Accept-Encoding") != "identity" {
			t.Error("stream usage not requested or unrelated options lost")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, first)
		w.(http.Flusher).Flush()
		<-resume
		io.WriteString(w, last)
		w.(http.Flusher).Flush()
		<-finish
	})
	allocateQuota(t, f, 10)
	req, _ := http.NewRequest("POST", f.url+"/v1/chat/completions", strings.NewReader(`{"model":"alias","stream":true,"stream_options":{"custom":true,"include_usage":false}}`))
	req.Header.Set("Authorization", "Bearer "+quotaKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	read := func(want string) {
		data := make([]byte, len(want))
		if _, err := io.ReadFull(res.Body, data); err != nil || string(data) != want {
			t.Fatal("stream buffered or changed", string(data), err)
		}
	}
	read(first)
	checkQuota(t, f, 10, 0)
	release()
	read(last)
	checkQuota(t, f, 10, 10)
	expectQuotaRejection(t, f)
}

func TestTokenQuotaConcurrentRequests(t *testing.T) {
	const count = 12
	arrived := make(chan struct{}, count)
	ready := make(chan struct{})
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		select {
		case <-r.Context().Done():
			return
		case <-time.After(5 * time.Second):
			t.Error("requests blocked")
		case <-ready:
		}
		fmt.Fprint(w, `{"usage":{"total_tokens":2}}`)
	})
	item, csrf := allocateQuota(t, f, 10)
	var workers sync.WaitGroup
	for range count {
		workers.Go(func() {
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{}`))
			req.Header.Set("Authorization", "Bearer "+quotaKey)
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Error(err)
				return
			}
			defer res.Body.Close()
			if _, err := io.Copy(io.Discard, res.Body); err != nil || res.StatusCode != 200 {
				t.Error(res.StatusCode, err)
			}
		})
	}
	for range count {
		select {
		case <-arrived:
		case <-time.After(3 * time.Second):
			t.Fatal("concurrent requests never arrived")
		}
	}
	close(ready)
	for range 2 {
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 7}, csrf); n != 200 {
			t.Fatal(n)
		}
	}
	workers.Wait()
	checkQuota(t, f, count*2, count*2)
	expectQuotaRejection(t, f)
}

func TestTokenQuotaStorageFailure(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"usage":{"total_tokens":5}}`)
	})
	item, csrf := allocateQuota(t, f, 10)
	path := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml.usage.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE TRIGGER block_usage BEFORE UPDATE ON token_usage BEGIN SELECT RAISE(ABORT, 'storage failure'); END"); err != nil {
		t.Fatal(err)
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 10}, csrf); n != 500 {
		t.Fatal("failed top-up should not be accepted", n)
	}
	checkQuota(t, f, 10, 0)
	if n, _ := ask(t, f, "first", quotaKey); n != 200 {
		t.Fatal(n)
	}
	checkQuota(t, f, 10, 5)
	if n, _ := ask(t, f, "blocked", quotaKey); n != 503 || f.requests.Load() != 1 {
		t.Fatal("failed usage write allowed unaccounted traffic", n)
	}
	if _, err := db.Exec("DROP TRIGGER block_usage"); err != nil {
		t.Fatal(err)
	}
	if n := saveKey(t, f, item, csrf); n != 200 {
		t.Fatal("failed to recover", n)
	}
	if n, _ := ask(t, f, "second", quotaKey); n != 200 {
		t.Fatal(n)
	}
	expectQuotaRejection(t, f)
}

func TestTokenQuotaWebSocket(t *testing.T) {
	var turns atomic.Int32
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		server := websocket.Server{Handler: func(conn *websocket.Conn) {
			for {
				var message string
				if websocket.Message.Receive(conn, &message) != nil {
					return
				}
				id := turns.Add(1)
				for _, event := range []string{"response.completed", "response.done"} {
					if websocket.Message.Send(conn, fmt.Sprintf(`{"type":%q,"response":{"id":"r-%d","usage":{"total_tokens":4}}}`, event, id)) != nil {
						return
					}
				}
			}
		}}
		server.ServeHTTP(w, r)
	})
	item, csrf := allocateQuota(t, f, 8)
	conn, reader, res := openWebSocket(t, f, "/v1/responses", quotaKey, nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	defer conn.Close()
	sendTurn := func() {
		if _, err := conn.Write(webSocketFrame(1, true, []byte(`{"type":"response.create","model":"alias"}`))); err != nil {
			t.Fatal(err)
		}
	}
	allowed := func() {
		sendTurn()
		for _, event := range []string{"response.completed", "response.done"} {
			_, data := readWebSocketFrame(t, reader)
			check(t, string(data), event)
		}
	}
	allowed()
	checkQuota(t, f, 8, 4)
	allowed()
	checkQuota(t, f, 8, 8)
	sendTurn()
	_, data := readWebSocketFrame(t, reader)
	if !bytes.Contains(data, []byte(`"status":429`)) {
		t.Fatal("missing WebSocket quota status", string(data))
	}
	assertReset(t, data, time.Time{}, item.NextResetAt)
	_, _, denied := openWebSocket(t, f, "/v1/responses", quotaKey, nil, nil)
	if denied.StatusCode != 429 || denied.Header.Get("Retry-After") == "" || f.requests.Load() != 1 || turns.Load() != 2 {
		t.Fatal("WebSocket quota bypass", denied.StatusCode, turns.Load())
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 4}, csrf); n != 200 {
		t.Fatal(n)
	}
	allowed()
	checkQuota(t, f, 12, 12)
	item.Enabled = false
	if n := saveKey(t, f, item, csrf); n != 200 {
		t.Fatal(n)
	}
	sendTurn()
	_, data = readWebSocketFrame(t, reader)
	if !bytes.Contains(data, []byte(`"status":403`)) || turns.Load() != 3 {
		t.Fatal("disabling an exhausted key reopened its WebSocket", string(data))
	}
}

func TestTokenQuotaCredentials(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"usage":{"total_tokens":1}}`)
	})
	allocateQuota(t, f, 1)
	if n, _ := ask(t, f, "ok", quotaKey); n != 200 {
		t.Fatal(n)
	}
	for _, tc := range []struct{ path, header, value string }{
		{"/v1/responses", "Authorization", quotaKey},
		{"/v1/responses?api_key=" + quotaKey, "", ""},
		{"/v1/responses?key=" + quotaKey, "Authorization", "Bearer other-key"},
	} {
		if n, _ := send(t, f, tc.path, `{}`, tc.header, tc.value); n != 401 || f.requests.Load() != 1 {
			t.Fatal("ambiguous or malformed key bypassed quota", n)
		}
	}
	if n, _ := send(t, f, "/v1/responses", `{}`, "Authorization", "unmanaged"); n != 200 {
		t.Fatal("unmanaged credentials were affected", n)
	}
}

func expectQuotaRejection(t *testing.T, f *fixture) {
	t.Helper()
	before := f.requests.Load()
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"model":"alias","input":"rejected"}`))
	req.Header.Set("Authorization", "Bearer "+quotaKey)
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 429 || res.Header.Get("Retry-After") == "" || res.Header.Get("X-Cpa-Guard-Attempts") != "" || f.requests.Load() != before {
		t.Fatalf("want local 429 with reset, got %d %s (%v)", res.StatusCode, body, err)
	}
	items, _ := listedKeys(t, f)
	for _, item := range items {
		if item.MaskedKey == "sk-f****9381" && item.TokenQuota > 0 {
			assertReset(t, body, time.Time{}, item.NextResetAt)
			return
		}
	}
	t.Fatal("missing monthly quota")
}

func TestTokenQuotaLifecycle(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6,"input_tokens_details":{"cached_tokens":2}}}`)
	})
	item, csrf := allocateQuota(t, f, 12)
	if n, _ := ask(t, f, "first", quotaKey); n != 200 {
		t.Fatal(n)
	}
	checkQuota(t, f, 12, 6)
	item.Label = "Team"
	if n := saveKey(t, f, item, csrf); n != 200 {
		t.Fatal("legacy edit", n)
	}
	checkQuota(t, f, 12, 6)
	if n, _ := send(t, f, "/v1/responses", `{}`, "X-Api-Key", quotaKey); n != 200 {
		t.Fatal(n)
	}
	checkQuota(t, f, 12, 12)
	_, feed := guardFeed(t, f, `{"pageSize":1}`, true)
	check(t, feed.RowsHTML, "扣减 6 Credit", "6 Token")
	expectQuotaRejection(t, f)
	_, feed = guardFeed(t, f, `{"pageSize":1}`, true)
	check(t, feed.RowsHTML, "Credit 额度耗尽", "HTTP 429", "未提交上游")
	if n, _ := ask(t, f, "other", "sk-first-different-quota-9381"); n != 200 || f.requests.Load() != 3 {
		t.Fatal("quota affected a different key with the same masked value", n)
	}
	state := filepath.Join(filepath.Dir(f.configPath), "state", "keys.toml")
	if raw, err := os.ReadFile(state); err != nil || bytes.Contains(raw, []byte(quotaKey)) || !bytes.Contains(raw, []byte("token_quota")) {
		t.Fatal("quota policy persistence", err)
	}
	other := startGuardAt(t, func(http.ResponseWriter, *http.Request) { t.Error("exhausted key reached upstream after restart") }, true, "", "", "GUARD_KEY_STATE_FILE="+state)
	monitored(t, other)
	expectQuotaRejection(t, other)
	topUp := map[string]any{"id": item.ID, "addTokens": 3}
	if n := postKeySettings(t, f, topUp, ""); n != 403 {
		t.Fatal("no CSRF protection", n)
	}
	if n := postKeySettings(t, f, topUp, csrf); n != 200 {
		t.Fatal("top-up failed", n)
	}
	if got := checkQuota(t, f, 15, 12); got.Label != "Team" || got.TokenQuota != 12 || got.TokenTopUp != 3 {
		t.Fatal("top-up overwrote policy", got)
	}
	if n, _ := ask(t, f, "overrun", quotaKey); n != 200 {
		t.Fatal(n)
	}
	checkQuota(t, f, 15, 18)
	expectQuotaRejection(t, f)
	for _, amount := range []int64{0, 15, 21} {
		edit := map[string]any{"id": item.ID, "enabled": true, "rpm": 0, "concurrency": 0, "tokenQuota": amount}
		if n := postKeySettings(t, f, edit, csrf); n != 200 {
			t.Fatal("change quota", n)
		}
		limit := amount
		if amount > 0 {
			limit += 3
		}
		if got := checkQuota(t, f, limit, 18); got.TokenQuota != amount {
			t.Fatal("monthly allowance changed unexpectedly", got)
		}
		if limit == 18 {
			expectQuotaRejection(t, f)
		} else if n, _ := ask(t, f, "enabled", quotaKey); n != 200 {
			t.Fatal(n)
		}
	}
	checkQuota(t, f, 24, 24)
}

func TestTokenQuotaValidation(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(http.ResponseWriter, *http.Request) { t.Error("management reached upstream") })
	item, csrf := allocateQuota(t, f, 5)
	for _, value := range []any{-1, 0.5, "3.5", uint64(1 << 63)} {
		if n := postKeySettings(t, f, map[string]any{"key": "invalid-quota", "tokenQuota": value}, csrf); n != 400 {
			t.Fatal("invalid allocation accepted", value, n)
		}
	}
	for _, edit := range []map[string]any{
		{"id": item.ID, "addTokens": 0}, {"id": item.ID, "addTokens": -1}, {"id": item.ID, "addTokens": int64(1<<63 - 1)},
		{"id": item.ID, "addTokens": 1, "tokenQuota": 5}, {"key": "other", "addTokens": 5},
		{"id": item.ID, "enabled": true, "rpm": 0, "concurrency": 0, "tokensUsed": 0},
	} {
		if n := postKeySettings(t, f, edit, csrf); n != 400 {
			t.Fatal("invalid update accepted", edit, n)
		}
	}
	checkQuota(t, f, 5, 0)
}

func TestTokenQuotaProviders(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		amount           int64
	}{
		{"chat", "/v1/chat/completions", `{"usage":{"prompt_tokens":3,"completion_tokens":5}}`, 8},
		{"responses", "/v1/responses", `{"usage":{"input_tokens":7,"output_tokens":2,"output_tokens_details":{"reasoning_tokens":2}}}`, 9},
		{"embeddings", "/v1/embeddings", `{"usage":{"prompt_tokens":4}}`, 4},
		{"messages", "/v1/messages", `{"usage":{"input_tokens":3,"cache_creation_input_tokens":5,"cache_read_input_tokens":1,"output_tokens":4}}`, 13},
		{"gemini", "/v1beta/models/alias:generateContent", `{"usageMetadata":{"promptTokenCount":6,"candidatesTokenCount":4,"totalTokenCount":12}}`, 12},
		{"geminiArray", "/v1beta/models/alias:streamGenerateContent", `[{"usageMetadata":{"totalTokenCount":4}},{"usageMetadata":{"totalTokenCount":8}}]`, 8},
		{"openaiStream", "/v1/responses", "data: {\"type\":\"response.created\",\"response\":{\"usage\":null}}\r\n\r\nevent: response.completed\r\ndata: {\"type\":\"response.completed\",\r\ndata: \"response\":{\"usage\":{\"total_tokens\":15}}}\r\n\r\ndata: [DONE]\r\n\r\n", 15},
		{"anthropicStream", "/v1/messages", "data: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":2,\"cache_read_input_tokens\":4,\"output_tokens\":1}}}\n\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":7}}\n\ndata: {\"type\":\"message_stop\"}\n\n", 13},
		{"geminiStream", "/v1beta/models/alias:streamGenerateContent?alt=sse", "data: {\"usageMetadata\":{\"totalTokenCount\":5}}\n\ndata: {\"usageMetadata\":{\"totalTokenCount\":9}}\n\n", 9},
		{"compressed", "/v1/responses", `{"usage":{"total_tokens":12}}`, 12},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(tc.body, "data:") {
					w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
					for offset := 0; offset < len(tc.body); offset += 7 {
						io.WriteString(w, tc.body[offset:min(offset+7, len(tc.body))])
						w.(http.Flusher).Flush()
					}
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.name == "compressed" {
					w.Header().Set("Content-Encoding", "gzip")
					z := gzip.NewWriter(w)
					io.WriteString(z, tc.body)
					z.Close()
					return
				}
				io.WriteString(w, tc.body)
			})
			allocateQuota(t, f, tc.amount)
			if n, out := send(t, f, tc.path, `{"model":"alias"}`, "X-Goog-Api-Key", quotaKey); n != 200 || out != tc.body {
				t.Fatal("response changed", n, out)
			}
			expectQuotaRejection(t, f)
			checkQuota(t, f, tc.amount, tc.amount)
		})
	}
}
