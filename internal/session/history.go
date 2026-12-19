package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

type Timing struct {
	Started      time.Time      `json:"received_at"`
	Finished     time.Time      `json:"completed_at"`
	Status       int            `json:"http_status"`
	Attempts     int            `json:"attempts"`
	Outcome      string         `json:"outcome"`
	MaskStatus   string         `json:"mask_status"`
	MaskStart    time.Time      `json:"mask_started_at,omitzero"`
	MaskEnd      time.Time      `json:"mask_finished_at,omitzero"`
	Duration     float64        `json:"mask_duration_ms"`
	RestoreFirst time.Time      `json:"restore_first_at,omitzero"`
	RestoreLast  time.Time      `json:"restore_last_at,omitzero"`
	Kinds        map[string]int `json:"kinds,omitempty"`
	Warnings     map[string]int `json:"warnings,omitempty"`
	Bypass       string         `json:"bypass,omitempty"`
}

type boundary struct {
	identity
	Timing
	Model       string          `json:"model"`
	ResponseID  string          `json:"response_id,omitempty"`
	Previous    string          `json:"previous_response_id,omitempty"`
	Result      string          `json:"result"`
	Usage       json.RawMessage `json:"usage,omitempty"`
	Error       json.RawMessage `json:"error,omitempty"`
	Prefix      int             `json:"prefix"`
	InputHead   int             `json:"input_head"`
	OutputHead  int             `json:"output_head"`
	InputCount  int             `json:"input_count"`
	OutputCount int             `json:"output_count"`
	Context     int             `json:"context,omitempty"`
	MaskedItems []int           `json:"masked_items,omitempty"`
	NewMasks    []int           `json:"first_masked_items,omitempty"`
	MissingBase bool            `json:"missing_base,omitempty"`
}

type event struct {
	At      time.Time       `json:"timestamp"`
	Type    string          `json:"type"`
	Request string          `json:"request_id,omitempty"`
	Seq     int             `json:"seq,omitempty"`
	Parent  int             `json:"parent,omitempty"`
	Source  string          `json:"source,omitempty"`
	Blob    string          `json:"blob,omitempty"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

type link struct {
	parent int
	hash   [32]byte
}

type history struct {
	edges     map[link]int
	responses map[string]int
	masked    map[int]bool
	count     int
	contexts  map[[32]byte]int
}

func newHistory() *history {
	return &history{edges: make(map[link]int), responses: make(map[string]int), masked: make(map[int]bool), contexts: make(map[[32]byte]int)}
}

func decode(raw []byte) any {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if d.Decode(&v) != nil {
		return nil
	}
	return v
}

func omitAttachments(v any) any {
	switch x := v.(type) {
	case []any:
		for i, value := range x {
			x[i] = omitAttachments(value)
		}
	case map[string]any:
		typ, _ := x["type"].(string)
		switch typ {
		case "input_image", "input_file", "input_audio", "output_image", "image_url", "image_generation_call", "file", "audio":
			return map[string]any{"type": typ, "attachment_omitted": true, "digest": digest(string(encode(x)))}
		}
		for key, value := range x {
			switch key {
			case "image_url", "file_data", "audio_data", "file_url", "partial_image_b64":
				x[key] = map[string]any{"attachment_omitted": true, "digest": digest(string(encode(value)))}
			default:
				x[key] = omitAttachments(value)
			}
		}
	case string:
		if strings.HasPrefix(x, "data:") && strings.Contains(x, ";base64,") {
			return map[string]any{"attachment_omitted": true, "digest": digest(x)}
		}
	}
	return v
}

func sanitized(raw json.RawMessage, attachments bool) json.RawMessage {
	if attachments || len(raw) == 0 {
		return raw
	}
	return encode(omitAttachments(decode(raw)))
}

func fingerprint(raw json.RawMessage) [32]byte {
	obj, ok := decode(raw).(map[string]any)
	if !ok {
		return sha256.Sum256(raw)
	}
	if obj["type"] == nil && obj["role"] != nil {
		obj["type"] = "message"
	}
	switch obj["type"] {
	case "message", "function_call", "custom_tool_call", "reasoning":
		delete(obj, "id")
		delete(obj, "status")
	}
	if obj["type"] == "message" {
		if text, ok := obj["content"].(string); ok {
			typ := "input_text"
			if obj["role"] == "assistant" {
				typ = "output_text"
			}
			obj["content"] = []any{map[string]any{"text": text, "type": typ}}
		}
		parts, _ := obj["content"].([]any)
		for _, v := range parts {
			part, _ := v.(map[string]any)
			for _, k := range []string{"annotations", "logprobs"} {
				if a, ok := part[k].([]any); ok && len(a) == 0 {
					delete(part, k)
				}
			}
		}
	}
	return sha256.Sum256(encode(obj))
}

func (h *history) apply(e event) error {
	switch e.Type {
	case "response_item":
		if e.Seq != h.count+1 || e.Parent < 0 || e.Parent > h.count {
			return errors.New("invalid item reference")
		}
		h.edges[link{e.Parent, fingerprint(e.Payload)}] = e.Seq
		h.edges[link{e.Parent, sha256.Sum256(e.Payload)}] = e.Seq
		h.count = e.Seq
	case "context":
		h.contexts[sha256.Sum256(e.Payload)] = e.Seq
	case "request":
		var b boundary
		if err := json.Unmarshal(e.Payload, &b); err != nil {
			return err
		}
		if b.ResponseID != "" {
			h.responses[b.Thread+"\x00"+b.ResponseID] = b.OutputHead
		}
		for _, seq := range b.MaskedItems {
			h.masked[seq] = true
		}
	}
	return nil
}

func (h *history) appendItem(events *[]event, raw json.RawMessage, parent int, source string, c *Capture) (int, bool) {
	quick := link{parent, sha256.Sum256(raw)}
	if seq := h.edges[quick]; seq != 0 {
		return seq, false
	}
	safe := sanitized(raw, c.store.cfg.attachments)
	key := link{parent, fingerprint(safe)}
	if seq := h.edges[key]; seq != 0 {
		if len(h.edges) < 3*h.count {
			h.edges[quick] = seq
		}
		return seq, false
	}
	at := c.timing.Started
	if source == "output" {
		at = c.timing.Finished
	}
	h.count++
	h.edges[key] = h.count
	h.edges[quick] = h.count
	*events = append(*events, event{At: at, Type: "response_item", Request: c.request, Source: source, Parent: parent, Seq: h.count, Payload: safe})
	return h.count, true
}

func (h *history) batch(c *Capture, data requestData, id identity, out responseData) ([]event, error) {
	items := data.Input
	var masked []json.RawMessage
	if len(c.masked) > 0 {
		var wire struct {
			Input inputList `json:"input"`
		}
		if json.Unmarshal(c.masked, &wire) == nil {
			masked = wire.Input
		}
	}
	b := boundary{
		Timing: c.timing, identity: id, Model: cleanModel(data.Model),
		ResponseID: out.ID, Previous: data.Previous, Usage: out.Usage,
		Result: first(out.Status, "completed"), InputCount: len(items), OutputCount: len(out.Output),
		Error: sanitized(out.Error, c.store.cfg.attachments),
	}
	if b.Outcome == "client_cancelled" || b.Outcome == "response_stream_error" || c.truncated {
		b.Result = "incomplete"
	}
	if b.Status >= 400 {
		b.Result = "failed"
	}
	var events []event
	if len(data.Tools) > 0 || len(data.Instructions) > 0 {
		raw := sanitized(encode(map[string]any{"tools": data.Tools, "instructions": data.Instructions}), c.store.cfg.attachments)
		key := sha256.Sum256(raw)
		if h.contexts[key] == 0 {
			h.contexts[key] = len(h.contexts) + 1
			events = append(events, event{At: b.Started, Type: "context", Request: c.request, Seq: h.contexts[key], Payload: raw})
		}
		b.Context = h.contexts[key]
	}
	head := 0
	if data.Previous != "" {
		var found bool
		head, found = h.responses[b.Thread+"\x00"+data.Previous]
		b.MissingBase = !found
	}
	for i, item := range items {
		var added bool
		head, added = h.appendItem(&events, item, head, "input", c)
		if !added && b.Prefix == i {
			b.Prefix++
		}
		if i < len(masked) && !bytes.Equal(masked[i], item) && fingerprint(item) != fingerprint(masked[i]) {
			b.MaskedItems = append(b.MaskedItems, head)
			if !h.masked[head] {
				b.NewMasks = append(b.NewMasks, head)
			}
		}
	}
	b.InputHead = head
	for _, item := range out.Output {
		head, _ = h.appendItem(&events, item, head, "output", c)
	}
	b.OutputHead = head
	if len(c.rawSSE) > 0 {
		events = append(events, event{At: b.Finished, Type: "sse", Request: c.request, Payload: encode(string(c.rawSSE))})
	}
	end := event{At: b.Finished, Type: "request", Request: c.request, Payload: encode(b)}
	return append(events, end), h.apply(end)
}
