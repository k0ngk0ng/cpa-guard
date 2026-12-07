package mask

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const bodyLimit = 8 << 20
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
				scheme, tok, ok := strings.Cut(s, " ")
				if !ok || !strings.EqualFold(scheme, "Bearer") {
					return nil
				}
				s = tok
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
	return g.clients[sha256.Sum256([]byte(keys[0]))]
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
	state    *pass
	protocol string
	ctx      context.Context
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
	x := v.begin(g.policy)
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
				g.audit.record(d, "blocked", "processing_limit", 413, nil)
			}
			problem(w, p, n, "request body unavailable or too large")
			return nil, nil, n
		}
		m, err := object(raw)
		if err != nil {
			problem(w, p, 400, err.Error())
			return nil, nil, 400
		}
		if g.policy.model != nil {
			ctx, cancel := context.WithTimeout(r.Context(), modelBudget)
			defer cancel()
			x.modelContext = ctx
			if _, err = g.policy.model.find(ctx, ""); err != nil {
				return nil, nil, g.reject(w, d, x, modelUnavailable)
			}
		}
		if err = x.transform(m, true, position{}); err != nil {
			return nil, nil, g.reject(w, d, x, err)
		}
		x.modelContext = nil
		if len(x.learned) > 0 {
			if err = x.transform(m, true, position{}); err != nil {
				return nil, nil, g.reject(w, d, x, err)
			}
		}
		b, err = json.Marshal(m)
		if err != nil || len(b) > responseLimit || int64(len(b)) > maxBodyBytes {
			g.audit.record(d, "blocked", "processing_limit", 413, x.counts)
			problem(w, p, 413, "masked request too large")
			return nil, nil, 413
		}
	}
	v.remember(x.learned)
	if len(x.counts) > 0 {
		g.audit.record(d, "masked", "matches", 0, x.counts)
	}
	return b, &Exchange{state: x, protocol: p, ctx: r.Context()}, 0
}

func (exchange *Exchange) Forward(w http.ResponseWriter, res *http.Response) (int, error) {
	p := exchange.protocol
	w.Header().Del("Content-Length")
	w.Header().Del("Content-Encoding")
	w.Header().Del("ETag")
	w.Header().Del("Content-MD5")
	w.Header().Del("Digest")
	w.Header().Set("Cache-Control", "no-store")
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if retry := res.Header.Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		n := res.StatusCode
		if n < 400 {
			n = 502
		}
		problem(w, p, n, "upstream request failed")
		return n, nil
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		problem(w, p, 502, "unsupported upstream encoding")
		return 502, nil
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(res.StatusCode)
		e := relayEvents(w, res.Body, exchange.state)
		if e != nil && exchange.ctx.Err() == nil {
			wire, _ := json.Marshal(errorBody(p, 502, "upstream stream interrupted"))
			io.WriteString(w, "event: error\ndata: "+string(wire)+"\n\n")
		}
		return res.StatusCode, e
	}
	raw, e := bounded(res.Body, responseLimit)
	if e != nil {
		problem(w, p, 502, "upstream response unavailable or too large")
		return 502, nil
	}
	out, e := decode(raw)
	if e != nil {
		problem(w, p, 502, "invalid upstream JSON")
		return 502, nil
	}
	if e = exchange.state.transform(out, false, position{}); e != nil {
		problem(w, p, 502, "invalid upstream response")
		return 502, nil
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	e = json.NewEncoder(w).Encode(out)
	return res.StatusCode, e
}
