package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const (
	completionWireLimit = 2 << 20
	completionReadLimit = 16 << 20
)

type completionWriter struct {
	http.ResponseWriter
	encoding string
	wire     bytes.Buffer
	disabled bool
	flushed  bool
}

func trackResponseCompletion(w http.ResponseWriter, r *http.Request, res *http.Response) (http.ResponseWriter, *completionWriter) {
	if r.Method != http.MethodPost || r.URL.Path != "/v1/responses" || res.StatusCode != http.StatusOK {
		return w, nil
	}
	media, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil || media != "text/event-stream" {
		return w, nil
	}
	encoding := strings.ToLower(strings.TrimSpace(strings.Join(res.Header.Values("Content-Encoding"), ",")))
	switch encoding {
	case "", "identity", "gzip", "zstd":
		tracker := &completionWriter{ResponseWriter: w, encoding: encoding}
		return tracker, tracker
	default:
		return w, nil
	}
}

func (w *completionWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if !w.disabled {
		w.flushed = false
		if err != nil || n != len(data) || n > completionWireLimit-w.wire.Len() {
			w.disabled = true
			w.wire = bytes.Buffer{}
		} else {
			w.wire.Write(data)
		}
	}
	return n, err
}

func (w *completionWriter) Flush() {
	_ = w.FlushError()
}

func (w *completionWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if err != nil {
		w.disabled = true
	}
	w.flushed = err == nil
	return err
}

func (w *completionWriter) confirmed() bool {
	if w == nil || w.disabled || !w.flushed {
		return false
	}
	body, err := decodeResponse(bytes.NewReader(w.wire.Bytes()), w.encoding)
	if err != nil {
		return false
	}
	defer body.Close()
	return hasCompletedResponse(io.LimitReader(body, completionReadLimit))
}

func decodeResponse(body io.Reader, encoding string) (io.ReadCloser, error) {
	switch encoding {
	case "gzip":
		return gzip.NewReader(body)
	case "zstd":
		reader, err := zstd.NewReader(body, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(8<<20))
		if err != nil {
			return nil, err
		}
		return reader.IOReadCloser(), nil
	case "", "identity":
		return io.NopCloser(body), nil
	default:
		return nil, http.ErrNotSupported
	}
}

func hasCompletedResponse(body io.Reader) bool {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(nil, completionWireLimit)
	var data bytes.Buffer
	var name string
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 {
			if (name == "" || name == "response.completed") && bytes.Contains(data.Bytes(), []byte("response.completed")) {
				var event struct {
					Type     string `json:"type"`
					Response struct {
						ID     string `json:"id"`
						Status string `json:"status"`
					} `json:"response"`
				}
				if json.Unmarshal(data.Bytes(), &event) == nil && event.Type == "response.completed" &&
					event.Response.ID != "" && event.Response.Status == "completed" {
					return true
				}
			}
			data.Reset()
			name = ""
		} else if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if data.Len()+len(value)+1 > completionWireLimit {
				return false
			}
			data.Write(value)
			data.WriteByte('\n')
		} else if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			name = strings.TrimSpace(string(value))
		}
	}
	return false
}
