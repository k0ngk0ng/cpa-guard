package session

import (
	"encoding/json"
	"strings"
	"time"
)

type transcript struct {
	encoder *json.Encoder
	turn    string
	last    time.Time
}

func (tr *transcript) emit(at time.Time, body map[string]any) error {
	return tr.encoder.Encode(event{Type: "event_msg", At: at, Payload: encode(body)})
}

func (tr *transcript) complete() error {
	if tr.turn == "" {
		return nil
	}
	return tr.emit(tr.last, map[string]any{"type": "task_complete", "turn_id": tr.turn, "completed_at": tr.last.Unix()})
}

func rolloutMessage(raw json.RawMessage) (json.RawMessage, string, string) {
	item, ok := decode(raw).(map[string]any)
	if !ok {
		return raw, "", ""
	}
	role, _ := item["role"].(string)
	if role != "user" && role != "assistant" {
		return raw, "", ""
	}
	if kind, _ := item["type"].(string); kind != "" && kind != "message" {
		return raw, "", ""
	}
	item["type"] = "message"
	typ := "input_text"
	if role == "assistant" {
		typ = "output_text"
	}
	parts, _ := item["content"].([]any)
	if text, ok := item["content"].(string); ok {
		parts = []any{map[string]any{"type": typ, "text": text}}
	}
	var texts []string
	for i, part := range parts {
		p, ok := part.(map[string]any)
		if !ok {
			continue
		}
		if p["attachment_omitted"] == true {
			p = map[string]any{"type": typ, "text": "[附件已省略]"}
			parts[i] = p
		}
		if text, ok := p["text"].(string); ok {
			if p["type"] == nil || p["type"] == "text" {
				p["type"] = typ
			}
			texts = append(texts, text)
		}
	}
	item["content"] = parts
	text := strings.Join(texts, "\n")
	if role == "user" {
		for _, prefix := range []string{"<environment_context>", "# AGENTS.md instructions", "<user_instructions>", "<turn_aborted>"} {
			if strings.HasPrefix(strings.TrimSpace(text), prefix) {
				text = ""
				break
			}
		}
	}
	return encode(item), role, text
}

func (tr *transcript) write(e event) error {
	raw, role, text := rolloutMessage(e.Payload)
	if role == "user" && text != "" {
		if err := tr.complete(); err != nil {
			return err
		}
		tr.turn = newRolloutID()
		if err := tr.emit(e.At, map[string]any{"type": "task_started", "turn_id": tr.turn, "started_at": e.At.Unix()}); err != nil {
			return err
		}
	}
	tr.last = e.At
	if err := tr.encoder.Encode(event{Type: "response_item", At: e.At, Payload: raw}); err != nil {
		return err
	}
	if text == "" {
		return nil
	}
	typ := "user_message"
	if role == "assistant" {
		typ = "agent_message"
	}
	return tr.emit(e.At, map[string]any{"type": typ, "message": text})
}
