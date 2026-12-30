package main

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"os"
	"strings"

	"github.com/k0ngk0ng/cpa-guard/internal/mask"
)

type tokenUsage struct {
	Total      int64 `json:"total_tokens"`
	Input      int64 `json:"input_tokens"`
	Output     int64 `json:"output_tokens"`
	Prompt     int64 `json:"prompt_tokens"`
	Completion int64 `json:"completion_tokens"`
	CacheRead  int64 `json:"cache_read_input_tokens"`
	CacheWrite int64 `json:"cache_creation_input_tokens"`
}

type usageEnvelope struct {
	ID    string      `json:"id"`
	Model string      `json:"model"`
	Usage *tokenUsage `json:"usage"`
}

type usageEvent struct {
	usageEnvelope
	Type     string        `json:"type"`
	Response usageEnvelope `json:"response"`
	Message  usageEnvelope `json:"message"`
	Metadata *struct {
		Total      int64 `json:"totalTokenCount"`
		Prompt     int64 `json:"promptTokenCount"`
		Candidates int64 `json:"candidatesTokenCount"`
		Thoughts   int64 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
}

func (event usageEvent) counts() (input, output, total int64) {
	usage := event.Usage
	switch {
	case event.Response.Usage != nil:
		usage = event.Response.Usage
	case event.Message.Usage != nil:
		usage = event.Message.Usage
	case event.Metadata != nil:
		m := event.Metadata
		if !validTokenCounts(m.Total, m.Prompt, m.Candidates, m.Thoughts) {
			return 0, 0, 0
		}
		return m.Prompt, sumTokens(m.Candidates, m.Thoughts), m.Total
	}
	if usage == nil || !validTokenCounts(usage.Total, usage.Input, usage.Output, usage.Prompt, usage.Completion, usage.CacheRead, usage.CacheWrite) {
		return 0, 0, 0
	}
	return sumTokens(max(usage.Input, usage.Prompt), usage.CacheRead, usage.CacheWrite), max(usage.Output, usage.Completion), usage.Total
}

func sumTokens(values ...int64) int64 {
	var total int64
	for _, n := range values {
		total += min(n, math.MaxInt64-total)
	}
	return total
}

func validTokenCounts(values ...int64) bool {
	for _, n := range values {
		if n < 0 {
			return false
		}
	}
	return true
}

type tokenMeter struct {
	counter                *mask.CreditMeter
	model                  string
	record                 *mask.RequestRecord
	input, output, charged int64
}

func (meter *tokenMeter) observe(event usageEvent) {
	for _, model := range []string{event.Response.Model, event.Message.Model, event.Model} {
		if model != "" {
			meter.model = model
			break
		}
	}
	input, output, total := event.counts()
	if input == 0 && output == 0 && total == 0 {
		return
	}
	meter.input = max(meter.input, input)
	meter.output = max(meter.output, output)
	if total == 0 {
		total = sumTokens(meter.input, meter.output)
	}
	if total > meter.charged {
		meter.counter.Charge(total-meter.charged, meter.model, meter.record)
		meter.charged = total
	}
}

func (meter *tokenMeter) parse(data []byte) {
	if !bytes.Contains(data, []byte("usage")) && !bytes.Contains(data, []byte(`"model"`)) {
		return
	}
	data = bytes.TrimSpace(data)
	if data[0] == '[' {
		meter.parseGeminiStream(data)
		return
	}
	var event usageEvent
	if json.Unmarshal(data, &event) == nil && event.Type != "error" && event.Type != "response.failed" {
		meter.observe(event)
	}
}

func (meter *tokenMeter) parseGeminiStream(data []byte) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if _, err := decoder.Token(); err != nil {
		return
	}
	var last usageEvent
	for decoder.More() {
		var event usageEvent
		if decoder.Decode(&event) != nil {
			return
		}
		if event.Metadata != nil {
			last = event
		}
	}
	if end, err := decoder.Token(); err == nil && end == json.Delim(']') && len(bytes.TrimSpace(data[decoder.InputOffset():])) == 0 {
		meter.observe(last)
	}
}

func requestCreditModel(r *http.Request, body *spooledBody) string {
	if body == nil {
		return ""
	}
	var wire io.Reader = bytes.NewReader(body.data)
	if body.path != "" {
		file, err := os.Open(body.path)
		if err != nil {
			return ""
		}
		defer file.Close()
		wire = file
	}
	decoded, err := decodeResponse(wire, strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Encoding"))))
	if err != nil {
		return ""
	}
	defer decoded.Close()
	var source struct {
		Model string `json:"model"`
	}
	if json.NewDecoder(io.LimitReader(decoded, completionReadLimit)).Decode(&source) != nil || len(source.Model) > 512 {
		return ""
	}
	return source.Model
}

func includeStreamUsage(r *http.Request, body *spooledBody) *spooledBody {
	if r.Method != http.MethodPost || (r.URL.Path != "/v1/chat/completions" && r.URL.Path != "/v1/completions") || body == nil || body.size > mask.MaxBodyBytes {
		return body
	}
	data := body.data
	if body.path != "" {
		var err error
		data, err = os.ReadFile(body.path)
		if err != nil {
			return body
		}
	}
	var request map[string]json.RawMessage
	if json.Unmarshal(data, &request) != nil || !bytes.Equal(request["stream"], []byte("true")) {
		return body
	}
	options := make(map[string]json.RawMessage)
	if raw := request["stream_options"]; len(raw) > 0 && !bytes.Equal(raw, []byte("null")) {
		if json.Unmarshal(raw, &options) != nil || bytes.Equal(options["include_usage"], []byte("true")) {
			return body
		}
	}
	options["include_usage"] = json.RawMessage("true")
	updated, err := json.Marshal(options)
	if err != nil {
		return body
	}
	request["stream_options"] = updated
	data, err = json.Marshal(request)
	if err != nil {
		return body
	}
	return &spooledBody{data: data, size: int64(len(data))}
}
