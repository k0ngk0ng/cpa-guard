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
const originalHistoryBytes = 32 << 20

type auditEntry struct {
	KeyID                                             string
	Time                                              time.Time
	RequestID, Client, Protocol, Path, Action, Reason string
	Status                                            int
	Kinds                                             map[string]int
	Matches                                           []auditMatch
	MatchCount, Omitted                               int
	omittedMask, omittedWarn                          int
	originalBytes                                     int
	trace                                             *requestTrace
	Attempts                                          []cpaAttempt
	Completed                                         bool
	SubmittedAt, UpstreamResponseAt                   time.Time
	PrimaryRequestID                                  string
	Method, APIKey, RemoteIP, Outcome                 string
	Masked, Warned                                    bool
	AttemptCount                                      int
	ReturnedAt, CompletedAt                           time.Time
	DurationMS, MaskDurationMS                        float64
}

type auditTrail struct {
	controls       *KeyControls
	mu             sync.Mutex
	recent         [historySize]auditEntry
	next, size     int
	masked, warned uint64
	logger         *slog.Logger
	originalBytes  int
	journal        *Journal
}

func newAuditTrail() *auditTrail {
	return &auditTrail{logger: slog.New(slog.NewJSONHandler(os.Stderr, nil))}
}

func newDecision(w http.ResponseWriter, v *vault, r route) auditEntry {
	path := r.path
	if r.model != "" {
		path = strings.Replace(path, "/"+r.model+":", "/{model}:", 1)
	}
	requestID := w.Header().Get("X-Cpa-Guard-Request-ID")
	if requestID == "" {
		requestID = rand.Text()
	}
	e := auditEntry{RequestID: requestID, Client: v.id, Protocol: r.proto, Path: path}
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
	if e.MatchCount > 0 {
		for _, match := range e.Matches {
			e.originalBytes += len(match.original)
		}
		a.mu.Lock()
		for a.size > 0 && (a.size == historySize || a.originalBytes+e.originalBytes > originalHistoryBytes) {
			oldest := (a.next - a.size + historySize) % historySize
			a.originalBytes -= a.recent[oldest].originalBytes
			a.recent[oldest] = auditEntry{}
			a.size--
		}
		a.recent[a.next] = e
		a.next = (a.next + 1) % historySize
		a.size++
		a.originalBytes += e.originalBytes
		if action == "masked" {
			a.masked++
		} else if action == "warned" {
			a.warned++
		}
		if a.journal != nil {
			a.journal.matched(e)
		}
		a.mu.Unlock()
	}
	attrs := []any{"event", "masking", "action", action, "reason", reason, "request_id", e.RequestID, "client", e.Client, "protocol", e.Protocol, "path", e.Path, "kinds", e.Kinds, "upstream_attempted", true}
	if status != 0 {
		attrs = append(attrs, "status", status)
	}
	a.logger.Info("privacy decision", attrs...)
}

type auditView struct {
	Enabled            bool
	Scope              string
	Masked, Warned     uint64
	Rows               []auditEntry
	Revealed           bool
	OpenRequest        string
	Page, PageSize     int
	Total, Pages       int
	Refresh            int
	Previous, Next     string
	Filter             string
	Recorded           uint64
	NewestID, OldestID string
	HasMore            bool
}

func (a *auditTrail) view(reveal string, page, pageSize int, filter string) auditView {
	a.mu.Lock()
	defer a.mu.Unlock()
	originals := make(map[string][]auditMatch)
	omitted := make(map[string]int)
	openRequest := ""
	for i := 0; i < a.size; i++ {
		entry := a.recent[(a.next-1-i+historySize)%historySize]
		originals[entry.RequestID] = append(originals[entry.RequestID], entry.Matches...)
		omitted[entry.RequestID] += entry.Omitted
		for _, match := range entry.Matches {
			if reveal != "" && match.RevealID == reveal {
				openRequest = entry.RequestID
			}
		}
	}
	var entries []auditEntry
	var recorded uint64
	if a.journal != nil {
		entries, recorded = a.journal.snapshot()
	}
	filtered := make([]auditEntry, 0, len(entries))
	for _, entry := range entries {
		if filter == "masked" && !entry.Masked || filter == "plain" && entry.Masked {
			continue
		}
		if entry.RequestID == openRequest {
			page = len(filtered)/pageSize + 1
		}
		filtered = append(filtered, entry)
	}
	pages := max(1, (len(filtered)+pageSize-1)/pageSize)
	page = min(max(1, page), pages)
	out := auditView{Masked: a.masked, Warned: a.warned, Recorded: recorded, Rows: make([]auditEntry, 0, pageSize), Page: page, PageSize: pageSize, Total: len(filtered), Pages: pages, Filter: filter}
	for i := (page - 1) * pageSize; i < min(page*pageSize, len(filtered)); i++ {
		entry := filtered[i]
		entry.Matches = append([]auditMatch(nil), originals[entry.RequestID]...)
		entry.Omitted = omitted[entry.RequestID]
		for j := range entry.Matches {
			match := &entry.Matches[j]
			if reveal != "" && match.RevealID == reveal {
				match.Full, match.Revealed = match.original, true
				out.Revealed, out.OpenRequest = true, entry.RequestID
			}
			match.original = ""
		}
		for j := len(entry.Attempts) - 1; j >= 0; j-- {
			if entry.Attempts[j].RequestID != "" {
				entry.PrimaryRequestID = entry.Attempts[j].RequestID
				break
			}
		}
		out.Rows = append(out.Rows, entry)
	}
	if len(out.Rows) > 0 {
		out.NewestID = out.Rows[0].RequestID
		out.OldestID = out.Rows[len(out.Rows)-1].RequestID
	}
	out.HasMore = page*pageSize < len(filtered)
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
	if r.URL.Path == "/guard/app.js" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Write(dashboardScript)
		return
	}
	if r.URL.Path == "/guard/keys" {
		g.dashboardKeys(w, r)
		return
	}
	if r.URL.Path == "/guard/data" {
		g.dashboardData(w, r)
		return
	}
	if r.URL.Path != "/guard/" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; connect-src 'self'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
	reveal := ""
	parameters := r.URL.Query()
	if r.Method == http.MethodPost {
		r.Body = http.MaxBytesReader(w, r.Body, 2048)
		if r.ParseForm() != nil || len(r.PostForm["reveal"]) != 1 || len(r.PostForm["reveal"][0]) != 26 {
			http.Error(w, "invalid reveal request", http.StatusBadRequest)
			return
		}
		reveal = r.PostForm["reveal"][0]
		parameters = r.Form
	}
	settings := dashboardOptions(parameters)
	view := g.audit.view(reveal, settings.page, settings.pageSize, settings.filter)
	view.Refresh = settings.refresh
	if view.Page > 1 {
		view.Previous = settings.url(view.Page - 1)
	}
	if view.Page < view.Pages {
		view.Next = settings.url(view.Page + 1)
	}
	if reveal != "" && !view.Revealed {
		http.Error(w, "原值已过期，请刷新脱敏记录", http.StatusGone)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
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
	if e.Masked {
		return "已脱敏"
	}
	if e.Warned {
		return "仅提醒"
	}
	if !e.Completed {
		return "处理中"
	}
	switch e.Outcome {
	case "key_disabled":
		return "Key 禁用"
	case "key_rate_limited":
		return "RPM 限速"
	case "key_concurrency_limited":
		return "并发限速"
	}
	if e.Outcome == "acl_rejected" {
		return "ACL 拒绝"
	}
	if e.Status >= 400 || e.Status == 0 {
		return "请求失败"
	}
	return "普通转发"
}
