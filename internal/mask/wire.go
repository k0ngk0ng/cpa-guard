package mask

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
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
	if d.Decode(&v) != nil || d.Decode(new(any)) != io.EOF {
		return nil, invalidBody
	}
	return v, nil
}
func object(b []byte) (map[string]any, error) {
	v, err := decode(b)
	m, ok := v.(map[string]any)
	if err != nil || !ok || m == nil {
		return nil, invalidBody
	}
	return m, nil
}
func textOf(m map[string]any, k string) string { s, _ := m[k].(string); return s }
func in(s string, values ...string) bool {
	for _, v := range values {
		if s == v {
			return true
		}
	}
	return false
}
func isAttachment(t string) bool {
	return in(t, "image", "document", "input_image", "image_url", "input_file", "file", "input_audio", "audio", "video", "video_url")
}

func hasAttachments(v any, business, schema bool) bool {
	switch a := v.(type) {
	case []any:
		for _, c := range a {
			if hasAttachments(c, business, schema) {
				return true
			}
		}
	case map[string]any:
		typ := textOf(a, "type")
		if !business && !schema && isAttachment(typ) {
			return true
		}
		for k, c := range a {
			b, s := business, schema
			if k == "metadata" || in(k, "arguments", "args", "functionResponse", "function_response") || (strings.HasSuffix(typ, "tool_use") && k == "input") {
				b = true
			}
			if in(k, "tools", "tool_choice", "functions", "response_format", "input_schema", "parameters", "json_schema", "generationConfig", "generation_config") {
				s = true
			}
			if !b && !s && in(k, "inlineData", "inline_data", "fileData", "file_data", "file_id", "image_url", "input_audio", "attachments") && c != nil {
				return true
			}
			if hasAttachments(c, b, s) {
				return true
			}
		}
	}
	return false
}
