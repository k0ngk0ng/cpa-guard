package session

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

type responseData struct {
	ID     string            `json:"id"`
	Status string            `json:"status"`
	Usage  json.RawMessage   `json:"usage"`
	Error  json.RawMessage   `json:"error"`
	Output []json.RawMessage `json:"output"`
}

type part struct {
	item     json.RawMessage
	kind     string
	text     map[int]*strings.Builder
	complete bool
}

func (p *part) payload() json.RawMessage {
	if p.complete || len(p.text) == 0 {
		return p.item
	}
	item := map[string]any{}
	if raw, ok := decode(p.item).(map[string]any); ok {
		item = raw
	}
	item["type"] = p.kind
	var content []any
	for _, index := range indices(p.text) {
		text := p.text[index].String()
		switch p.kind {
		case "function_call":
			item["arguments"] = text
		case "custom_tool_call":
			item["input"] = text
		case "reasoning":
			content = append(content, map[string]string{"type": "summary_text", "text": text})
		default:
			content = append(content, map[string]string{"type": "output_text", "text": text})
		}
	}
	if p.kind == "message" {
		item["role"] = "assistant"
		item["content"] = content
	}
	if p.kind == "reasoning" {
		item["summary"] = content
	}
	return encode(item)
}

func indices[T any](m map[int]T) []int {
	out := make([]int, 0, len(m))
	for i := range m {
		out = append(out, i)
	}
	slices.Sort(out)
	return out
}

type stream struct {
	line, data                                 []byte
	event                                      string
	parts                                      map[int]*part
	response                                   responseData
	terminal, malformed, hasMedia, filterMedia bool
}

func (s *stream) write(b []byte) {
	for len(b) > 0 {
		line, rest, ok := bytes.Cut(b, []byte("\n"))
		s.line = append(s.line, line...)
		if !ok {
			return
		}
		s.readLine(bytes.TrimSuffix(s.line, []byte("\r")))
		s.line = s.line[:0]
		b = rest
	}
}

func (s *stream) readLine(line []byte) {
	if len(line) == 0 {
		if len(s.data) > 0 {
			s.process(s.data)
		}
		s.data = s.data[:0]
		s.event = ""
		return
	}
	key, value, _ := bytes.Cut(line, []byte(":"))
	value = bytes.TrimPrefix(value, []byte(" "))
	switch string(key) {
	case "event":
		s.event = string(value)
	case "data":
		if len(s.data) > 0 {
			s.data = append(s.data, '\n')
		}
		s.data = append(s.data, value...)
	}
}

func mediaContent(b []byte) bool {
	for _, word := range []string{"image", "audio", "file_data", "file_url", "input_file", "base64,", "\\u00"} {
		if bytes.Contains(b, []byte(word)) {
			return true
		}
	}
	return false
}

func (s *stream) process(data []byte) {
	if s.filterMedia && !s.hasMedia && (mediaContent(data) || mediaContent([]byte(s.event))) {
		s.hasMedia = true
	}
	if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
		s.terminal = true
		return
	}
	var e struct {
		Type      string          `json:"type"`
		Index     int             `json:"output_index"`
		Content   int             `json:"content_index"`
		Summary   int             `json:"summary_index"`
		Item      json.RawMessage `json:"item"`
		Delta     string          `json:"delta"`
		Text      string          `json:"text"`
		Arguments string          `json:"arguments"`
		Input     string          `json:"input"`
		Response  responseData    `json:"response"`
		Error     json.RawMessage `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil {
		s.malformed = true
		return
	}
	typ := first(e.Type, s.event)
	switch typ {
	case "response.created", "response.in_progress":
		s.response.ID = first(e.Response.ID, s.response.ID)
		return
	case "response.completed", "response.incomplete", "response.failed", "error":
		s.terminal = true
		e.Response.ID = first(e.Response.ID, s.response.ID)
		s.response = e.Response
		if typ != "response.completed" {
			s.response.Status = strings.TrimPrefix(typ, "response.")
			if s.response.Status == "error" {
				s.response.Status = "failed"
				s.response.Error = e.Error
				if len(e.Error) == 0 {
					s.response.Error = bytes.Clone(data)
				}
			}
		}
		return
	}
	if e.Index < 0 || e.Index >= 65536 || e.Content < 0 || e.Content >= 65536 || e.Summary < 0 || e.Summary >= 65536 {
		s.malformed = true
		return
	}
	if s.parts == nil {
		s.parts = make(map[int]*part)
	}
	p := s.parts[e.Index]
	if p == nil {
		p = &part{text: make(map[int]*strings.Builder)}
		s.parts[e.Index] = p
	}
	if p.complete {
		return
	}
	var value string
	switch typ {
	case "response.output_item.added", "response.output_item.done":
		if len(e.Item) > 0 {
			p.item = e.Item
			p.complete = typ == "response.output_item.done"
			if p.complete {
				p.text = nil
			}
		}
		return
	case "response.output_text.delta", "response.output_text.done", "":
		p.kind = "message"
		value = first(e.Delta, e.Text)
	case "response.function_call_arguments.delta", "response.function_call_arguments.done":
		p.kind = "function_call"
		value = first(e.Delta, e.Arguments)
	case "response.custom_tool_call_input.delta", "response.custom_tool_call_input.done":
		p.kind = "custom_tool_call"
		value = first(e.Delta, e.Input)
	case "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done":
		p.kind = "reasoning"
		e.Content = e.Summary
		value = first(e.Delta, e.Text)
	default:
		return
	}
	if value == "" {
		return
	}
	if p.text[e.Content] == nil || strings.HasSuffix(typ, ".done") {
		p.text[e.Content] = &strings.Builder{}
	}
	p.text[e.Content].WriteString(value)
}

func (s *stream) finish() responseData {
	if len(s.line) > 0 {
		s.readLine(s.line)
	}
	s.readLine(nil)
	r := s.response
	for _, idx := range indices(s.parts) {
		if idx < 0 {
			continue
		}
		item := s.parts[idx].payload()
		if len(item) == 0 {
			continue
		}
		if idx >= len(s.response.Output) {
			r.Output = append(r.Output, item)
		} else if len(r.Output[idx]) == 0 {
			r.Output[idx] = item
		}
	}
	if (!s.terminal || s.malformed) && (r.Status == "" || r.Status == "completed") {
		r.Status = "incomplete"
	}
	return r
}
