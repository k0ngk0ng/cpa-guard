package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/k0ngk0ng/cpa-guard/modules/pagor-mask/internal/guard"
)

var invalidBody = errors.New("invalid JSON payload")
var opaqueBody = errors.New("attachments require an explicit policy")
var sensitiveFieldName = errors.New("sensitive tool or metadata field name")
var sensitiveNumber = errors.New("sensitive numeric tool or metadata field requires a string")
var signedBody = errors.New("signed content would require modification")

func decode(b []byte) (any, error) {
	if !utf8.Valid(b) {
		return nil, invalidBody
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, invalidBody
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, invalidBody
	}
	return v, nil
}

func object(b []byte) (map[string]any, error) {
	v, e := decode(b)
	m, ok := v.(map[string]any)
	if e != nil || !ok || m == nil {
		return nil, invalidBody
	}
	return m, nil
}

type position struct {
	path, key                                                   string
	business, schema, signed, stream, jsonText, fragment, delta bool
}

type slot struct {
	position
	value string
	set   func(string)
}

func in(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}

func textOf(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func isAttachment(t string) bool {
	return in(t, "image", "document", "input_image", "image_url", "input_file", "file", "input_audio", "audio", "video", "video_url")
}

func isIdentifier(k string) bool {
	return in(k, "model", "id", "ids", "type", "role", "name", "object", "namespace", "server_name", "server_label", "status", "finish_reason", "stop_reason", "mimeType", "mime_type", "media_type", "prompt_cache_key", "reasoning_effort") || strings.HasSuffix(k, "_id") || strings.HasSuffix(k, "_ids") || strings.HasSuffix(k, "Id")
}

func asIndex(v any, fallback int) string {
	if n, ok := v.(json.Number); ok {
		return n.String()
	}
	return strconv.Itoa(fallback)
}

var escapePath = strings.NewReplacer("~", "~0", "/", "~1")

func pathPart(s string) string { return escapePath.Replace(s) }
func (x *pass) slots(v any, pos position, request bool) ([]slot, error) {
	var result []slot
	var visit func(any, position, int, func(string)) error
	visit = func(v any, p position, depth int, set func(string)) error {
		if depth > 128 || len(result) >= 65536 {
			return limitError
		}
		switch a := v.(type) {
		case string:
			if p.schema && !in(p.key, "description", "title") {
				return nil
			}
			result = append(result, slot{p, a, set})
		case json.Number:
			if request && p.business {
				value, err := x.mask(a.String(), secretField.MatchString(p.key))
				if err != nil {
					return err
				}
				if value != a.String() {
					return sensitiveNumber
				}
			}
		case []any:
			for i, c := range a {
				q := p
				idx := strconv.Itoa(i)
				if m, ok := c.(map[string]any); ok {
					idx = asIndex(m["index"], i)
				}
				q.path += "/" + idx
				if err := visit(c, q, depth+1, func(s string) { a[i] = s }); err != nil {
					return err
				}
			}
		case map[string]any:
			typ := textOf(a, "type")
			sealed := !p.business && (p.signed || textOf(a, "thoughtSignature") != "" || textOf(a, "thought_signature") != "" || in(typ, "thinking", "reasoning") && (textOf(a, "signature") != "" || textOf(a, "encrypted_content") != ""))
			if !p.business && !p.schema && isAttachment(typ) {
				if request && !x.policy.attachments {
					return opaqueBody
				}
				return nil
			}
			if len(a) > 65536 {
				return limitError
			}
			keys := make([]string, 0, len(a))
			for k := range a {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				c := a[k]
				q := p
				q.key = k
				q.path += "/" + pathPart(k)
				q.signed = sealed || p.stream && (typ == "thinking_delta" || typ == "signature_delta" || a["thought"] == true)
				if in(k, "functionCall", "function_call") {
					q.signed = false
				}
				promptVariable := p.path == "/prompt/variables"
				if (p.business || promptVariable) && request {
					value, err := x.mask(k, false)
					if err != nil {
						return err
					}
					if value != k {
						return sensitiveFieldName
					}
				}
				if k == "metadata" && !p.schema {
					q.business = true
				}
				if p.schema && p.key == "tools" && k == "input_examples" {
					q.schema = false
					q.business = true
				}
				if promptVariable {
					_, q.business = c.(string)
				}
				if !p.business && !p.schema && !promptVariable {
					if in(k, "inlineData", "inline_data", "fileData", "file_data", "file_id", "image_url", "input_audio", "attachments") {
						if request && !x.policy.attachments && c != nil {
							return opaqueBody
						}
						continue
					}
					if in(k, "signature", "thoughtSignature", "thought_signature", "encrypted_content") || typ == "redacted_thinking" && k == "data" {
						continue
					}
					if p.path == "" && in(k, "tools", "tool_choice", "functions", "response_format", "generationConfig", "generation_config", "output_config", "toolConfig", "tool_config", "stream_options", "reasoning") {
						q.schema = true
					}
					if p.path == "" && k == "text" {
						if _, ok := c.(map[string]any); ok {
							q.schema = true
						}
					}
					if in(k, "input_schema", "parameters", "parametersJsonSchema", "parameters_json_schema", "json_schema") {
						q.schema = true
					}
					if (strings.HasSuffix(typ, "tool_use") && k == "input") || (strings.HasSuffix(typ, "_call") && in(k, "arguments", "input", "action", "operation")) || (in(p.key, "function", "functionCall", "function_call") && in(k, "arguments", "args")) || (in(p.key, "functionResponse", "function_response") && k == "response") {
						q.business = true
					}
					if !q.business && isIdentifier(k) {
						continue
					}
				}
				_, isString := c.(string)
				q.fragment = p.stream && isString && (k == "partial_json" || k == "arguments" || k == "delta" && strings.Contains(typ, "arguments"))
				q.jsonText = isString && k == "arguments" && !p.business && !promptVariable && !q.fragment
				q.delta = p.stream && isString && (q.fragment || in(k, "text", "content", "thinking", "reasoning_content", "refusal", "delta", "reasoning", "summary_text")) && !strings.HasSuffix(typ, ".done")
				if err := visit(c, q, depth+1, func(s string) { a[k] = s }); err != nil {
					return err
				}
			}
		}
		return nil
	}
	err := visit(v, pos, 0, func(string) {})
	return result, err
}

func (x *pass) transform(v any, request bool, pos position) error {
	fields, err := x.slots(v, pos, request)
	if err != nil {
		return err
	}
	for _, f := range fields {
		if f.signed && !request {
			continue
		}
		if f.jsonText {
			if f.value == "" {
				continue
			}
			inner, err := decode([]byte(f.value))
			if err != nil {
				return invalidBody
			}
			switch inner.(type) {
			case map[string]any, []any:
			default:
				return invalidBody
			}
			if err = x.transform(inner, request, position{business: true}); err != nil {
				return err
			}
			b, e := json.Marshal(inner)
			if e != nil {
				return invalidBody
			}
			f.set(string(b))
			continue
		}
		if request {
			var hits []guard.Span
			if !f.schema && x.modelContext != nil {
				hits, err = x.detect(f.value)
				if err != nil {
					return err
				}
			}
			out, err := x.applyMask(f.value, f.business && secretField.MatchString(f.key), hits)
			if err != nil {
				return err
			}
			if f.signed && out != f.value {
				return signedBody
			}
			f.set(out)
		} else {
			f.set(x.restore(f.value, false))
			if x.restoreErr != nil {
				return x.restoreErr
			}
		}
	}
	return nil
}

var replyToken = regexp.MustCompile(`(?i)(?:\{\{?[ \t]*)?([a-z][a-z0-9_]{0,31}_[a-z2-7]{16})(?:[ \t]*\}\}?)?`)

func wordByte(b byte) bool {
	return b == '_' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

func (x *pass) restore(s string, escaped bool) string {
	if !strings.Contains(s, "_") || len(x.byToken) == 0 {
		return s
	}
	var out strings.Builder
	pos := 0
	for _, m := range replyToken.FindAllStringSubmatchIndex(s, -1) {
		start, end, a, z := m[0], m[1], m[2], m[3]
		if start == a && a > 0 && wordByte(s[a-1]) || end == z && z < len(s) && wordByte(s[z]) {
			continue
		}
		cut := z - 16
		tag := "{{" + strings.ToUpper(s[a:cut]) + strings.ToLower(s[cut:z]) + "}}"
		b, ok := x.byToken[tag]
		if !ok {
			continue
		}
		if start == a && end != z && strings.Count(s[z:end], "}") == 1 {
			end = z
		}
		if end == z && start != a && strings.Count(s[start:a], "{") == 1 {
			start = a
		}
		x.expanded += len(b.value)
		if x.expanded > responseLimit {
			x.restoreErr = limitError
			return ""
		}
		out.WriteString(s[pos:start])
		if escaped {
			raw, _ := json.Marshal(b.value)
			out.Write(raw[1 : len(raw)-1])
		} else {
			out.WriteString(b.value)
		}
		pos = end
	}
	if pos == 0 {
		return s
	}
	out.WriteString(s[pos:])
	return out.String()
}
