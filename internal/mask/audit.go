package mask

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const historySize = 200

type auditEntry struct {
	Time                                              time.Time
	RequestID, Client, Protocol, Path, Action, Reason string
	Status                                            int
	Kinds                                             map[string]int
}

type auditTrail struct {
	mu              sync.Mutex
	recent          [historySize]auditEntry
	next, size      int
	masked, blocked uint64
	logger          *slog.Logger
}

func newAuditTrail() *auditTrail {
	return &auditTrail{logger: slog.New(slog.NewJSONHandler(os.Stderr, nil))}
}

func newDecision(w http.ResponseWriter, v *vault, r route) auditEntry {
	path := r.path
	if r.model != "" {
		path = strings.Replace(path, "/"+r.model+":", "/{model}:", 1)
	}
	e := auditEntry{RequestID: rand.Text(), Client: v.id, Protocol: r.proto, Path: path}
	w.Header().Set("X-Pagor-Request-Id", e.RequestID)
	return e
}

func (a *auditTrail) record(e auditEntry, action, reason string, status int, kinds map[string]int) {
	e.Time = time.Now().UTC()
	e.Action = action
	e.Reason = reason
	e.Status = status
	e.Kinds = kinds
	a.mu.Lock()
	a.recent[a.next] = e
	a.next = (a.next + 1) % historySize
	a.size = min(a.size+1, historySize)
	if action == "masked" {
		a.masked++
	} else if action == "blocked" {
		a.blocked++
	}
	a.mu.Unlock()
	attrs := []any{"event", "masking", "action", action, "reason", reason, "request_id", e.RequestID, "client", e.Client, "protocol", e.Protocol, "path", e.Path, "kinds", e.Kinds, "upstream_attempted", action == "masked" || action == "warned"}
	if status != 0 {
		attrs = append(attrs, "status", status)
	}
	a.logger.Info("privacy decision", attrs...)
}

type auditView struct {
	Masked, Blocked uint64
	Rows            []auditEntry
}

func (a *auditTrail) view() auditView {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := auditView{Masked: a.masked, Blocked: a.blocked, Rows: make([]auditEntry, 0, a.size)}
	for i := 0; i < a.size; i++ {
		out.Rows = append(out.Rows, a.recent[(a.next-1-i+historySize)%historySize])
	}
	return out
}

func (g *processor) reject(w http.ResponseWriter, d auditEntry, x *pass, err error) int {
	reason, status := "invalid_payload", 400
	switch {
	case errors.Is(err, modelUnavailable):
		reason, status = "model_unavailable", 503
	case errors.Is(err, blocked):
		reason = "policy"
	case errors.Is(err, opaqueBody):
		reason = "attachment"
	case errors.Is(err, signedBody):
		reason = "signed_content"
	case errors.Is(err, limitError):
		reason = "processing_limit"
	case errors.Is(err, sensitiveFieldName), errors.Is(err, sensitiveNumber):
		reason = "structured_value"
	}
	kinds := x.counts
	if x.blockKind != "" {
		kinds = map[string]int{x.blockKind: 1}
	}
	g.audit.record(d, "blocked", reason, status, kinds)
	problem(w, d.Protocol, status, err.Error())
	return status
}

func (g *processor) dashboard(w http.ResponseWriter, r *http.Request) {
	if !g.adminEnabled {
		http.NotFound(w, r)
		return
	}
	user, password, ok := r.BasicAuth()
	sum := sha256.Sum256([]byte(password))
	if !ok || user != "admin" || subtle.ConstantTimeCompare(sum[:], g.adminHash[:]) != 1 {
		w.Header().Set("WWW-Authenticate", `Basic realm="Pagor Mask", charset="UTF-8"`)
		http.Error(w, "authentication required", 401)
		return
	}
	if r.Method != "GET" {
		w.Header().Set("Allow", "GET")
		http.Error(w, "method not allowed", 405)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
	dashboardPage.Execute(w, g.audit.view())
}

func (e auditEntry) description() string {
	return map[string]string{"matches": "已脱敏", "warning": "仅提醒", "model_unavailable": "模型不可用", "policy": "策略拦截", "attachment": "附件拦截", "signed_content": "签名内容", "processing_limit": "处理上限", "structured_value": "结构化敏感值", "invalid_payload": "无效请求"}[e.Reason]
}
