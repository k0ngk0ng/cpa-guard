package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"sort"
	"strings"
)

type modelSet map[string]bool
type modelACL map[string]modelSet

func uniqueObject(reader io.Reader) (map[string]json.RawMessage, error) {
	d := json.NewDecoder(reader)
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return nil, fmt.Errorf("expected object")
	}
	result := make(map[string]json.RawMessage)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, fmt.Errorf("expected key")
		}
		if _, exists := result[key]; exists {
			return nil, fmt.Errorf("duplicate key")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	var extra json.RawMessage
	if err := d.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON")
	}
	return result, nil
}

func loadModelACL(path string) (modelACL, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("unable to open MODEL_ACL_FILE")
	}
	defer file.Close()
	entries, err := uniqueObject(file)
	if err != nil {
		return nil, fmt.Errorf("MODEL_ACL_FILE must be a JSON object with unique keys")
	}
	acl := make(modelACL, len(entries))
	for key, raw := range entries {
		if key == "" || strings.ContainsAny(key, " \t\r\n") {
			return nil, fmt.Errorf("MODEL_ACL_FILE contains an invalid API key")
		}
		var models []string
		if err := json.Unmarshal(raw, &models); err != nil || models == nil {
			return nil, fmt.Errorf("MODEL_ACL_FILE values must be arrays of model names")
		}
		allowed := make(modelSet, len(models))
		for _, model := range models {
			if model == "" || strings.TrimSpace(model) != model {
				return nil, fmt.Errorf("MODEL_ACL_FILE contains an invalid model name")
			}
			allowed[model] = true
		}
		acl[key] = allowed
	}
	return acl, nil
}

func invalidAPIKey(reason string) *httpError {
	return &httpError{Status: http.StatusUnauthorized, Message: "invalid API key", AdminReason: reason}
}

func aclForbidden(reason string) *httpError {
	return &httpError{Status: http.StatusForbidden, Message: "model or endpoint is not allowed for this API key", AdminReason: reason}
}

func (acl modelACL) authenticate(r *http.Request) (modelSet, *httpError) {
	if acl == nil {
		return nil, nil
	}
	key, err := requestAPIKey(r)
	if err != nil {
		return nil, err
	}
	allowed, exists := acl[key]
	if !exists {
		return nil, invalidAPIKey("该 API Key 未列入模型访问控制名单。")
	}
	return allowed, nil
}

func requestAPIKey(r *http.Request) (string, *httpError) {
	key := ""
	sources := 0
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		values := r.Header.Values(name)
		for _, value := range values {
			sources++
			if name == "Authorization" {
				fields := strings.Fields(value)
				if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
					return "", invalidAPIKey("Authorization 格式错误，请使用 Bearer 加 API Key。")
				}
				key = fields[1]
			} else {
				key = value
			}
		}
	}

	for name := range r.URL.Query() {
		if strings.EqualFold(name, "key") || strings.EqualFold(name, "api_key") || strings.EqualFold(name, "access_token") {
			return "", &httpError{Status: http.StatusUnauthorized, Message: "query API keys are not supported", AdminReason: "不允许在 URL 中传递 API Key，请改用请求头。"}
		}
	}
	if sources > 1 {
		return "", invalidAPIKey("请求包含多个 API Key 凭据，请只保留一个认证请求头。")
	}
	if sources == 0 || key == "" {
		return "", invalidAPIKey("未提供 API Key，请在请求头中提供凭据。")
	}
	return key, nil
}

func (policy *modelPolicy) authorize(r *http.Request, body *spooledBody) (string, *httpError) {
	if policy.unrestricted() {
		return "", nil
	}
	if err := checkModelEndpoint(r); err != nil {
		return inspectRequestModel(r, body), err
	}
	if r.Method == http.MethodGet {
		return "", nil
	}
	model, err := readRequestModel(body)
	if err != nil {
		return "", err
	}
	if !policy.permits(model) {
		return model, aclForbidden("此 Key 无权使用请求的模型。请通过 GET /v1/models 查看可用模型。")
	}
	return model, nil
}

func checkModelEndpoint(r *http.Request) *httpError {
	if r.URL.RawPath != "" {
		return aclForbidden("此 Key 受模型权限限制，不能使用编码路径。请直接使用接口原始路径。")
	}
	if r.Method == http.MethodGet && r.URL.Path == "/v1/models" {
		if !modelListQueryAllowed(r) {
			return aclForbidden("GET /v1/models 只允许一个可选的 client_version 参数，值须为不超过 128 字节的可打印 ASCII 字符。")
		}
		return nil
	}
	if r.URL.RawQuery != "" {
		return aclForbidden("此 Key 受模型权限限制，该接口不允许携带查询参数。")
	}
	switch r.URL.Path {
	case "/v1/models":
		return aclForbidden("此 Key 只能通过 GET /v1/models 查询可用模型。")
	case "/v1/chat/completions", "/v1/completions", "/v1/responses", "/v1/embeddings", "/v1/messages", "/v1/messages/count_tokens", "/v1/images/generations", "/v1/audio/speech", "/v1/moderations":
	default:
		return aclForbidden("此接口不在受模型权限限制的 Key 可访问的接口列表中。")
	}
	if upgrade := r.Header.Get("Upgrade"); upgrade != "" {
		if strings.EqualFold(upgrade, "websocket") {
			return aclForbidden("此 Key 受模型权限限制，不能使用 WebSocket。请使用 POST 请求并在 JSON 中指定 model。")
		}
		return aclForbidden("此 Key 受模型权限限制，不允许通过 Upgrade 切换协议。")
	}
	if r.Method != http.MethodPost {
		return aclForbidden("此 Key 受模型权限限制。请使用 POST " + r.URL.Path + "，并在 JSON 请求体中指定 model。")
	}
	if r.Header.Get("Content-Encoding") != "" {
		return aclForbidden("Guard 无法校验带有 Content-Encoding 的请求体。请发送未编码的 JSON，并移除此请求头。")
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		return &httpError{Status: 415, Message: "ACL requires application/json", AdminReason: "模型权限检查要求 Content-Type 为 application/json。"}
	}
	return nil
}

func inspectRequestModel(r *http.Request, body *spooledBody) string {
	if body == nil || body.size > defaultMemoryBodyBytes || r.Header.Get("Content-Encoding") != "" {
		return ""
	}
	contentType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || contentType != "application/json" {
		return ""
	}
	model, _ := readRequestModel(body)
	return model
}

func readRequestModel(body *spooledBody) (string, *httpError) {
	if body == nil {
		return "", &httpError{Status: 400, Message: "a JSON body with an explicit model is required", AdminReason: "缺少请求体，请发送包含 model 字段的 JSON 对象。"}
	}
	var reader io.Reader = bytes.NewReader(body.data)
	if body.path != "" {
		file, err := os.Open(body.path)
		if err != nil {
			return "", &httpError{Status: 500, Message: "unable to inspect request body", AdminReason: "Guard 无法读取暂存的请求体，未能校验模型权限。"}
		}
		defer file.Close()
		reader = file
	}
	fields, err := uniqueObject(reader)
	if err != nil {
		return "", &httpError{Status: 400, Message: "invalid or ambiguous JSON request", AdminReason: "请求体必须是单个有效的 JSON 对象，且顶层不能有重复字段。"}
	}
	for name := range fields {
		if name != "model" && strings.EqualFold(name, "model") {
			return "", &httpError{Status: 400, Message: "model field must use exact lowercase spelling", AdminReason: "模型字段名必须使用全小写的 model。"}
		}
	}
	var model string
	if err := json.Unmarshal(fields["model"], &model); err != nil || model == "" {
		return "", &httpError{Status: 400, Message: "an explicit model string is required", AdminReason: "请在 JSON 顶层提供 model 字段，值必须是非空字符串。"}
	}
	return model, nil
}

func (allowed modelSet) writeModels(w http.ResponseWriter) {
	names := make([]string, 0, len(allowed))
	for name := range allowed {
		names = append(names, name)
	}
	sort.Strings(names)
	data := make([]map[string]string, 0, len(names))
	for _, name := range names {
		data = append(data, map[string]string{"id": name, "object": "model", "owned_by": "cpa-guard"})
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Cpa-Guard-Attempts", "0")
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}
