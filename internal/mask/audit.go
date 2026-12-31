package mask

import (
	"crypto/rand"
	"fmt"
	"html/template"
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
	SessionID, SessionNote, Bypass                               string
	MaskStartedAt, MaskFinishedAt, RestoreFirstAt, RestoreLastAt time.Time
	MaskedKinds, WarningKinds                                    map[string]int
	KeyID                                                        string
	Time                                                         time.Time
	RequestID, Client, Protocol, Path, Action, Reason            string
	Status                                                       int
	Kinds                                                        map[string]int
	Matches                                                      []auditMatch
	MatchCount, Omitted                                          int
	omittedMask, omittedWarn                                     int
	originalBytes                                                int
	trace                                                        *requestTrace
	Attempts                                                     []cpaAttempt
	Completed                                                    bool
	WebSocket                                                    bool
	LastWebSocketEvent                                           string
	LastWebSocketEventAt                                         time.Time
	SubmittedAt, UpstreamResponseAt                              time.Time
	PrimaryRequestID                                             string
	Method, APIKey, RemoteIP, Outcome                            string
	RejectionReason, RequestedModel                              string
	TokensCharged                                                int64
	CreditsCharged                                               creditAmount
	UsageMissing                                                 bool
	Masked, Warned                                               bool
	AttemptCount                                                 int
	ReturnedAt, CompletedAt                                      time.Time
	MaskProcessed                                                bool
	Duration, MaskDuration, ReturnDuration                       time.Duration
	UpstreamDuration, HeaderWait, RetryGap                       time.Duration
}

type auditTrail struct {
	page           *template.Template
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
	return &auditTrail{page: defaultDashboard, logger: slog.New(slog.NewJSONHandler(os.Stderr, nil))}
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
		} else if action == "warned" && !e.Masked {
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
	Version            string
	Recording          bool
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

func (a *auditTrail) writeStats(header http.Header) {
	a.mu.Lock()
	masked, warned := a.masked, a.warned
	a.mu.Unlock()
	a.journal.mu.Lock()
	recorded := a.journal.total
	a.journal.mu.Unlock()
	header.Set("X-Guard-Recorded", groupedCount(recorded))
	header.Set("X-Guard-Masked", groupedCount(masked))
	header.Set("X-Guard-Warned", groupedCount(warned))
}

func (g *processor) dashboard(w http.ResponseWriter, r *http.Request, version string) {
	if !g.authenticateDashboard(w, r) {
		return
	}
	if r.URL.Path == "/guard/app.js" && r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		w.Write(dashboardScript)
		return
	}
	if r.URL.Path == "/guard/sessions" && g.audit.journal != nil && g.audit.journal.Archive != nil {
		g.audit.writeStats(w.Header())
		g.audit.journal.Archive.Dashboard(w, r)
		return
	}
	if r.URL.Path == "/guard/keys" {
		if r.Method == http.MethodGet && g.audit.journal != nil {
			g.audit.writeStats(w.Header())
		}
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
	reveal := ""
	parameters := r.URL.Query()
	if r.Method == http.MethodPost {
		w.Header().Set("Referrer-Policy", "no-referrer")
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
	view.Version = version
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
	view.Recording = g.audit.journal != nil && g.audit.journal.Archive != nil
	view.Enabled = g.maskingEnabled
	switch {
	case g.allowKeys == nil || g.allowKeys["*"]:
		view.Scope = "全部 Key"
	case len(g.allowKeys) == 0:
		view.Scope = "未选择 Key"
	default:
		view.Scope = fmt.Sprintf("%d 个 Key", len(g.allowKeys))
	}
	g.audit.page.Execute(w, view)
}

func (e auditEntry) Interrupted() bool {
	return e.Outcome == "client_cancelled" || e.Outcome == "response_stream_error"
}

func (e auditEntry) description() string {
	if e.WebSocket {
		switch {
		case !e.Completed:
			return "WS 已连接"
		case e.Interrupted():
			return "WS 中断"
		default:
			return "WS 已关闭"
		}
	}
	if !e.Completed {
		if !e.ReturnedAt.IsZero() {
			return "回传中"
		}
		if len(e.Attempts) > 0 {
			last := e.Attempts[len(e.Attempts)-1]
			if last.FinishedAt.IsZero() {
				if last.ResponseAt.IsZero() {
					return "等待响应头"
				}
				return "读取响应"
			}
		}
		return "处理中"
	}
	switch e.Outcome {
	case "client_cancelled":
		return "客户端取消"
	case "response_stream_error":
		return "响应中断"
	case "key_credential_rejected":
		return "凭据冲突"
	case "key_disabled":
		return "Key 禁用"
	case "key_locked":
		return "Key 锁定"
	case "key_quota_exhausted":
		return "Credit 额度耗尽"
	case "key_usage_error":
		return "用量保存失败"
	case "upstream_rate_limited":
		return "上游限速"
	case "key_rate_limited":
		return "RPM 限速"
	case "key_concurrency_limited":
		return "并发限速"
	case "acl_rejected":
		return "ACL 拒绝"
	case "acl_models":
		return "本地返回"
	case "retry_budget_exhausted":
		return "重试耗尽"
	case "capacity_full":
		return "容量已满"
	case "model_list_error":
		return "模型列表错误"
	}
	if e.Status >= 400 || e.Status == 0 {
		return "请求失败"
	}
	return "已完成"
}
