package session

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"os"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const queueBytes = 128 << 20
const maxResponse = 24 << 20
const maxInput = 64 << 20

type Status uint8

const (
	Accepted Status = iota
	KeyExcluded
	Unrecognized
	InvalidIdentity
	Unsupported
	LimitExceeded
	Failed
)

type Reporter func(Status, string)

func (report Reporter) update(status Status, id string) {
	if report != nil {
		report(status, id)
	}
}

func (report Reporter) skip(status Status) *Capture {
	report.update(status, "")
	return nil
}

type Capture struct {
	http.ResponseWriter
	store                             *Store
	request, key, label               string
	hints                             hints
	timing                            Timing
	report                            Reporter
	input, masked                     []byte
	spool                             *os.File
	size, reserved                    int64
	body                              bytes.Buffer
	rawSSE                            []byte
	events                            *stream
	started, truncated                bool
	requestEncoding, responseEncoding string
	received                          int
}

type Source struct {
	RequestID, KeyID, KeyLabel, Path string
	Data                             []byte
	Size                             int64
	Report                           Reporter
}

func (s *Store) Begin(w http.ResponseWriter, r *http.Request, src Source) *Capture {
	if s == nil || r.Method != http.MethodPost || r.URL.RawPath != "" || (r.URL.Path != "/v1/responses" && r.URL.Path != "/v1/responses/compact") {
		return nil
	}
	if src.KeyID == "" || (!s.cfg.keys[src.KeyID] && !s.cfg.keys["*"]) {
		return src.Report.skip(KeyExcluded)
	}
	hints, ok := clientHints(r)
	if !ok {
		return src.Report.skip(Unrecognized)
	}
	kind, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if src.Size <= 0 || kind != "application/json" {
		return src.Report.skip(Unsupported)
	}
	encoding := strings.ToLower(r.Header.Get("Content-Encoding"))
	if encoding == "identity" {
		encoding = ""
	}
	if encoding != "" && encoding != "gzip" && encoding != "zstd" {
		return src.Report.skip(Unsupported)
	}
	fromHeaders := hints.agent || hints.core.Session != "" || hints.core.Thread != ""
	if !fromHeaders && src.Path == "" && encoding == "" && !bytes.Contains(src.Data, []byte(`"client_metadata"`)) {
		return src.Report.skip(Unrecognized)
	}
	c := &Capture{
		ResponseWriter: w, store: s, hints: hints, request: src.RequestID,
		key: src.KeyID, label: src.KeyLabel, input: src.Data, size: src.Size,
		report: src.Report, requestEncoding: encoding,
	}
	if src.Size > maxInput || !c.reserve(src.Size) {
		s.drop()
		return src.Report.skip(LimitExceeded)
	}
	if src.Path != "" {
		file, err := os.Open(src.Path)
		if err != nil {
			s.drop()
			c.release()
			return src.Report.skip(Failed)
		}
		c.spool = file
	}
	if !fromHeaders {
		b, err := c.readInput()
		var header struct {
			Client clientMetadata `json:"client_metadata"`
		}
		if err == nil && !bytes.Contains(b, []byte(`"client_metadata"`)) {
			c.release()
			return src.Report.skip(Unrecognized)
		}
		if err != nil || json.Unmarshal(b, &header) != nil {
			c.release()
			return src.Report.skip(Unsupported)
		}
		if _, status := hints.identify(header.Client, src.RequestID); status != Accepted {
			c.release()
			return src.Report.skip(status)
		}
		c.input = b
		c.requestEncoding = ""
	}
	c.report.update(Accepted, "")
	return c
}

func (c *Capture) reserve(n int64) bool {
	if c.store.pending.Add(n) > queueBytes {
		c.store.pending.Add(-n)
		return false
	}
	c.reserved += n
	return true
}

func (c *Capture) release() {
	if c.spool != nil {
		c.spool.Close()
	}
	c.store.pending.Add(-c.reserved)
}

func (c *Capture) readInput() ([]byte, error) {
	b := c.input
	if c.spool != nil {
		b = make([]byte, c.size)
		_, err := io.ReadFull(c.spool, b)
		c.spool.Close()
		c.spool = nil
		if err != nil {
			return nil, err
		}
	}
	if c.requestEncoding != "" {
		return c.inflate(b, c.requestEncoding, maxInput)
	}
	return b, nil
}

func (c *Capture) inflate(b []byte, encoding string, limit int64) ([]byte, error) {
	var reader io.ReadCloser
	if encoding == "zstd" {
		decoder, err := zstd.NewReader(bytes.NewReader(b), zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(uint64(limit)), zstd.WithDecodeBuffersBelow(0))
		if err != nil {
			return nil, err
		}
		reader = decoder.IOReadCloser()
	} else {
		decoder, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		reader = decoder
	}
	defer reader.Close()
	var result bytes.Buffer
	chunk := make([]byte, 32<<10)
	for {
		n, err := reader.Read(chunk)
		if int64(result.Len()+n) > limit || !c.reserve(int64(n)) {
			return nil, errors.New("archive size exceeded")
		}
		result.Write(chunk[:n])
		if err == io.EOF {
			return result.Bytes(), nil
		}
		if err != nil {
			return result.Bytes(), err
		}
	}
}

func (c *Capture) Write(p []byte) (int, error) {
	n, err := c.ResponseWriter.Write(p)
	if n > 0 && !c.truncated {
		c.observe(p[:n])
	}
	return n, err
}

func (c *Capture) observe(b []byte) {
	if !c.started {
		c.started = true
		encoding := strings.ToLower(c.Header().Get("Content-Encoding"))
		if encoding == "gzip" || encoding == "zstd" {
			c.responseEncoding = encoding
		} else if encoding != "" && encoding != "identity" {
			c.truncated = true
			return
		}
		media, _, _ := mime.ParseMediaType(c.Header().Get("Content-Type"))
		if media == "text/event-stream" {
			c.events = &stream{filterMedia: c.store.cfg.rawSSE && !c.store.cfg.attachments}
		}
	}
	if c.received+len(b) > maxResponse || !c.reserve(int64(len(b))) {
		c.truncated = true
		return
	}
	c.received += len(b)
	if c.responseEncoding != "" || c.events == nil {
		c.body.Write(b)
		return
	}
	c.sse(b)
}

func (c *Capture) sse(b []byte) {
	c.events.write(b)
	if c.store.cfg.rawSSE {
		if !c.store.cfg.attachments && (c.events.hasMedia || c.events.malformed) {
			c.rawSSE = nil
			return
		}
		if !c.reserve(int64(len(b))) {
			c.rawSSE = nil
			c.truncated = true
			return
		}
		c.rawSSE = append(c.rawSSE, b...)
	}
}

func (c *Capture) Flush()                      { _ = c.FlushError() }
func (c *Capture) FlushError() error           { return http.NewResponseController(c.ResponseWriter).Flush() }
func (c *Capture) Unwrap() http.ResponseWriter { return c.ResponseWriter }

func (c *Capture) Finish(t Timing, masked []byte) {
	c.timing = t
	c.ResponseWriter = nil
	if t.MaskStatus == "masked" && len(masked) > 0 {
		if c.reserve(int64(len(masked))) {
			c.masked = masked
		} else {
			c.truncated = true
		}
	}
	if c.truncated {
		c.store.drop()
	}
	if !c.store.enqueue(c) {
		c.report.update(LimitExceeded, "")
		c.release()
		c.store.drop()
	}
}

func (c *Capture) output() responseData {
	b := c.body.Bytes()
	if c.responseEncoding != "" {
		raw, err := c.inflate(b, c.responseEncoding, maxResponse)
		if err != nil && !(c.events != nil && errors.Is(err, io.ErrUnexpectedEOF) && len(raw) > 0) {
			return responseData{Status: "incomplete"}
		}
		b = raw
		if c.events != nil {
			c.sse(b)
		}
	}
	if c.events != nil {
		out := c.events.finish()
		if !c.store.cfg.attachments && (c.events.hasMedia || c.events.malformed || c.truncated) {
			c.rawSSE = nil
		}
		return out
	}
	var data responseData
	if json.Unmarshal(b, &data) != nil {
		data = responseData{Status: "incomplete"}
		if len(b) > 0 && (c.store.cfg.attachments || !mediaContent(b)) {
			data.Output = []json.RawMessage{encode(map[string]string{"type": "partial_response", "text": string(b)})}
		}
	} else if data.Output == nil && len(data.Error) == 0 {
		data.Output = []json.RawMessage{b}
	}
	return data
}

func (c *Capture) process() error {
	defer c.release()
	b, err := c.readInput()
	if err != nil {
		return err
	}
	var data requestData
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}
	id, status := c.hints.identify(data.Client, c.request)
	if status != Accepted {
		c.report.update(status, "")
		return nil
	}
	archiveID := digest(c.key + "\x00" + id.Session)
	out := c.output()
	if err := c.store.append(archiveID, c, data, id, out); err != nil {
		return err
	}
	c.report.update(Accepted, archiveID)
	return nil
}
