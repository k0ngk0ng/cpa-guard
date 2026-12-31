package e2e

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	socket "github.com/gorilla/websocket"
	"golang.org/x/net/websocket"
)

func webSocketFrame(opcode byte, final bool, payload []byte) []byte {
	if final {
		opcode |= 128
	}
	frame := []byte{opcode}
	if len(payload) < 126 {
		frame = append(frame, byte(len(payload))|128)
	} else {
		frame = append(frame, 126|128, byte(len(payload)>>8), byte(len(payload)))
	}
	mask := [4]byte{11, 29, 47, 71}
	frame = append(frame, mask[:]...)
	for i, value := range payload {
		frame = append(frame, value^mask[i%4])
	}
	return frame
}

func openWebSocket(t *testing.T, f *fixture, path, key string, first []byte, headers http.Header) (net.Conn, *bufio.Reader, *http.Response) {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(f.url, "http://"), 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetDeadline(time.Now().Add(8 * time.Second)); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("GET", f.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "keep-alive, Upgrade, X-Connection-Private")
	req.Header.Set("Upgrade", "websocket")
	req.Header.Set("Sec-WebSocket-Version", "13")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	req.Header.Set("Sec-WebSocket-Protocol", "codex-test")
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("OpenAI-Beta", "responses_websockets=2026-02-06")
	req.Header.Set("Session_id", "websocket-test-session")
	req.Header.Set("X-Connection-Private", "must-not-forward")
	for name, values := range headers {
		req.Header[name] = values
	}
	var request bytes.Buffer
	if err := req.Write(&request); err != nil {
		t.Fatal(err)
	}
	request.Write(first)
	if _, err := conn.Write(request.Bytes()); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	res, err := http.ReadResponse(reader, req)
	if err != nil {
		t.Fatal(err)
	}
	return conn, reader, res
}

func readWebSocketFrame(t *testing.T, reader io.Reader) (byte, []byte) {
	t.Helper()
	var opcode byte
	var compressed bool
	var payload []byte
	for first := true; ; first = false {
		var header [2]byte
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			t.Fatal(err)
		}
		if header[1]&128 != 0 {
			t.Fatal("masked server frame", header)
		}
		if first {
			opcode, compressed = header[0]&15, header[0]&64 != 0
		} else if header[0]&15 != 0 {
			t.Fatal("expected a continuation frame", header)
		}
		size := uint64(header[1] & 127)
		if size == 126 {
			var extended [2]byte
			if _, err := io.ReadFull(reader, extended[:]); err != nil {
				t.Fatal(err)
			}
			size = uint64(binary.BigEndian.Uint16(extended[:]))
		} else if size == 127 {
			var extended [8]byte
			if _, err := io.ReadFull(reader, extended[:]); err != nil {
				t.Fatal(err)
			}
			size = binary.BigEndian.Uint64(extended[:])
		}
		if size > 2<<20 || uint64(len(payload))+size > 2<<20 {
			t.Fatal("unexpected frame size", size)
		}
		part := make([]byte, int(size))
		if _, err := io.ReadFull(reader, part); err != nil {
			t.Fatal(err)
		}
		payload = append(payload, part...)
		if header[0]&128 != 0 {
			break
		}
	}
	if compressed {
		inflater := flate.NewReader(io.MultiReader(bytes.NewReader(payload), bytes.NewReader([]byte{0, 0, 255, 255, 1, 0, 0, 255, 255})))
		defer inflater.Close()
		var err error
		payload, err = io.ReadAll(io.LimitReader(inflater, 2<<20))
		if err != nil {
			t.Fatal(err)
		}
	}
	return opcode, payload
}

func requireWebSocketUpgrade(t *testing.T, res *http.Response, attempts int) {
	t.Helper()
	if res.StatusCode != 101 {
		body, _ := io.ReadAll(res.Body)
		t.Fatalf("WebSocket handshake status=%d body=%s", res.StatusCode, body)
	}
	for name, want := range map[string]string{
		"Upgrade": "websocket", "Sec-WebSocket-Accept": "s3pPLMBiTxaQ9kYGzzhZRbK+xOo=",
		"Sec-WebSocket-Protocol": "codex-test", "X-Cpa-Guard-Attempts": fmt.Sprint(attempts),
	} {
		if res.Header.Get(name) != want {
			t.Fatalf("handshake %s=%q, want %q", name, res.Header.Get(name), want)
		}
	}
	if res.Header.Get("X-Cpa-Guard-Request-ID") == "" {
		t.Fatal("missing request correlation")
	}
}

func webSocketEcho(t *testing.T, w http.ResponseWriter, r *http.Request, seen chan<- string) {
	t.Helper()
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		w.WriteHeader(http.StatusUpgradeRequired)
		return
	}
	server := websocket.Server{Handler: func(conn *websocket.Conn) {
		if err := websocket.Message.Send(conn, `{"type":"session.ready"}`); err != nil {
			return
		}
		for {
			var message string
			if err := websocket.Message.Receive(conn, &message); err != nil {
				return
			}
			if seen != nil {
				seen <- message
			}
			if err := websocket.Message.Send(conn, message); err != nil {
				return
			}
		}
	}}
	server.ServeHTTP(w, r)
}

func TestWebSocketJournal(t *testing.T) {
	advance := make(chan struct{})
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		websocket.Server{Handler: func(conn *websocket.Conn) {
			for turn, result := range []string{"response.completed", "response.failed"} {
				var message string
				if websocket.Message.Receive(conn, &message) != nil {
					return
				}
				for _, event := range []string{"response.created", result} {
					if websocket.Message.Send(conn, fmt.Sprintf(`{"type":%q,"response":{"id":"r%d"}}`, event, turn)) != nil {
						return
					}
					if event == "response.created" {
						select {
						case <-advance:
						case <-t.Context().Done():
							return
						}
					}
				}
			}
			var tail string
			websocket.Message.Receive(conn, &tail)
		}}.ServeHTTP(w, r)
	})
	monitored(t, f)
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	id := res.Header.Get("X-Cpa-Guard-Request-ID")
	verify := func(state, event string, closed bool) {
		t.Helper()
		status, feed := guardFeed(t, f, fmt.Sprintf(`{"focus":%q}`, id), true)
		if status != 200 || feed.Total != 1 || feed.FocusExpired || f.requests.Load() != 1 {
			t.Fatal("lost WebSocket connection identity", status, feed.Total, feed.FocusExpired, f.requests.Load())
		}
		row, _, _ := strings.Cut(feed.RowsHTML, "</tr>")
		check(t, row, state, fmt.Sprintf(`data-completed="%t"`, closed))
		check(t, feed.FocusHTML, "HTTP 101", state, "WebSocket 已连接", "握手耗时", "连接时长", event)
		checkTimelineScale(t, feed.FocusHTML)
		for _, text := range []string{"回传", "发送完成", "读取响应", "private-turn-data"} {
			if strings.Contains(feed.RowsHTML+feed.FocusHTML, text) {
				t.Fatalf("unexpected %q in WebSocket journal", text)
			}
		}
	}
	verify("WS 已连接", "", false)
	for _, result := range []string{"响应已完成", "响应失败"} {
		if _, err := conn.Write(webSocketFrame(1, true, []byte(`{"type":"response.create","model":"alias","input":"private-turn-data"}`))); err != nil {
			t.Fatal(err)
		}
		readWebSocketFrame(t, reader)
		verify("WS 已连接", "响应已开始", false)
		advance <- struct{}{}
		readWebSocketFrame(t, reader)
		verify("WS 已连接", result, false)
	}
	if _, err := conn.Write(webSocketFrame(8, true, []byte{3, 232})); err != nil {
		t.Fatal(err)
	}
	readWebSocketFrame(t, reader)
	conn.Close()
	log := requestTiming(t, f)
	if log.Outcome != "response" || log.ResponseCompletedAt == nil {
		t.Fatal("normal close lost its completion time", log)
	}
	verify("WS 已关闭", "响应失败", true)
}

func TestWebSocketJournalDisconnect(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		webSocketEcho(t, w, r, nil)
	})
	monitored(t, f)
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	readWebSocketFrame(t, reader)
	conn.Close()
	if requestTiming(t, f).ResponseCompletedAt != nil {
		t.Fatal("abrupt disconnect marked complete")
	}
	page := adminQuery(t, f, "")
	check(t, page, `data-completed="true"`, `data-state="error"`, "WS 中断", "连接中断")
	if strings.Contains(page, "回传") || strings.Contains(page, "发送完成") {
		t.Fatal("WebSocket disconnect shown as an HTTP transfer")
	}
}

func TestWebSocketCodexMultiTurn(t *testing.T) {
	for _, tc := range []struct {
		name, acl string
		mask      bool
	}{
		{"default", "", false},
		{"masked", "", true},
		{"model-restricted", "[models.denied]\nallow_keys=[]\n", false},
		{"masked-and-restricted", "[models.denied]\nallow_keys=[]\n", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := make(chan string, 4)
			f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/up/v1/responses" || r.URL.RawQuery != "transport=websocket" || r.Header.Get("Authorization") != "Bearer websocket-key" || r.Header.Get("OpenAI-Beta") != "responses_websockets=2026-02-06" || r.Header.Get("Session_id") != "websocket-test-session" || r.Header.Get("X-Connection-Private") != "" {
					t.Error("WebSocket request metadata changed")
				}
				webSocketEcho(t, w, r, seen)
			}, tc.mask, tc.acl, "", "MAX_ELAPSED_MS=400")
			first := `{"type":"response.create","model":"alias","input":"夜莺计划"}`
			conn, reader, res := openWebSocket(t, f, "/v1/responses?transport=websocket", "websocket-key", nil, nil)
			requireWebSocketUpgrade(t, res, 1)
			_, ready := readWebSocketFrame(t, reader)
			if string(ready) != `{"type":"session.ready"}` {
				t.Fatal("upstream push was not delivered", string(ready))
			}
			if _, err := conn.Write(webSocketFrame(1, true, []byte(first))); err != nil {
				t.Fatal(err)
			}
			for turn := 0; turn < 2; turn++ {
				if turn > 0 {
					time.Sleep(450 * time.Millisecond)
					second := `{"type":"response.create","model":"alias","previous_response_id":"resp-first","input":"夜莺计划"}`
					if _, err := conn.Write(webSocketFrame(1, true, []byte(second))); err != nil {
						t.Fatal(err)
					}
				}
				_, out := readWebSocketFrame(t, reader)
				var response map[string]any
				if json.Unmarshal(out, &response) != nil || response["input"] != term || turn > 0 && response["previous_response_id"] != "resp-first" {
					t.Fatal("multi-turn response changed", string(out))
				}
				wire := <-seen
				if strings.Contains(wire, term) == tc.mask || tokenPattern.MatchString(wire) != tc.mask {
					t.Fatal("incorrect WebSocket masking", tc.mask, wire)
				}
			}
			conn.Write(webSocketFrame(8, true, []byte{3, 232}))
			readWebSocketFrame(t, reader)
			conn.Close()
			if f.requests.Load() != 1 {
				t.Fatal("multi-turn interaction opened additional upstream requests", f.requests.Load())
			}
			log := requestTiming(t, f)
			if len(log.Attempts) != 1 || log.Upstream < 400 || log.ResponseCompletedAt == nil {
				t.Fatal("WebSocket connection lifetime missing from timing", log)
			}
		})
	}
}

func TestWebSocketCompressionAndMaskSelection(t *testing.T) {
	seen := make(chan string, 4)
	f := startUnified(t, unifiedMask, func(w http.ResponseWriter, r *http.Request) {
		upgrader := socket.Upgrader{EnableCompression: true, Subprotocols: []string{"codex-test"}}
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		conn.EnableWriteCompression(true)
		for {
			kind, body, err := conn.ReadMessage()
			if err != nil {
				return
			}
			seen <- string(body)
			if conn.WriteMessage(kind, body) != nil {
				return
			}
		}
	})
	for _, key := range []string{"mask-selected-key", "ordinary-websocket-key"} {
		conn, reader, res := openWebSocket(t, f, "/v1/responses", key, nil, http.Header{"Sec-Websocket-Extensions": {"permessage-deflate; client_no_context_takeover; server_no_context_takeover"}})
		requireWebSocketUpgrade(t, res, 1)
		if !strings.Contains(res.Header.Get("Sec-WebSocket-Extensions"), "permessage-deflate") {
			t.Fatal("WebSocket compression was not negotiated")
		}
		input := []byte(`{"type":"response.create","model":"alias","input":"夜莺计划"}`)
		var compressed bytes.Buffer
		compressor, err := flate.NewWriter(&compressed, flate.BestSpeed)
		if err != nil {
			t.Fatal(err)
		}
		compressor.Write(input)
		compressor.Flush()
		frame := webSocketFrame(1, true, compressed.Bytes()[:compressed.Len()-4])
		compressor.Close()
		frame[0] |= 64
		if _, err := conn.Write(frame); err != nil {
			t.Fatal(err)
		}
		_, out := readWebSocketFrame(t, reader)
		var response map[string]any
		if json.Unmarshal(out, &response) != nil || response["input"] != term {
			t.Fatal("compressed WebSocket response was not restored", string(out))
		}
		masked := key == "mask-selected-key"
		if wire := <-seen; strings.Contains(wire, term) == masked || tokenPattern.MatchString(wire) != masked {
			t.Fatal("compressed message bypassed Mask key selection", masked, wire)
		}
		conn.Close()
	}
}

func TestWebSocketKeyLock(t *testing.T) {
	const key = "websocket-lock-key"
	seen := make(chan string, 2)
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) { webSocketEcho(t, w, r, seen) }, true, "", "", "MAX_INFLIGHT=1")
	monitored(t, f)
	conn, reader, res := openWebSocket(t, f, "/v1/responses", key, nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	readWebSocketFrame(t, reader)
	items, token := listedKeys(t, f)
	if len(items) != 1 {
		t.Fatal("missing active key", items)
	}
	item := items[0]
	item.Locked = true
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal("lock failed", n)
	}
	_, _, denied := openWebSocket(t, f, "/v1/responses", key, nil, nil)
	denied.Body.Close()
	if denied.StatusCode != 429 || f.requests.Load() != 1 {
		t.Fatal("locked handshake must take priority over capacity", denied.StatusCode)
	}
	message := []byte(`{"type":"response.create","model":"alias","input":"hello"}`)
	for _, opcode := range []byte{1, 2} {
		if _, err := conn.Write(webSocketFrame(opcode, true, message)); err != nil {
			t.Fatal(err)
		}
		_, out := readWebSocketFrame(t, reader)
		if string(out) != genericLimitFrame || len(seen) != 0 {
			t.Fatal("existing connection bypassed key lock", string(out))
		}
	}
	item.Locked = false
	if n := saveKey(t, f, item, token); n != 200 {
		t.Fatal("unlock failed", n)
	}
	if _, err := conn.Write(webSocketFrame(1, true, message)); err != nil {
		t.Fatal(err)
	}
	_, out := readWebSocketFrame(t, reader)
	if !bytes.Contains(out, []byte("hello")) || len(seen) != 1 {
		t.Fatal("existing connection stayed locked", string(out))
	}
}

func TestWebSocketGenericUpstream429(t *testing.T) {
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
		websocket.Server{Handler: func(conn *websocket.Conn) {
			websocket.Message.Send(conn, `{"type":"error","status":429,"error":{"message":"private upstream reason"}}`)
			websocket.Message.Send(conn, `{"type":"response.output_text.delta","delta":"429"}`)
		}}.ServeHTTP(w, r)
	}, false, "")
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "socket-key", nil, nil)
	defer conn.Close()
	requireWebSocketUpgrade(t, res, 1)
	_, out := readWebSocketFrame(t, reader)
	if string(out) != genericLimitFrame {
		t.Fatal("upstream reason exposed", string(out))
	}
	_, out = readWebSocketFrame(t, reader)
	if string(out) != `{"type":"response.output_text.delta","delta":"429"}` {
		t.Fatal("ordinary frame changed", string(out))
	}
}

func TestWebSocketModelACLChecksMessages(t *testing.T) {
	seen := make(chan string, 8)
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) { webSocketEcho(t, w, r, seen) }, true, "[models.denied]\nallow_keys=[]\n")
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	readWebSocketFrame(t, reader)
	allowed := `{"type":"response.create","model":"alias","input":"夜莺计划"}`
	conn.Write(webSocketFrame(1, true, []byte(allowed)))
	readWebSocketFrame(t, reader)
	<-seen
	for _, message := range []string{
		`{"type":"response.create","model":"denied","input":"private"}`,
		`{"type":"response.create","model":"alias","model":"denied"}`,
		`{"type":"response.create","Model":"denied"}`,
		`{"type":"response.create","input":"missing model"}`,
	} {
		if _, err := conn.Write(webSocketFrame(1, true, []byte(message))); err != nil {
			t.Fatal(err)
		}
		_, out := readWebSocketFrame(t, reader)
		var event struct {
			Type   string `json:"type"`
			Status int    `json:"status"`
		}
		if json.Unmarshal(out, &event) != nil || event.Type != "error" || event.Status != 400 && event.Status != 403 {
			t.Fatal("model rejection did not produce a WebSocket error", string(out))
		}
		if len(seen) != 0 {
			t.Fatal("rejected model message reached upstream")
		}
	}
	conn.Write(webSocketFrame(2, true, []byte(`{"type":"response.create","model":"denied"}`)))
	_, denied := readWebSocketFrame(t, reader)
	if !bytes.Contains(denied, []byte(`"status":403`)) || len(seen) != 0 {
		t.Fatal("binary JSON bypassed model permissions", string(denied))
	}
	conn.Write(webSocketFrame(1, true, []byte(allowed)))
	_, out := readWebSocketFrame(t, reader)
	if !strings.Contains(string(out), term) || strings.Contains(<-seen, term) || f.requests.Load() != 1 {
		t.Fatal("model ACL blocked the connection or masking stopped", string(out))
	}
}

func TestWebSocketBinaryJSONMasking(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		websocket.Server{Handler: func(conn *websocket.Conn) {
			var input []byte
			if err := websocket.Message.Receive(conn, &input); err != nil {
				return
			}
			if bytes.Contains(input, []byte(term)) || !tokenPattern.Match(input) {
				t.Error("binary JSON message was not masked")
			}
			websocket.Message.Send(conn, input)
		}}.ServeHTTP(w, r)
	})
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	conn.Write(webSocketFrame(2, true, []byte(`{"type":"response.create","model":"alias","input":"夜莺计划"}`)))
	kind, out := readWebSocketFrame(t, reader)
	if kind != 2 || !bytes.Contains(out, []byte(term)) || tokenPattern.Match(out) {
		t.Fatal("binary JSON response was not restored", kind, string(out))
	}
}

func TestWebSocketHTTPHandshakeBodyPreserved(t *testing.T) {
	want := strings.Repeat("upstream-validation-detail\n", 500)
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(401)
		io.WriteString(w, want)
	})
	monitored(t, f)
	_, _, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != 401 || string(body) != want || f.requests.Load() != 1 {
		t.Fatal("WebSocket handshake HTTP body was truncated or replayed", res.StatusCode, len(body), err)
	}
	requestTiming(t, f)
	page := adminQuery(t, f, "")
	check(t, page, "HTTP 401", "请求失败", "发送完成")
	if strings.Contains(page, "WS 已") || strings.Contains(page, "WebSocket 已连接") {
		t.Fatal("rejected handshake shown as a WebSocket connection")
	}
}

func TestWebSocketRestoresSplitStreamingPlaceholders(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(426)
			return
		}
		websocket.Server{Handler: func(conn *websocket.Conn) {
			for turn := 0; turn < 2; turn++ {
				var input string
				if websocket.Message.Receive(conn, &input) != nil {
					return
				}
				token := tokenPattern.FindString(input)
				if token == "" || strings.Contains(input, term) {
					t.Error("WebSocket input was not masked")
					return
				}
				for _, piece := range []string{"hello " + token[:5], token[5:]} {
					event, _ := json.Marshal(map[string]any{"type": "response.output_text.delta", "item_id": fmt.Sprint(turn), "delta": piece})
					if websocket.Message.Send(conn, string(event)) != nil {
						return
					}
				}
				websocket.Message.Send(conn, `{"type":"response.completed","response":{"id":"resp-test","status":"completed"}}`)
			}
		}}.ServeHTTP(w, r)
	})
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	for turn := 0; turn < 2; turn++ {
		conn.Write(webSocketFrame(1, true, []byte(`{"type":"response.create","model":"alias","input":"夜莺计划"}`)))
		var combined string
		for {
			_, body := readWebSocketFrame(t, reader)
			var event struct {
				Type  string `json:"type"`
				Delta string `json:"delta"`
			}
			if json.Unmarshal(body, &event) != nil {
				t.Fatal("invalid restored WebSocket event", string(body))
			}
			if event.Type == "response.completed" {
				break
			}
			combined += event.Delta
		}
		if combined != "hello "+term || tokenPattern.MatchString(combined) {
			t.Fatal("placeholder split across WebSocket events was not restored", combined)
		}
	}
}

func TestWebSocketFramesAndConnectionRelease(t *testing.T) {
	closed := make(chan struct{})
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/up/v1/models" {
			w.WriteHeader(204)
			return
		}
		if r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(426)
			return
		}
		server := websocket.Server{Handler: func(conn *websocket.Conn) {
			defer close(closed)
			for {
				var message []byte
				if websocket.Message.Receive(conn, &message) != nil || websocket.Message.Send(conn, message) != nil {
					return
				}
			}
		}}
		server.ServeHTTP(w, r)
	}, false, "", "", "MAX_INFLIGHT=1")
	conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	payload := bytes.Repeat([]byte{0, 1, 255, 127}, 2048)
	conn.Write(webSocketFrame(2, false, payload[:4000]))
	conn.Write(webSocketFrame(9, true, []byte("keepalive")))
	conn.Write(webSocketFrame(0, true, payload[4000:]))
	opcode, pong := readWebSocketFrame(t, reader)
	if opcode != 10 || string(pong) != "keepalive" {
		t.Fatal("ping/pong did not traverse the connection", opcode, string(pong))
	}
	opcode, echoed := readWebSocketFrame(t, reader)
	if opcode != 2 || !bytes.Equal(echoed, payload) {
		t.Fatal("fragmented binary message changed", opcode, len(echoed))
	}
	busy, err := http.Get(f.url + "/v1/models")
	if err != nil {
		t.Fatal(err)
	}
	busy.Body.Close()
	if busy.StatusCode != 503 {
		t.Fatal("live WebSocket did not hold its concurrency slot", busy.StatusCode)
	}
	conn.Write(webSocketFrame(8, true, []byte{3, 232}))
	opcode, closePayload := readWebSocketFrame(t, reader)
	if opcode != 8 || len(closePayload) < 2 || binary.BigEndian.Uint16(closePayload[:2]) != 1000 {
		t.Fatal("normal WebSocket close was not propagated", opcode, closePayload)
	}
	conn.Close()
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("client disconnect left upstream open")
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		res, err := http.Get(f.url + "/v1/models")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode == 204 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("WebSocket did not release its concurrency slot")
}

func TestWebSocketHandshakeRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, acl string
		status    int
		attempts  int
	}{
		{"retry-handshake", "[retry]\nallow_keys=[\"websocket-key\"]\n", 503, 2},
		{"unselected-key", "[retry]\nallow_keys=[]\n", 503, 1},
		{"upstream-denied", "", 401, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					w.Header().Set("X-Upstream-Error", "preserved")
					w.WriteHeader(tc.status)
					fmt.Fprint(w, `{"error":"upstream handshake failure"}`)
					return
				}
				webSocketEcho(t, w, r, nil)
			}, false, tc.acl)
			conn, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
			if tc.attempts > 1 {
				requireWebSocketUpgrade(t, res, tc.attempts)
				readWebSocketFrame(t, reader)
				conn.Close()
			} else {
				body, err := io.ReadAll(res.Body)
				res.Body.Close()
				if err != nil || res.StatusCode != tc.status || !bytes.Contains(body, []byte("upstream handshake failure")) || res.Header.Get("X-Upstream-Error") != "preserved" {
					t.Fatal("handshake failure response changed", res.StatusCode, string(body), err)
				}
			}
			if int(calls.Load()) != tc.attempts {
				t.Fatal("incorrect handshake attempt count", calls.Load())
			}
		})
	}
}

func TestWebSocketNeverRetriesAfterUpgrade(t *testing.T) {
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") != "websocket" {
			w.WriteHeader(426)
			return
		}
		websocket.Server{Handler: func(conn *websocket.Conn) {
			websocket.Message.Send(conn, `{"type":"error","status":503,"error":{"message":"stream failed"}}`)
		}}.ServeHTTP(w, r)
	}, false, "", "", "RETRY_STATUSES=101,502,503,504")
	_, reader, res := openWebSocket(t, f, "/v1/responses", "websocket-key", nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	_, out := readWebSocketFrame(t, reader)
	if !strings.Contains(string(out), "stream failed") {
		t.Fatal("upstream WebSocket error was hidden", string(out))
	}
	var trailing [1]byte
	if _, err := reader.Read(trailing[:]); err == nil {
		t.Fatal("abrupt upstream disconnect did not close the client connection")
	}
	requestTiming(t, f)
	if f.requests.Load() != 1 {
		t.Fatal("established WebSocket was replayed", f.requests.Load())
	}
}
