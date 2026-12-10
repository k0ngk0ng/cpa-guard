package mask

import (
	"context"
	"net/http"
	"sync"
	"time"
)

const journalSize = 1000

type RequestIdentity struct {
	ID, Method, Path, APIKey, RemoteIP, KeyID string
	ReceivedAt                                time.Time
}

type Journal struct {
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
	for i := len(record.entry.Attempts) - 1; i >= 0; i-- {
		entry := &record.entry.Attempts[i]
		if entry.Number == attempt {
			entry.FinishedAt = now
			if response != nil {
				entry.ResponseAt, entry.Status = now, response.StatusCode
				entry.RequestID, entry.TraceID = cpaResponseIdentity(response.Header)
			}
			break
		}
	}
}

func (record *RequestRecord) MaskProcessed(duration time.Duration) {
	record.mu.Lock()
	record.entry.MaskDurationMS = milliseconds(duration)
	record.mu.Unlock()
}

func (record *RequestRecord) Returned() {
	record.mu.Lock()
	if record.entry.ReturnedAt.IsZero() {
		record.entry.ReturnedAt = time.Now()
	}
	record.mu.Unlock()
}

func (record *RequestRecord) Finish(status, attempts int, outcome string) {
	record.mu.Lock()
	record.entry.Status, record.entry.AttemptCount, record.entry.Outcome = status, attempts, outcome
	record.entry.Completed, record.entry.CompletedAt = true, time.Now()
	record.entry.DurationMS = milliseconds(record.entry.CompletedAt.Sub(record.entry.Time))
	record.mu.Unlock()
}

func (record *RequestRecord) snapshot() auditEntry {
	record.mu.Lock()
	defer record.mu.Unlock()
	entry := record.entry
	entry.Attempts = append([]cpaAttempt(nil), entry.Attempts...)
	for _, attempt := range entry.Attempts {
		if entry.SubmittedAt.IsZero() {
			entry.SubmittedAt = attempt.SubmittedAt
		}
		if !attempt.ResponseAt.IsZero() {
			entry.UpstreamResponseAt = attempt.ResponseAt
		}
	}
	if !entry.Completed {
		entry.DurationMS = milliseconds(time.Since(entry.Time))
	}
	return entry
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
	var submitted, responded time.Time
	attempts := make([]map[string]any, 0, len(entry.Attempts))
	for _, attempt := range entry.Attempts {
		if submitted.IsZero() {
			submitted = attempt.SubmittedAt
		}
		if !attempt.ResponseAt.IsZero() {
			responded = attempt.ResponseAt
		}
		attempts = append(attempts, map[string]any{"attempt": attempt.Number, "status": attempt.Status, "request_id": attempt.RequestID, "trace_id": attempt.TraceID, "submitted_at": stamp(attempt.SubmittedAt), "response_at": stamp(attempt.ResponseAt), "finished_at": stamp(attempt.FinishedAt)})
	}
	var responseCompleted any
	if !entry.ReturnedAt.IsZero() {
		responseCompleted = stamp(entry.CompletedAt)
	}
	fields := map[string]any{"received_at": stamp(entry.Time), "upstream_submitted_at": stamp(submitted), "upstream_response_at": stamp(responded), "response_started_at": stamp(entry.ReturnedAt), "response_completed_at": responseCompleted, "completed_at": stamp(entry.CompletedAt), "duration_ms": entry.DurationMS, "mask_duration_ms": entry.MaskDurationMS, "masked": entry.Masked, "upstream_attempts": attempts}
	if !submitted.IsZero() {
		fields["before_upstream_ms"] = milliseconds(submitted.Sub(entry.Time))
	}
	if !responded.IsZero() && !entry.ReturnedAt.IsZero() {
		fields["after_upstream_headers_ms"] = milliseconds(entry.ReturnedAt.Sub(responded))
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
	if status >= 200 && !w.sent {
		w.sent = true
		w.record.Returned()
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
	if !w.sent {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *observedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func clock(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	return value.UTC().Format("15:04:05.000")
}

func shortClock(value time.Time) string {
	if value.IsZero() {
		return "—"
	}
	return value.UTC().Format("01-02 15:04:05")
}
