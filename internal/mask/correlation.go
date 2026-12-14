package mask

import (
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

type cpaAttempt struct {
	Number, Status                               int
	RequestID, TraceID                           string
	SubmittedAt, ResponseAt, FinishedAt          time.Time
	Duration, HeaderWait, ReadDuration, RetryGap time.Duration
}

type requestTrace struct {
	mu        sync.Mutex
	attempts  []cpaAttempt
	completed bool
	requestID string
	logger    *slog.Logger
}

func validRequestID(value string) bool {
	if len(value) != 8 && len(value) != 36 {
		return false
	}
	for i, c := range value {
		if len(value) == 36 && (i == 8 || i == 13 || i == 18 || i == 23) {
			if c != '-' {
				return false
			}
			continue
		}
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

func cpaResponseIdentity(header http.Header) (string, string) {
	values := header.Values("X-CPA-TRACE-ID")
	if len(values) != 1 {
		return "", ""
	}
	trace := strings.TrimSpace(values[0])
	if len(trace) < 25 || len(trace) > 256 || trace[14] != '-' {
		return "", ""
	}
	if _, err := time.Parse("20060102150405", trace[:14]); err != nil {
		return "", ""
	}
	for _, size := range []int{36, 8} {
		at := len(trace) - size
		if at <= 16 || trace[at-1] != '-' || !validRequestID(trace[at:]) {
			continue
		}
		index := trace[15 : at-1]
		if len(index) > 128 {
			continue
		}
		valid := true
		for _, c := range index {
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_' || c == '.') {
				valid = false
			}
		}
		if valid {
			return trace[at:], trace
		}
	}
	return "", ""
}

func (exchange *Exchange) ObserveResponse(response *http.Response, attempt int) {
	trace := exchange.trace
	if trace == nil {
		return
	}
	entry := cpaAttempt{Number: attempt}
	if response != nil {
		entry.Status = response.StatusCode
		entry.RequestID, entry.TraceID = cpaResponseIdentity(response.Header)
	}
	trace.mu.Lock()
	trace.attempts = append(trace.attempts, entry)
	trace.mu.Unlock()
	trace.logger.Info("CPA request correlation", "event", "masking_correlation", "request_id", trace.requestID, "cpa_request_id", entry.RequestID, "cpa_trace_id", entry.TraceID, "attempt", attempt, "status", entry.Status)
}

func (exchange *Exchange) Complete() {
	if exchange.trace != nil {
		exchange.trace.mu.Lock()
		exchange.trace.completed = true
		exchange.trace.mu.Unlock()
	}
}

func (trace *requestTrace) snapshot() ([]cpaAttempt, bool) {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return append([]cpaAttempt(nil), trace.attempts...), trace.completed
}
