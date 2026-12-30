package main

import (
	"bytes"
	"io"
	"mime"
	"net/http"
	"strings"

	"github.com/k0ngk0ng/cpa-guard/internal/mask"
)

type usageBody struct {
	io.ReadCloser
	meter                       tokenMeter
	remaining                   int64
	encoding                    string
	stream, finished, oversized bool
	partialLine                 bool
	buffer                      []byte
}

func trackTokenUsage(r *http.Request, res *http.Response, counter *mask.CreditMeter) {
	if counter == nil || r.Method != http.MethodPost || res.StatusCode < 200 || res.StatusCode >= 300 {
		return
	}
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	encoding := strings.ToLower(strings.TrimSpace(res.Header.Get("Content-Encoding")))
	if encoding == "identity" {
		encoding = ""
	}
	res.Body = &usageBody{
		ReadCloser: res.Body,
		meter:      tokenMeter{counter: counter, record: mask.RequestRecordFrom(r.Context())},
		remaining:  res.ContentLength,
		encoding:   encoding,
		stream:     media == "text/event-stream",
	}
}

func (b *usageBody) collect(data []byte) {
	if b.oversized {
		return
	}
	if len(data) > completionReadLimit-len(b.buffer) {
		b.oversized = true
		b.buffer = nil
		return
	}
	b.buffer = append(b.buffer, data...)
}

func (b *usageBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.finished {
		return n, err
	}
	if b.stream && b.encoding == "" {
		b.events(p[:n])
	} else {
		b.collect(p[:n])
	}
	b.remaining -= int64(n)
	if err != nil || b.remaining == 0 {
		b.finish()
	}
	return n, err
}

func (b *usageBody) Close() error {
	b.finish()
	return b.ReadCloser.Close()
}

func (b *usageBody) finish() {
	if b.finished {
		return
	}
	b.finished = true
	if b.encoding != "" && !b.oversized {
		body, err := decodeResponse(bytes.NewReader(b.buffer), b.encoding)
		b.buffer = nil
		if err == nil {
			raw, err := io.ReadAll(io.LimitReader(body, completionReadLimit+1))
			body.Close()
			if err == nil && len(raw) <= completionReadLimit {
				if b.stream {
					b.events(raw)
				} else {
					b.buffer = raw
				}
			}
		}
	}
	if b.stream {
		b.events([]byte("\n\n"))
	} else if !b.oversized {
		b.meter.parse(b.buffer)
	}
	if b.meter.charged == 0 {
		b.meter.record.MissingUsage()
	}
}

func (b *usageBody) events(data []byte) {
	for len(data) > 0 {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			b.collect(data)
			b.partialLine = b.partialLine || len(bytes.TrimSuffix(data, []byte("\r"))) > 0
			return
		}
		line := data[:end+1]
		if !b.partialLine && (end == 0 || end == 1 && line[0] == '\r') {
			b.parseEvent()
			b.buffer = b.buffer[:0]
			b.oversized = false
		} else {
			b.collect(line)
		}
		b.partialLine = false
		data = data[end+1:]
	}
}

func (b *usageBody) parseEvent() {
	if !bytes.Contains(b.buffer, []byte("usage")) && !bytes.Contains(b.buffer, []byte(`"model"`)) {
		return
	}
	var data []byte
	for line := range bytes.SplitSeq(b.buffer, []byte("\n")) {
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, value...)
			data = append(data, '\n')
		}
	}
	b.meter.parse(data)
}
