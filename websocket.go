package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/k0ngk0ng/cpa-guard/internal/mask"
)

var errWebSocketHTTPResponse = errors.New("upstream returned an HTTP response")

type webSocketTransport struct {
	base     http.RoundTripper
	response *http.Response
}

func (transport *webSocketTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := transport.base.RoundTrip(r)
	if err == nil && response.StatusCode != http.StatusSwitchingProtocols {
		transport.response = response
		return nil, errWebSocketHTTPResponse
	}
	return response, err
}

func headerHasToken(header http.Header, name, token string) bool {
	for _, value := range header.Values(name) {
		for _, item := range strings.Split(value, ",") {
			if strings.EqualFold(strings.TrimSpace(item), token) {
				return true
			}
		}
	}
	return false
}

func isWebSocketRequest(r *http.Request) bool {
	return r.Method == http.MethodGet && headerHasToken(r.Header, "Connection", "upgrade") && headerHasToken(r.Header, "Upgrade", "websocket")
}

func webSocketHeaders(header http.Header) http.Header {
	result := cloneRequestHeaders(header)
	for _, name := range []string{"Sec-WebSocket-Key", "Sec-WebSocket-Accept", "Sec-WebSocket-Version", "Sec-WebSocket-Protocol", "Sec-WebSocket-Extensions"} {
		result.Del(name)
	}
	return result
}

func (p *Proxy) doWebSocketAttempt(incoming *http.Request, attempt int, deadline time.Time) attemptResult {
	ctx, cancel := context.WithCancel(incoming.Context())
	var timer *time.Timer
	if !deadline.IsZero() {
		if time.Until(deadline) <= 0 {
			cancel()
			return attemptResult{err: context.DeadlineExceeded}
		}
		timer = time.AfterFunc(time.Until(deadline), cancel)
	}
	var protocols []string
	for _, value := range incoming.Header.Values("Sec-WebSocket-Protocol") {
		for _, protocol := range strings.Split(value, ",") {
			if protocol = strings.TrimSpace(protocol); protocol != "" {
				protocols = append(protocols, protocol)
			}
		}
	}
	transport := &webSocketTransport{base: p.client.Transport}
	client := *p.client
	client.Transport = transport
	record := mask.RequestRecordFrom(incoming.Context())
	if record != nil {
		record.Submitted(attempt)
	}
	conn, response, err := websocket.Dial(ctx, targetURL(p.cfg.Upstream, incoming).String(), &websocket.DialOptions{
		HTTPClient: &client, HTTPHeader: webSocketHeaders(incoming.Header), Host: incoming.Host,
		Subprotocols: protocols, CompressionMode: websocket.CompressionContextTakeover,
	})
	if timer != nil {
		timer.Stop()
	}
	if transport.response != nil {
		response, err = transport.response, nil
	}
	if record != nil {
		record.Responded(response, attempt)
	}
	release := func() {
		if conn != nil {
			conn.CloseNow()
		}
		cancel()
		if record != nil {
			record.UpstreamFinished(attempt)
		}
	}
	if err != nil {
		release()
		return attemptResult{err: err}
	}
	return attemptResult{response: response, upgrade: conn, release: release}
}

type webSocketExchange struct {
	keyID      string
	policy     *modelPolicy
	selected   *mask.Request
	mu         sync.RWMutex
	latest     *mask.Exchange
	pending    []*tokenMeter
	active     map[string]*tokenMeter
	finished   [64]string
	finishNext int
}

type webSocketResult struct {
	peer *websocket.Conn
	err  error
}

func (exchange *webSocketExchange) prepare(p *Proxy, incoming *http.Request, header http.Header, data []byte) ([]byte, *httpError) {
	if limit := p.cfg.KeyControls.CheckAccess(exchange.keyID); limit != nil {
		mask.RequestRecordFrom(incoming.Context()).SetRejectionReason(limit.AdminReason)
		return nil, &httpError{Status: limit.Status, Message: limit.Message, Reset: limit.Reset}
	}
	request := incoming.Clone(incoming.Context())
	request.Method = http.MethodPost
	request.URL.RawQuery = ""
	request.Header.Set("Content-Type", "application/json")
	request.Header.Del("Content-Encoding")
	request.ContentLength = int64(len(data))
	body := &spooledBody{data: data, size: int64(len(data))}
	record := mask.RequestRecordFrom(incoming.Context())
	if exchange.policy != nil && !exchange.policy.unrestricted() {
		model, err := readRequestModel(body)
		if err != nil {
			return nil, err
		}
		if !exchange.policy.permits(model) {
			return nil, aclForbidden("此 Key 无权使用请求的模型。请通过 GET /v1/models 查看可用模型。")
		}
		if record != nil {
			record.SetRequestedModel(request, model)
		}
	}
	var source struct {
		Model string `json:"model"`
		Type  string `json:"type"`
	}
	if json.Unmarshal(data, &source) == nil && (source.Type == "response.create" || source.Type == "response.append" || source.Type == "" && source.Model != "") {
		counter, limit := p.cfg.KeyControls.Meter(exchange.keyID)
		if limit != nil {
			record.SetRejectionReason(limit.AdminReason)
			return nil, &httpError{Status: limit.Status, Message: limit.Message, Reset: limit.Reset}
		}
		if counter != nil {
			counter.SetModel(request, source.Model)
			record.SetRequestedModel(request, source.Model)
			exchange.mu.Lock()
			exchange.pending = append(exchange.pending, &tokenMeter{counter: counter, record: record})
			exchange.mu.Unlock()
		}
		record.WebSocketEvent(source.Type)
	}
	if exchange.selected == nil {
		return data, nil
	}
	if record != nil {
		record.MaskStarted()
	}
	body, next := p.prepareMask(&maskOutput{header: header.Clone()}, request, body, exchange.selected)
	if record != nil {
		record.MaskProcessed()
	}
	if next != nil {
		exchange.mu.Lock()
		previous := exchange.latest
		exchange.latest = next
		exchange.mu.Unlock()
		if previous != nil {
			previous.Complete()
		}
	}
	return body.data, nil
}

func (exchange *webSocketExchange) restorer() *mask.MessageRestorer {
	exchange.mu.RLock()
	defer exchange.mu.RUnlock()
	if exchange.latest == nil {
		return nil
	}
	return exchange.latest.NewMessageRestorer()
}

func (exchange *webSocketExchange) complete() {
	exchange.mu.RLock()
	defer exchange.mu.RUnlock()
	if exchange.latest != nil {
		exchange.latest.Complete()
	}
}

func writeWebSocketError(ctx context.Context, conn *websocket.Conn, err *httpError) error {
	data, _ := json.Marshal(map[string]any{
		"type": "error", "status": err.Status,
		"error": clientError(err.Status, err.Message, err.Reset),
	})
	return conn.Write(ctx, websocket.MessageText, data)
}

func webSocketRateLimited(data []byte) bool {
	if !bytes.Contains(data, []byte("429")) {
		return false
	}
	var event struct {
		Type   string `json:"type"`
		Status int    `json:"status"`
	}
	return json.Unmarshal(data, &event) == nil && event.Type == "error" && event.Status == http.StatusTooManyRequests
}

func (exchange *webSocketExchange) observeResponse(record *mask.RequestRecord, data []byte) {
	if !bytes.Contains(data, []byte("response.")) && !bytes.Contains(data, []byte(`"error"`)) {
		return
	}
	var event usageEvent
	if json.Unmarshal(data, &event) != nil {
		return
	}
	record.WebSocketEvent(event.Type)
	switch event.Type {
	case "response.created", "response.completed", "response.incomplete", "response.done", "response.failed", "error":
	default:
		return
	}
	id := event.Response.ID
	if id == "" {
		id = event.ID
	}
	if id != "" && slices.Contains(exchange.finished[:], id) {
		return
	}
	exchange.mu.Lock()
	meter := exchange.active[id]
	if meter == nil && len(exchange.pending) > 0 {
		meter = exchange.pending[0]
		if event.Type == "response.created" && id == "" {
			meter.model = event.Response.Model
			exchange.mu.Unlock()
			return
		}
		exchange.pending[0] = nil
		exchange.pending = exchange.pending[1:]
	}
	if event.Type == "response.created" && meter != nil {
		if exchange.active == nil {
			exchange.active = make(map[string]*tokenMeter)
		}
		meter.model = event.Response.Model
		exchange.active[id] = meter
		exchange.mu.Unlock()
		return
	}
	delete(exchange.active, id)
	exchange.mu.Unlock()
	if meter == nil || event.Type == "error" || event.Type == "response.failed" {
		return
	}
	meter.observe(event)
	if id != "" {
		exchange.finished[exchange.finishNext] = id
		exchange.finishNext = (exchange.finishNext + 1) % len(exchange.finished)
	}
	if meter.charged == 0 {
		meter.record.MissingUsage()
	}
}

func closeWebSocketPeer(conn *websocket.Conn, err error) {
	var closed websocket.CloseError
	if errors.As(err, &closed) {
		conn.Close(closed.Code, closed.Reason)
	} else {
		conn.CloseNow()
	}
}

func writeWebSocketMessages(ctx context.Context, conn *websocket.Conn, kind websocket.MessageType, frames [][]byte) error {
	for _, frame := range frames {
		if err := conn.Write(ctx, kind, frame); err != nil {
			return err
		}
	}
	return nil
}

func (p *Proxy) forwardWebSocket(w http.ResponseWriter, r *http.Request, response *http.Response, upstream *websocket.Conn, attempts int, exchange *webSocketExchange) (int, error) {
	responseHeaders(w.Header(), webSocketHeaders(response.Header))
	w.Header().Set("X-Cpa-Guard-Attempts", strconv.Itoa(attempts))
	var protocols []string
	if upstream.Subprotocol() != "" {
		protocols = []string{upstream.Subprotocol()}
	}
	downstream, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: protocols, InsecureSkipVerify: true, CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		return http.StatusBadRequest, err
	}
	defer downstream.CloseNow()
	defer exchange.complete()
	downstream.SetReadLimit(p.cfg.MaxBodyBytes)
	upstream.SetReadLimit(p.cfg.MaxBodyBytes)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	header := w.Header().Clone()
	done := make(chan webSocketResult, 2)
	go func() {
		err := func() error {
			for {
				kind, data, err := downstream.Read(ctx)
				if err != nil {
					return err
				}
				data, denied := exchange.prepare(p, r, header, data)
				if denied != nil {
					if err := writeWebSocketError(ctx, downstream, denied); err != nil {
						return err
					}
					continue
				}
				if err := upstream.Write(ctx, kind, data); err != nil {
					return err
				}
			}
		}()
		done <- webSocketResult{peer: upstream, err: err}
	}()
	go func() {
		record := mask.RequestRecordFrom(r.Context())
		var restorer *mask.MessageRestorer
		previousKind := websocket.MessageText
		err := func() error {
			for {
				kind, data, err := upstream.Read(ctx)
				if err != nil {
					if restorer != nil {
						frames, finishErr := restorer.Finish()
						if finishErr != nil {
							return finishErr
						}
						if writeErr := writeWebSocketMessages(ctx, downstream, previousKind, frames); writeErr != nil {
							return writeErr
						}
					}
					return err
				}
				exchange.observeResponse(record, data)
				if webSocketRateLimited(data) {
					if err := writeWebSocketError(ctx, downstream, &httpError{Status: http.StatusTooManyRequests}); err != nil {
						return err
					}
					continue
				}
				if restorer != nil && kind != previousKind {
					frames, err := restorer.Finish()
					if err != nil {
						return err
					}
					if err := writeWebSocketMessages(ctx, downstream, previousKind, frames); err != nil {
						return err
					}
					restorer = nil
				}
				previousKind = kind
				frames := [][]byte{data}
				if restorer == nil {
					restorer = exchange.restorer()
				}
				if restorer != nil {
					frames, err = restorer.Restore(data)
					if err != nil {
						return err
					}
				}
				if err := writeWebSocketMessages(ctx, downstream, kind, frames); err != nil {
					return err
				}
			}
		}()
		done <- webSocketResult{peer: downstream, err: err}
	}()
	result := <-done
	closeWebSocketPeer(result.peer, result.err)
	cancel()
	downstream.CloseNow()
	upstream.CloseNow()
	<-done
	err = result.err
	if websocket.CloseStatus(err) == websocket.StatusNormalClosure || websocket.CloseStatus(err) == websocket.StatusGoingAway {
		err = nil
	}
	return http.StatusSwitchingProtocols, err
}
