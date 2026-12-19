package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode"
)

type identity struct {
	Session string `json:"session_id,omitempty"`
	Thread  string `json:"thread_id,omitempty"`
	Parent  string `json:"parent_thread_id,omitempty"`
	Turn    string `json:"turn_id,omitempty"`
	Kind    string `json:"request_kind,omitempty"`
	Fork    string `json:"forked_from_thread_id,omitempty"`
	Window  string `json:"context_window_id,omitempty"`
}

type clientMetadata struct {
	identity
	Originator string `json:"originator"`
	Metadata   string `json:"x-codex-turn-metadata"`
}

type requestData struct {
	Model        string          `json:"model"`
	Input        inputList       `json:"input"`
	Instructions json.RawMessage `json:"instructions"`
	Tools        json.RawMessage `json:"tools"`
	Previous     string          `json:"previous_response_id"`
	Client       clientMetadata  `json:"client_metadata"`
}

func codexProduct(value string) bool {
	name, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(value)), "/")
	switch name {
	case "codex", "codex-cli", "codex-tui", "codex_cli_rs", "codex_cli", "codex_tui", "codex_exec",
		"codex_vscode", "codex_desktop", "codex desktop", "codex_app_server", "codex_sdk_ts", "codex_sdk_py", "codex_web", "codex_atlas", "codex-ios", "codex_android":
		return true
	}
	return false
}

func validID(id string) bool {
	if len(id) > 192 {
		return false
	}
	for _, r := range id {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func metadata(value string) identity {
	var m identity
	if len(value) > 32768 || json.Unmarshal([]byte(value), &m) != nil {
		return identity{}
	}
	return m
}

type hints struct {
	core                    identity
	session, thread, parent string
	agent, compact          bool
}

func clientHints(r *http.Request) (hints, bool) {
	var h hints
	if r.Method != "POST" || r.URL.RawPath != "" || (r.URL.Path != "/v1/responses" && r.URL.Path != "/v1/responses/compact") {
		return h, false
	}
	for _, name := range []string{"Originator", "Session-Id", "Session_id", "Thread-Id", "X-Codex-Turn-Metadata"} {
		if len(r.Header.Values(name)) > 1 {
			return h, false
		}
	}
	origin := r.Header.Get("Originator")
	if origin != "" && !codexProduct(origin) {
		return h, false
	}
	h.core = metadata(r.Header.Get("X-Codex-Turn-Metadata"))
	h.agent = codexProduct(origin) || codexProduct(r.UserAgent())
	h.session = first(r.Header.Get("Session-Id"), r.Header.Get("Session_id"))
	h.thread = r.Header.Get("Thread-Id")
	h.parent = r.Header.Get("X-Codex-Parent-Thread-Id")
	h.compact = r.URL.Path == "/v1/responses/compact"
	return h, true
}

func (h hints) identify(c clientMetadata, fallback string) (identity, bool) {
	meta := metadata(c.Metadata)
	if c.Originator != "" && !codexProduct(c.Originator) {
		return identity{}, false
	}
	if !h.agent && !codexProduct(c.Originator) && meta.Thread == "" && meta.Session == "" && h.core.Thread == "" && h.core.Session == "" {
		return identity{}, false
	}
	id := identity{
		Thread: first(meta.Thread, c.Thread, h.core.Thread, h.thread),
		Parent: first(meta.Parent, c.Parent, h.core.Parent, h.parent),
		Turn:   first(meta.Turn, c.Turn, h.core.Turn),
		Kind:   first(meta.Kind, c.Kind, h.core.Kind, "turn"),
		Fork:   first(meta.Fork, c.Fork, h.core.Fork),
		Window: first(meta.Window, c.Window, h.core.Window),
	}
	id.Session = first(meta.Session, c.Session, h.core.Session, h.session, id.Thread, fallback)
	id.Thread = first(id.Thread, id.Session)
	if h.compact {
		id.Kind = "compaction"
	}
	for _, v := range []string{id.Session, id.Thread, id.Parent, id.Turn, id.Kind, id.Fork, id.Window} {
		if !validID(v) {
			return identity{}, false
		}
	}
	return id, true
}

type inputList []json.RawMessage

func (items *inputList) UnmarshalJSON(data []byte) error {
	data = bytes.TrimSpace(data)
	if len(data) > 0 && data[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return err
		}
		*items = inputList{encode(map[string]any{"type": "message", "role": "user", "content": []any{map[string]string{"type": "input_text", "text": s}}})}
		return nil
	}
	if len(data) == 0 || data[0] != '[' {
		return errors.New("invalid Codex input")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if _, err := dec.Token(); err != nil {
		return err
	}
	*items = nil
	for dec.More() {
		if len(*items) >= 65536 {
			return errors.New("Codex input item limit exceeded")
		}
		var item json.RawMessage
		if err := dec.Decode(&item); err != nil {
			return err
		}
		*items = append(*items, item)
	}
	_, err := dec.Token()
	return err
}

func encode(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func cleanModel(s string) string {
	if len(s) > 256 || strings.IndexFunc(s, unicode.IsControl) >= 0 {
		return ""
	}
	return s
}
