package e2e

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func flushedStream(t *testing.T, encoding, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	var compressor interface {
		io.WriteCloser
		Flush() error
	}
	switch encoding {
	case "zstd":
		w, err := zstd.NewWriter(&buf, zstd.WithEncoderConcurrency(1))
		if err != nil {
			t.Fatal(err)
		}
		compressor = w
	case "gzip":
		compressor = gzip.NewWriter(&buf)
	default:
		return []byte(body)
	}
	defer compressor.Close()
	if _, err := io.WriteString(compressor, body); err != nil {
		t.Fatal(err)
	}
	if err := compressor.Flush(); err != nil {
		t.Fatal(err)
	}
	return bytes.Clone(buf.Bytes())
}

func TestResponsesDisconnectBeforeHTTPFinish(t *testing.T) {
	const delta = "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n\n"
	const done = "event: response.completed\r\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\r\n\r\n"
	const path = "/v1/responses"
	const sse = "text/event-stream; charset=utf-8"
	for _, tc := range []struct {
		name, path, media, encoding, tail string
		mask, completed                   bool
	}{
		{"plain", path, sse, "", done, false, true},
		{"zstdBeforeTrailer", path, sse, "zstd", done, false, true},
		{"zstdTool", path, sse, "zstd", strings.Repeat(delta, 9000) + done, false, true},
		{"gzipBeforeTrailer", path, sse, "gzip", done, false, true},
		{"masked", path, sse, "", done, true, true},
		{"dataOnly", path, sse, "", "data: {\"type\":\"response.completed\",\ndata: \"response\":{\"id\":\"resp_1\",\"status\":\"completed\"}}\n\n", false, true},
		{"inProgress", path, sse, "zstd", "", false, false},
		{"undelimited", path, sse, "", strings.TrimSuffix(done, "\r\n"), false, false},
		{"failed", path, sse, "", "data: {\"type\":\"response.failed\",\"response\":{\"status\":\"failed\"}}\n\n", false, false},
		{"noResponseID", path, sse, "", strings.Replace(done, "resp_1", "", 1), false, false},
		{"conflictingEvent", path, sse, "", strings.Replace(done, "response.completed", "response.failed", 1), false, false},
		{"doneMarker", path, sse, "", "data: [DONE]\n\n", false, false},
		{"notCompleted", path, sse, "", strings.Replace(done, "\"completed\"", "\"incomplete\"", 1), false, false},
		{"malformed", path, sse, "", "event: response.completed\ndata: {broken}\n\n", false, false},
		{"otherRoute", "/v1/chat/completions", sse, "", done, false, false},
		{"otherMedia", path, "text/plain", "", done, false, false},
		{"unsupportedEncoding", path, sse, "br", done, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := flushedStream(t, tc.encoding, delta+tc.tail)
			release := make(chan struct{})
			f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
				received(r)
				w.Header().Set("Content-Type", tc.media)
				if tc.encoding != "" {
					w.Header().Set("Content-Encoding", tc.encoding)
				}
				for _, chunk := range [][]byte{wire[:len(wire)-1], wire[len(wire)-1:]} {
					w.Write(chunk)
					w.(http.Flusher).Flush()
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}, tc.mask, "", "", "METRICS_ENABLED=true")
			defer close(release)
			if tc.mask {
				monitored(t, f)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			req, err := http.NewRequestWithContext(ctx, "POST", f.url+tc.path, strings.NewReader(`{"input":"夜莺计划","stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer completion-test-key")
			req.Header.Set("Accept-Encoding", "zstd,gzip")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data := make([]byte, len(wire))
			if _, err = io.ReadFull(res.Body, data); err != nil || !bytes.Equal(data, wire) || res.Header.Get("Content-Encoding") != tc.encoding {
				t.Fatal("stream was buffered, re-encoded or changed", err)
			}
			cancel()
			res.Body.Close()
			log := requestTiming(t, f)
			outcome, cancellations := "client_cancelled", 1
			if tc.completed {
				outcome, cancellations = "response", 0
			}
			if log.Outcome != outcome || (log.ResponseCompletedAt != nil) != tc.completed || f.requests.Load() != 1 {
				t.Errorf("expected %s with a single attempt, got %+v", outcome, log)
			}
			metrics, err := http.Get(f.url + "/metrics")
			if err != nil {
				t.Fatal(err)
			}
			defer metrics.Body.Close()
			raw, err := io.ReadAll(metrics.Body)
			if err != nil || !strings.Contains(string(raw), fmt.Sprintf("cpa_guard_client_cancellations_total %d\n", cancellations)) {
				t.Errorf("expected %d cancellations in metrics", cancellations)
			}
			if tc.mask {
				page := adminQuery(t, f, "")
				check(t, page, "已完成", "发送完成")
				if strings.Contains(page, "客户端取消") {
					t.Error("completed stream shown as cancelled")
				}
			}
		})
	}
}
