package mask

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

const MaxBodyBytes = 8 << 20
const bodyLimit = MaxBodyBytes
const responseLimit = 16 << 20

var geminiPath = regexp.MustCompile(`^/(v1beta|v1)/models/([a-zA-Z0-9][a-zA-Z0-9._-]{0,191}):(generateContent|streamGenerateContent|countTokens)$`)

type route struct{ proto, path, model string }

func routeFor(r *http.Request) route {
	p := r.URL.Path
	if r.URL.RawPath != "" || strings.Contains(p, "//") {
		return route{}
	}
	if r.Method == "GET" {
		switch p {
		case "/v1/models":
			if r.Header.Get("Anthropic-Version") != "" || r.Header.Get("X-Api-Key") != "" {
				return route{"anthropic", p, ""}
			}
			return route{"openai", p, ""}
		case "/v1beta/models":
			return route{"gemini", p, ""}
		}
		return route{}
	}
	if r.Method != "POST" {
		return route{}
	}
	switch p {
	case "/v1/chat/completions", "/v1/responses":
		return route{"openai", p, ""}
	case "/v1/messages", "/v1/messages/count_tokens":
		return route{"anthropic", p, ""}
	}
	if m := geminiPath.FindStringSubmatch(p); m != nil {
		return route{"gemini", p, m[2]}
	}
	return route{}
}

func (g *processor) client(r *http.Request, q url.Values) *vault {
	var keys []string
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		for _, s := range r.Header.Values(name) {
			if name == "Authorization" {
				fields := strings.Fields(s)
				if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
					return nil
				}
				s = fields[1]
			}
			keys = append(keys, s)
		}
	}
	for name := range q {
		if strings.EqualFold(name, "key") || strings.EqualFold(name, "api_key") || strings.EqualFold(name, "access_token") {
			return nil
		}
	}
	if len(keys) != 1 || keys[0] == "" {
		return nil
	}
	return g.clients.get(keys[0])
}

func problem(w http.ResponseWriter, p string, n int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(n)
	json.NewEncoder(w).Encode(errorBody(p, n, msg))
}

func errorBody(p string, n int, msg string) any {
	switch p {
	case "anthropic":
		typ := "invalid_request_error"
		if n == 401 {
			typ = "authentication_error"
		} else if n >= 500 {
			typ = "api_error"
		}
		return map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}}
	case "gemini":
		return map[string]any{"error": map[string]any{"code": n, "message": msg}}
	}
	return map[string]any{"error": map[string]string{"type": "gateway_error", "message": msg}}
}

func bounded(r io.Reader, n int64) ([]byte, error) {
	b, e := io.ReadAll(io.LimitReader(r, n+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > n {
		return nil, limitError
	}
	return b, nil
}

type Exchange struct {
	record   *RequestRecord
	engine   *redact.Engine
	protocol string
	trace    *requestTrace
}

func (s *Service) Prepare(w http.ResponseWriter, r *http.Request, maxBodyBytes int64) ([]byte, *Exchange, int) {
	return s.current().prepare(w, r, maxBodyBytes)
}

func (g *processor) prepare(w http.ResponseWriter, r *http.Request, maxBodyBytes int64) ([]byte, *Exchange, int) {
	w.Header().Set("Cache-Control", "no-store")
	rt := routeFor(r)
	p := rt.proto
	if p == "" {
		problem(w, p, 404, "unsupported endpoint")
		return nil, nil, 404
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		problem(w, p, 400, "invalid query")
		return nil, nil, 400
	}
	v := g.client(r, q)
	if v == nil {
		problem(w, p, 401, "invalid client credential")
		return nil, nil, 401
	}
	for k, vs := range q {
		if len(vs) != 1 || !(p == "gemini" && k == "alt" && vs[0] == "sse" || p == "anthropic" && k == "beta" && vs[0] == "true") {
			problem(w, p, 400, "unsupported query parameter")
			return nil, nil, 400
		}
	}
	if r.Method == http.MethodGet {
		if _, err := bounded(r.Body, 0); err != nil {
			problem(w, p, 400, "model listing does not accept a request body")
			return nil, nil, 400
		}
	}
	d := newDecision(w, v, rt)
	x := &pass{counts: map[string]int{}, warnings: map[string]int{}}
	var b []byte
	if r.Method == "POST" {
		ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || ct != "application/json" || r.Header.Get("Content-Encoding") != "" && r.Header.Get("Content-Encoding") != "identity" {
			problem(w, p, 415, "expected uncompressed application/json")
			return nil, nil, 415
		}
		raw, err := bounded(r.Body, bodyLimit)
		if err != nil {
			n := 400
			if errors.Is(err, limitError) {
				n = 413
			}
			problem(w, p, n, "request body unavailable or too large")
			return nil, nil, n
		}
		if _, err := object(raw); err != nil {
			problem(w, p, 400, err.Error())
			return nil, nil, 400
		}
		options := g.policy.options
		options.Route = "upstream"
		options.MinScore = g.policy.threshold
		options.Seen = x.observe
		w.Header().Set("X-Cpa-Guard-Mask-Model", "off")
		if g.policy.model != nil && (options.Secrets || options.Personal) {
			if texts := redact.ModelTextsJSON(raw); len(texts) > 0 {
				results, state, e := g.policy.model.read(r.Context(), texts, g.policy.mode, g.policy.wait, g.policy.threshold)
				w.Header().Set("X-Cpa-Guard-Mask-Model", state)
				if e != nil || state == "unavailable" {
					g.audit.record(d, "passthrough", "model_unavailable", 0, nil)
				}
				if results != nil {
					options.NamesByModel = true
					options.Model = func(asked []string) [][]redact.Found {
						out := make([][]redact.Found, len(asked))
						for i, text := range asked {
							out[i] = results[text]
						}
						return out
					}
				}
			}
		}
		b, _ = v.engine.MaskJSON(raw, options)
		d.Matches, d.omittedMask, d.omittedWarn = x.matches, x.omittedMask, x.omittedWarn
		if len(b) > responseLimit || int64(len(b)) > maxBodyBytes || !json.Valid(b) {
			problem(w, p, 400, "mask processing unavailable")
			return nil, nil, 400
		}
	}
	var trace *requestTrace
	if len(x.warnings) > 0 || len(x.counts) > 0 {
		trace = &requestTrace{requestID: d.RequestID, logger: g.audit.logger}
		d.trace = trace
	}
	if len(x.warnings) > 0 {
		d.Masked = len(x.counts) > 0
		g.audit.record(d, "warned", "warning", 0, x.warnings)
	}
	if len(x.counts) > 0 {
		g.audit.record(d, "masked", "matches", 0, x.counts)
	}
	return b, &Exchange{record: RequestRecordFrom(r.Context()), engine: v.engine, protocol: p, trace: trace}, 0
}

func (exchange *Exchange) Forward(w http.ResponseWriter, res *http.Response) (int, error) {
	status := res.StatusCode
	copyOriginal := func() (int, error) {
		w.WriteHeader(status)
		_, err := io.Copy(responseFlusher{w}, res.Body)
		return status, err
	}
	if status < 200 || status >= 300 {
		return copyOriginal()
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		return copyOriginal()
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		clearTransformedHeaders(w.Header())
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(status)
		return status, relayEvents(w, res.Body, exchange.engine, exchange.record)
	}
	if strings.HasPrefix(ct, "image/") || strings.HasPrefix(ct, "audio/") || strings.HasPrefix(ct, "video/") || ct == "application/octet-stream" || ct == "application/pdf" {
		return copyOriginal()
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, responseLimit+1))
	if len(raw) > responseLimit || err != nil {
		w.WriteHeader(status)
		if _, writeErr := w.Write(raw); writeErr != nil {
			return status, writeErr
		}
		if err != nil {
			return status, err
		}
		_, err = io.Copy(responseFlusher{w}, res.Body)
		return status, err
	}
	out := raw
	if json.Valid(raw) {
		out = exchange.restore(raw)
	}
	if !bytes.Equal(raw, out) {
		exchange.record.restored()
		clearTransformedHeaders(w.Header())
	}
	w.WriteHeader(status)
	_, err = w.Write(out)
	return status, err
}

func (exchange *Exchange) restore(raw []byte) (out []byte) {
	out = raw
	defer func() {
		if recover() != nil {
			out = raw
		}
	}()
	out = exchange.engine.RestoreJSON(raw)
	if !json.Valid(out) {
		out = raw
	}
	return
}

func clearTransformedHeaders(header http.Header) {
	for _, name := range []string{"Content-Length", "ETag", "Content-MD5", "Digest"} {
		header.Del(name)
	}
}

type responseFlusher struct{ http.ResponseWriter }

func (w responseFlusher) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}
