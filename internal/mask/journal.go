package mask

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/k0ngk0ng/cpa-guard/internal/session"
)

const journalSize = 1000

type RequestIdentity struct {
	ID, Method, Path, APIKey, RemoteIP, KeyID string
	ReceivedAt                                time.Time
}

type Journal struct {
	Archive    *session.Store
	mu         sync.Mutex
	recent     [journalSize]*RequestRecord
	next, size int
	total      uint64
	byID       map[string]*RequestRecord
}

type RequestRecord struct {
	mu    sync.Mutex
	entry auditEntry
}

type requestRecordKey struct{}

func NewJournal() *Journal { return &Journal{byID: make(map[string]*RequestRecord)} }

func (journal *Journal) Begin(identity RequestIdentity) *RequestRecord {
	record := &RequestRecord{entry: auditEntry{RequestID: identity.ID, Method: identity.Method, Path: identity.Path, APIKey: identity.APIKey, KeyID: identity.KeyID, RemoteIP: identity.RemoteIP, Time: identity.ReceivedAt}}
	journal.mu.Lock()
	if old := journal.recent[journal.next]; old != nil {
		delete(journal.byID, old.entry.RequestID)
	}
	journal.recent[journal.next] = record
	journal.byID[identity.ID] = record
	journal.next = (journal.next + 1) % journalSize
	journal.size = min(journal.size+1, journalSize)
	journal.total++
	journal.mu.Unlock()
	return record
}

func WithRequestRecord(ctx context.Context, record *RequestRecord) context.Context {
	return context.WithValue(ctx, requestRecordKey{}, record)
}

func RequestRecordFrom(ctx context.Context) *RequestRecord {
	record, _ := ctx.Value(requestRecordKey{}).(*RequestRecord)
	return record
}

func (record *RequestRecord) Submitted(attempt int) {
	record.mu.Lock()
	record.entry.Attempts = append(record.entry.Attempts, cpaAttempt{Number: attempt, SubmittedAt: time.Now()})
	record.mu.Unlock()
}

func (record *RequestRecord) Responded(response *http.Response, attempt int) {
	now := time.Now()
	record.mu.Lock()
	defer record.mu.Unlock()
	index := len(record.entry.Attempts) - 1
	if index < 0 || record.entry.Attempts[index].Number != attempt {
		return
	}
	entry := &record.entry.Attempts[index]
	if response == nil {
		entry.FinishedAt = now
		return
	}
	entry.ResponseAt, entry.Status = now, response.StatusCode
	entry.RequestID, entry.TraceID = cpaResponseIdentity(response.Header)
	if response.StatusCode == http.StatusSwitchingProtocols {
		return
	}
	if response.Body == nil || response.Body == http.NoBody {
		entry.FinishedAt = now
		return
	}
	response.Body = &observedBody{ReadCloser: response.Body, record: record, index: index}
}

func (record *RequestRecord) UpstreamFinished(attempt int) {
	record.mu.Lock()
	defer record.mu.Unlock()
	index := len(record.entry.Attempts) - 1
	if index >= 0 && record.entry.Attempts[index].Number == attempt && record.entry.Attempts[index].FinishedAt.IsZero() {
		record.entry.Attempts[index].FinishedAt = time.Now()
	}
}

type observedBody struct {
	io.ReadCloser
	record *RequestRecord
	index  int
	once   sync.Once
}

func (body *observedBody) finish() {
	body.once.Do(func() {
		now := time.Now()
		body.record.mu.Lock()
		body.record.entry.Attempts[body.index].FinishedAt = now
		body.record.mu.Unlock()
	})
}

func (body *observedBody) Read(data []byte) (int, error) {
	n, err := body.ReadCloser.Read(data)
	if err != nil {
		body.finish()
	}
	return n, err
}

func (body *observedBody) Close() error {
	body.finish()
	return body.ReadCloser.Close()
}

func (record *RequestRecord) SetRequestedModel(r *http.Request, model string) {
	if pathModel := routeFor(r).model; pathModel != "" {
		model = pathModel
	} else if r.Method == http.MethodGet && r.URL.RawQuery != "" {
		query, err := url.ParseQuery(r.URL.RawQuery)
		values := query["model"]
		if err != nil || len(values) > 1 || len(values) == 1 && model != "" && values[0] != model {
			return
		}
		if len(values) == 1 {
			model = values[0]
		}
	}
	if model == "" || len(model) > 512 || strings.TrimSpace(model) == "" || strings.IndexFunc(model, unicode.IsControl) >= 0 {
		return
	}
	record.mu.Lock()
	record.entry.RequestedModel = strings.Clone(model)
	record.mu.Unlock()
}

func (record *RequestRecord) SetRejectionReason(reason string) {
	record.mu.Lock()
	record.entry.RejectionReason = reason
	record.mu.Unlock()
}

func (record *RequestRecord) MissingUsage() {
	record.mu.Lock()
	record.entry.UsageMissing = true
	record.mu.Unlock()
}

var sessionNotes = map[session.Status]string{
	session.Accepted:        "归档中",
	session.KeyExcluded:     "Key 不在采集名单",
	session.Unrecognized:    "未识别为 Codex",
	session.InvalidIdentity: "会话标识无效",
	session.Unsupported:     "请求格式不支持",
	session.LimitExceeded:   "超出采集容量",
	session.Failed:          "归档失败",
}

func (record *RequestRecord) UpdateSession(status session.Status, id string) {
	record.mu.Lock()
	record.entry.SessionID = id
	record.entry.SessionNote = sessionNotes[status]
	if id != "" {
		record.entry.SessionNote = ""
	}
	record.mu.Unlock()
}

func (record *RequestRecord) MaskStarted() {
	record.mu.Lock()
	record.entry.MaskStartedAt = time.Now()
	record.mu.Unlock()
}

func (record *RequestRecord) MaskProcessed() {
	record.mu.Lock()
	record.entry.MaskFinishedAt = time.Now()
	record.entry.MaskDuration = record.entry.MaskFinishedAt.Sub(record.entry.MaskStartedAt)
	record.entry.MaskProcessed = true
	record.mu.Unlock()
}

func (record *RequestRecord) restored() {
	if record == nil {
		return
	}
	record.mu.Lock()
	defer record.mu.Unlock()
	record.entry.RestoreLastAt = time.Now()
	if record.entry.RestoreFirstAt.IsZero() {
		record.entry.RestoreFirstAt = record.entry.RestoreLastAt
	}
}

func (e auditEntry) MaskStatus() string {
	switch {
	case e.Bypass != "":
		return "bypassed"
	case e.Masked:
		return "masked"
	case e.Warned:
		return "warned"
	case e.MaskProcessed:
		return "clean"
	case !e.MaskStartedAt.IsZero():
		return "processing"
	default:
		return "skipped"
	}
}

func (record *RequestRecord) Timing() session.Timing {
	e := record.snapshot()
	return session.Timing{
		Started: e.Time.UTC(), Finished: e.CompletedAt.UTC(), Status: e.Status,
		Attempts: e.AttemptCount, Outcome: e.Outcome, MaskStatus: e.MaskStatus(),
		MaskStart: e.MaskStartedAt.UTC(), MaskEnd: e.MaskFinishedAt.UTC(), Duration: milliseconds(e.MaskDuration),
		RestoreFirst: e.RestoreFirstAt.UTC(), RestoreLast: e.RestoreLastAt.UTC(),
		Kinds: e.MaskedKinds, Warnings: e.WarningKinds, Bypass: e.Bypass,
	}
}

func (record *RequestRecord) Returned(status int, webSocket bool) {
	record.mu.Lock()
	if record.entry.ReturnedAt.IsZero() {
		record.entry.ReturnedAt = time.Now()
		record.entry.Status = status
		record.entry.WebSocket = webSocket
	}
	record.mu.Unlock()
}

var webSocketEvents = map[string]string{
	"response.create":      "收到本轮请求",
	"response.append":      "收到本轮请求",
	"response.created":     "响应已开始",
	"response.in_progress": "响应处理中",
	"response.completed":   "响应已完成",
	"response.incomplete":  "响应未完成",
	"response.failed":      "响应失败",
	"response.cancelled":   "响应已取消",
	"response.done":        "响应已结束",
	"error":                "上游报错",
}

func (record *RequestRecord) WebSocketEvent(kind string) {
	label := webSocketEvents[kind]
	if record == nil || label == "" {
		return
	}
	record.mu.Lock()
	record.entry.LastWebSocketEvent = label
	record.entry.LastWebSocketEventAt = time.Now()
	record.mu.Unlock()
}

func (record *RequestRecord) Finish(status, attempts int, outcome string) {
	record.mu.Lock()
	record.entry.Status, record.entry.AttemptCount, record.entry.Outcome = status, attempts, outcome
	record.entry.Completed, record.entry.CompletedAt = true, time.Now()
	record.mu.Unlock()
}

func (record *RequestRecord) snapshot() auditEntry {
	record.mu.Lock()
	defer record.mu.Unlock()
	entry := record.entry
	entry.Attempts = append([]cpaAttempt(nil), entry.Attempts...)
	end := entry.CompletedAt
	if !entry.Completed {
		end = time.Now()
	}
	entry.Duration = end.Sub(entry.Time)
	if !entry.ReturnedAt.IsZero() {
		entry.ReturnDuration = end.Sub(entry.ReturnedAt)
	}
	for i := range entry.Attempts {
		attempt := &entry.Attempts[i]
		if i == 0 {
			entry.SubmittedAt = attempt.SubmittedAt
		} else {
			attempt.RetryGap = attempt.SubmittedAt.Sub(entry.Attempts[i-1].FinishedAt)
			entry.RetryGap += attempt.RetryGap
		}
		finish := attempt.FinishedAt
		if finish.IsZero() {
			finish = end
		}
		attempt.Duration = finish.Sub(attempt.SubmittedAt)
		attempt.HeaderWait = attempt.Duration
		if !attempt.ResponseAt.IsZero() {
			attempt.HeaderWait = attempt.ResponseAt.Sub(attempt.SubmittedAt)
			attempt.ReadDuration = finish.Sub(attempt.ResponseAt)
		}
		entry.UpstreamResponseAt = attempt.ResponseAt
		entry.UpstreamDuration += attempt.Duration
		entry.HeaderWait += attempt.HeaderWait
	}
	return entry
}

func (journal *Journal) forgetKey(id string) {
	journal.mu.Lock()
	defer journal.mu.Unlock()
	for _, record := range journal.byID {
		record.mu.Lock()
		if record.entry.KeyID == id {
			record.entry.KeyID = ""
		}
		record.mu.Unlock()
	}
}

func (journal *Journal) snapshot() ([]auditEntry, uint64) {
	journal.mu.Lock()
	records := make([]*RequestRecord, 0, journal.size)
	for i := 0; i < journal.size; i++ {
		records = append(records, journal.recent[(journal.next-1-i+journalSize)%journalSize])
	}
	total := journal.total
	journal.mu.Unlock()
	entries := make([]auditEntry, 0, len(records))
	for _, record := range records {
		entries = append(entries, record.snapshot())
	}
	return entries, total
}

func (journal *Journal) matched(entry auditEntry) {
	journal.mu.Lock()
	record := journal.byID[entry.RequestID]
	journal.mu.Unlock()
	if record == nil {
		return
	}
	record.mu.Lock()
	if entry.Action == "masked" {
		record.entry.MaskedKinds = entry.Kinds
	} else if entry.Action == "warned" {
		record.entry.WarningKinds = entry.Kinds
	}
	record.entry.MatchCount += entry.MatchCount
	record.entry.Masked = record.entry.Masked || entry.Action == "masked"
	record.entry.Warned = record.entry.Warned || entry.Action == "warned"
	record.entry.Client = entry.Client
	if entry.Action == "masked" || record.entry.Reason == "" {
		record.entry.Reason = entry.Reason
	}
	record.mu.Unlock()
}

func milliseconds(duration time.Duration) float64 {
	return float64(duration) / float64(time.Millisecond)
}

func stamp(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func (record *RequestRecord) LogFields() map[string]any {
	entry := record.snapshot()
	attempts := make([]map[string]any, 0, len(entry.Attempts))
	for _, attempt := range entry.Attempts {
		attempts = append(attempts, map[string]any{
			"attempt": attempt.Number, "status": attempt.Status, "request_id": attempt.RequestID, "trace_id": attempt.TraceID,
			"submitted_at": stamp(attempt.SubmittedAt), "response_at": stamp(attempt.ResponseAt), "finished_at": stamp(attempt.FinishedAt),
		})
	}
	var responseCompleted any
	if !entry.ReturnedAt.IsZero() && !entry.Interrupted() {
		responseCompleted = stamp(entry.CompletedAt)
	}
	fields := map[string]any{
		"mask_started_at": stamp(entry.MaskStartedAt), "mask_finished_at": stamp(entry.MaskFinishedAt), "mask_status": entry.MaskStatus(),
		"restore_first_at": stamp(entry.RestoreFirstAt), "restore_last_at": stamp(entry.RestoreLastAt),
		"received_at": stamp(entry.Time), "upstream_submitted_at": stamp(entry.SubmittedAt), "upstream_response_at": stamp(entry.UpstreamResponseAt),
		"response_started_at": stamp(entry.ReturnedAt), "response_completed_at": responseCompleted, "completed_at": stamp(entry.CompletedAt),
		"duration_ms": milliseconds(entry.Duration), "mask_duration_ms": milliseconds(entry.MaskDuration), "masked": entry.Masked, "upstream_attempts": attempts,
	}
	if entry.TokensCharged > 0 {
		fields["tokens_charged"] = entry.TokensCharged
		fields["credits_charged"] = entry.CreditsCharged
	}
	if entry.UsageMissing {
		fields["token_usage_missing"] = true
	}
	if !entry.SubmittedAt.IsZero() {
		fields["before_upstream_ms"] = milliseconds(entry.SubmittedAt.Sub(entry.Time))
		fields["upstream_duration_ms"] = milliseconds(entry.UpstreamDuration)
		fields["upstream_wait_ms"] = milliseconds(entry.HeaderWait)
		fields["retry_gap_ms"] = milliseconds(entry.RetryGap)
	}
	if !entry.UpstreamResponseAt.IsZero() && !entry.ReturnedAt.IsZero() {
		fields["after_upstream_headers_ms"] = milliseconds(entry.ReturnedAt.Sub(entry.UpstreamResponseAt))
	}
	return fields
}

type observedWriter struct {
	http.ResponseWriter
	record *RequestRecord
	sent   bool
}

func (record *RequestRecord) Wrap(w http.ResponseWriter) http.ResponseWriter {
	return &observedWriter{ResponseWriter: w, record: record}
}

func (w *observedWriter) WriteHeader(status int) {
	if (status >= 200 || status == http.StatusSwitchingProtocols) && !w.sent {
		w.sent = true
		w.record.Returned(status, status == http.StatusSwitchingProtocols && strings.EqualFold(w.Header().Get("Upgrade"), "websocket"))
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *observedWriter) Write(data []byte) (int, error) {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return w.ResponseWriter.Write(data)
}

func (w *observedWriter) Flush() {
	_ = w.FlushError()
}

func (w *observedWriter) FlushError() error {
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
