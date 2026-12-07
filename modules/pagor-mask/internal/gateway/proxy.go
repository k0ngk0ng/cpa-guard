package gateway

import (
	"bytes"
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

func (g *Gateway) client(r *http.Request, q url.Values, proto string) *vault {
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
	if proto == "gemini" {
		keys = append(keys, q["key"]...)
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

func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/admin/masking" {
		g.dashboard(w, r)
		return
	}
	if r.URL.Path == "/healthz" && r.Method == "GET" {
		w.WriteHeader(200)
		io.WriteString(w, "ok\n")
		return
	}
	rt := routeFor(r)
	p := rt.proto
	t, ok := g.upstreams[p]
	if !ok {
		problem(w, p, 404, "unsupported endpoint")
		return
	}
	q, e := url.ParseQuery(r.URL.RawQuery)
	if e != nil {
		problem(w, p, 400, "invalid query")
		return
	}
	v := g.client(r, q, p)
	if v == nil {
		problem(w, p, 401, "invalid client credential")
		return
	}
	q.Del("key")
	for k, vs := range q {
		if len(vs) != 1 || !(p == "gemini" && k == "alt" && vs[0] == "sse" || p == "anthropic" && k == "beta" && vs[0] == "true") {
			problem(w, p, 400, "unsupported query parameter")
			return
		}
	}
	d := newDecision(w, v, rt)
	x := v.begin(g.policy)
	var b []byte
	if r.Method == "POST" {
		ct, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || ct != "application/json" || r.Header.Get("Content-Encoding") != "" && r.Header.Get("Content-Encoding") != "identity" {
			problem(w, p, 415, "expected uncompressed application/json")
			return
		}
		raw, err := bounded(r.Body, bodyLimit)
		if err != nil {
			n := 400
			if errors.Is(err, limitError) {
				n = 413
				g.audit.record(d, "blocked", "processing_limit", 413, nil)
			}
			problem(w, p, n, "request body unavailable or too large")
			return
		}
		m, err := object(raw)
		if err != nil {
			problem(w, p, 400, err.Error())
			return
		}
		if p == "gemini" {
			if alias := t.models[rt.model]; alias != "" {
				rt.path = strings.Replace(rt.path, "/"+rt.model+":", "/"+alias+":", 1)
			}
		} else if alias := t.models[textOf(m, "model")]; alias != "" {
			m["model"] = alias
		}
		if g.policy.model != nil {
			ctx, cancel := context.WithTimeout(r.Context(), modelBudget)
			defer cancel()
			x.modelContext = ctx
			if _, err = g.policy.model.find(ctx, ""); err != nil {
				g.reject(w, d, x, modelUnavailable)
				return
			}
		}
		if err = x.transform(m, true, position{}); err != nil {
			g.reject(w, d, x, err)
			return
		}
		x.modelContext = nil
		if len(x.learned) > 0 {
			if err = x.transform(m, true, position{}); err != nil {
				g.reject(w, d, x, err)
				return
			}
		}
		b, err = json.Marshal(m)
		if err != nil || len(b) > responseLimit {
			g.audit.record(d, "blocked", "processing_limit", 413, x.counts)
			problem(w, p, 413, "masked request too large")
			return
		}
	}
	u := t.base
	u.Path = strings.TrimRight(u.Path, "/") + rt.path
	u.RawPath = ""
	u.RawQuery = q.Encode()
	req, e := http.NewRequestWithContext(r.Context(), r.Method, u.String(), bytes.NewReader(b))
	if e != nil {
		problem(w, p, 502, "invalid upstream request")
		return
	}
	if r.Method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	if p == "anthropic" {
		version := r.Header.Get("Anthropic-Version")
		if version == "" {
			version = "2023-06-01"
		}
		req.Header.Set("Anthropic-Version", version)
		if beta := r.Header.Get("Anthropic-Beta"); beta != "" {
			req.Header.Set("Anthropic-Beta", beta)
		}
	}
	key := t.secret
	if t.header == "Authorization" {
		key = "Bearer " + key
	}
	req.Header.Set(t.header, key)
	v.remember(x.learned)
	if len(x.counts) > 0 {
		g.audit.record(d, "masked", "matches", 0, x.counts)
	}
	res, e := g.http.Do(req)
	if e != nil {
		problem(w, p, 502, "upstream unavailable")
		return
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		if retry := res.Header.Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		n := res.StatusCode
		if n < 400 {
			n = 502
		}
		problem(w, p, n, "upstream request failed")
		return
	}
	if enc := res.Header.Get("Content-Encoding"); enc != "" && !strings.EqualFold(enc, "identity") {
		problem(w, p, 502, "unsupported upstream encoding")
		return
	}
	ct, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if ct == "text/event-stream" {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(res.StatusCode)
		if e = relayEvents(w, res.Body, x); e != nil && r.Context().Err() == nil {
			wire, _ := json.Marshal(errorBody(p, 502, "upstream stream interrupted"))
			io.WriteString(w, "event: error\ndata: "+string(wire)+"\n\n")
		}
		return
	}
	raw, e := bounded(res.Body, responseLimit)
	if e != nil {
		problem(w, p, 502, "upstream response unavailable or too large")
		return
	}
	out, e := decode(raw)
	if e != nil {
		problem(w, p, 502, "invalid upstream JSON")
		return
	}
	if r.Method == "POST" {
		if e = x.transform(out, false, position{}); e != nil {
			problem(w, p, 502, "invalid upstream response")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(res.StatusCode)
	json.NewEncoder(w).Encode(out)
}
