package mask

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"fmt"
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
	Matches                                           []auditMatch
	MatchCount, Omitted                               int
	omittedMask, omittedWarn                          int
}

type auditTrail struct {
	mu                  sync.Mutex
	recent              [historySize]auditEntry
	next, size          int
	masked, passthrough uint64
	logger              *slog.Logger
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
	e = e.withMatches(action)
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
	} else if action == "passthrough" {
		a.passthrough++
	}
	a.mu.Unlock()
	attrs := []any{"event", "masking", "action", action, "reason", reason, "request_id", e.RequestID, "client", e.Client, "protocol", e.Protocol, "path", e.Path, "kinds", e.Kinds, "upstream_attempted", true}
	if status != 0 {
		attrs = append(attrs, "status", status)
	}
	a.logger.Info("privacy decision", attrs...)
}

type auditView struct {
	Enabled             bool
	Scope               string
	Masked, Passthrough uint64
	Rows                []auditEntry
}

func (a *auditTrail) view() auditView {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := auditView{Masked: a.masked, Passthrough: a.passthrough, Rows: make([]auditEntry, 0, a.size)}
	for i := 0; i < a.size; i++ {
		out.Rows = append(out.Rows, a.recent[(a.next-1-i+historySize)%historySize])
	}
	return out
}

func (g *processor) dashboard(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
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
	view := g.audit.view()
	view.Enabled = g.maskingEnabled
	switch {
	case g.allowKeys == nil || g.allowKeys["*"]:
		view.Scope = "全部 Key"
	case len(g.allowKeys) == 0:
		view.Scope = "未选择 Key"
	default:
		view.Scope = fmt.Sprintf("%d 个 Key", len(g.allowKeys))
	}
	dashboardPage.Execute(w, view)
}

func (e auditEntry) description() string {
	return map[string]string{"matches": "已脱敏", "warning": "仅提醒", "model_unavailable": "模型不可用，使用规则", "policy": "策略回退", "attachment": "附件透传", "signed_content": "签名内容", "processing_limit": "处理上限", "structured_value": "结构化敏感值", "invalid_payload": "无效请求", "processing_failure": "处理失败，已透传", "unsupported_payload": "未处理，已透传"}[e.Reason]
}
