package main

import (
	"bytes"
	"context"
	cryptorand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mathrand "math/rand"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/k0ngk0ng/cpa-guard/internal/mask"
	"github.com/k0ngk0ng/cpa-guard/internal/session"
)

const (
	defaultUpstreamURL       = "http://127.0.0.1:8317"
	defaultAppPort           = "8217"
	defaultMaxAttempts       = 100
	maxAllowedAttempts       = 500
	defaultMaxElapsed        = 55 * time.Minute
	defaultMaxBodyBytes      = 128 << 20
	defaultMemoryBodyBytes   = 2 << 20
	defaultInitialBackoff    = 250 * time.Millisecond
	defaultMaxBackoff        = 5 * time.Second
	defaultBackoffJitter     = 0.20
	defaultRetryAfterCap     = 60 * time.Second
	defaultDrainBytes        = 1 << 20
	defaultMaxInflight       = 256
	defaultConnectTimeout    = 10 * time.Second
	defaultServerReadHeader  = 30 * time.Second
	defaultServerIdleTimeout = 2 * time.Minute
)

var version = "dev"

func buildVersion(label string) string {
	if label == "dev" || label == "" {
		if info, ok := debug.ReadBuildInfo(); ok && strings.HasPrefix(info.Main.Version, "v") {
			return info.Main.Version
		}
		return "dev"
	}
	if label[0] >= '0' && label[0] <= '9' {
		return "v" + label
	}
	return label
}

type Config struct {
	Sessions               *session.Settings
	ListenAddr             string
	Upstream               *url.URL
	MaxAttempts            int
	MaxElapsed             time.Duration
	MaxBodyBytes           int64
	MemoryBodyBytes        int64
	InitialBackoff         time.Duration
	MaxBackoff             time.Duration
	BackoffJitter          float64
	RetryAfterCap          time.Duration
	MaxResponseDrainBytes  int64
	MaxInflight            int
	ConnectTimeout         time.Duration
	HeaderTimeout          time.Duration
	MetricsEnabled         bool
	BodyDir                string
	Debug                  bool
	StreamRetryBufferBytes int
	Retry429Enabled        bool
	RetryStatuses          map[int]struct{}
	Mask                   *mask.Service
	MaskAdmin              *mask.Service
	KeyControls            *mask.KeyControls
	KeyStateFile           string
	Timezone               *time.Location
	ModelACL               modelACL
	ModelRules             modelRules
	RetryKeys              map[string]bool
}

type configValues func(string) string

func loadProxyConfig(values configValues) (Config, error) {
	zone := values.stringValue("GUARD_TIMEZONE", mask.DefaultTimezone)
	location, err := time.LoadLocation(zone)
	if err != nil || zone == "Local" {
		return Config{}, fmt.Errorf("invalid guard timezone, use an IANA time zone name")
	}
	upstreamText := values.stringValue("UPSTREAM_URL", defaultUpstreamURL)
	upstream, err := url.Parse(upstreamText)
	if err != nil || upstream.Scheme == "" || upstream.Host == "" {
		return Config{}, fmt.Errorf("invalid UPSTREAM_URL")
	}
	if upstream.Scheme != "http" && upstream.Scheme != "https" {
		return Config{}, fmt.Errorf("UPSTREAM_URL must use http or https")
	}

	maxAttempts, err := values.intValue("MAX_ATTEMPTS", defaultMaxAttempts, 1, maxAllowedAttempts)
	if err != nil {
		return Config{}, err
	}
	maxElapsed, err := values.durationMS("MAX_ELAPSED_MS", defaultMaxElapsed)
	if err != nil {
		return Config{}, err
	}
	maxBody, err := values.int64Value("MAX_BODY_BYTES", defaultMaxBodyBytes, 1, 1<<31)
	if err != nil {
		return Config{}, err
	}
	memoryBody, err := values.int64Value("MEMORY_BODY_BYTES", defaultMemoryBodyBytes, 0, 1<<31)
	if err != nil {
		return Config{}, err
	}
	if memoryBody > maxBody {
		memoryBody = maxBody
	}
	streamRetryBuffer, err := values.intValue("STREAM_RETRY_BUFFER_BYTES", defaultStreamRetryBufferBytes, 1, 64<<20)
	if err != nil {
		return Config{}, err
	}
	initialBackoff, err := values.durationMS("INITIAL_BACKOFF_MS", defaultInitialBackoff)
	if err != nil {
		return Config{}, err
	}
	maxBackoff, err := values.durationMS("MAX_BACKOFF_MS", defaultMaxBackoff)
	if err != nil {
		return Config{}, err
	}
	if maxBackoff < initialBackoff {
		return Config{}, fmt.Errorf("MAX_BACKOFF_MS must be >= INITIAL_BACKOFF_MS")
	}
	jitter, err := values.floatValue("BACKOFF_JITTER", defaultBackoffJitter, 0, 1)
	if err != nil {
		return Config{}, err
	}
	retryAfterCap, err := values.durationMS("RETRY_AFTER_CAP_MS", defaultRetryAfterCap)
	if err != nil {
		return Config{}, err
	}
	drainBytes, err := values.int64Value("MAX_RESPONSE_DRAIN_BYTES", defaultDrainBytes, 0, 1<<31)
	if err != nil {
		return Config{}, err
	}
	maxInflight, err := values.intValue("MAX_INFLIGHT", defaultMaxInflight, 0, 100000)
	if err != nil {
		return Config{}, err
	}
	connectTimeout, err := values.durationMS("CONNECT_TIMEOUT_MS", defaultConnectTimeout)
	if err != nil {
		return Config{}, err
	}
	headerTimeout, err := values.durationMS("UPSTREAM_HEADER_TIMEOUT_MS", 0)
	if err != nil {
		return Config{}, err
	}

	statuses := map[int]struct{}{502: {}, 503: {}, 504: {}}
	if raw := strings.TrimSpace(values("RETRY_STATUSES")); raw != "" {
		statuses = make(map[int]struct{})
		for _, item := range strings.Split(raw, ",") {
			status, parseErr := strconv.Atoi(strings.TrimSpace(item))
			if parseErr != nil || status < 100 || status > 599 {
				return Config{}, fmt.Errorf("invalid RETRY_STATUSES value")
			}
			statuses[status] = struct{}{}
		}
	}

	listenAddr := strings.TrimSpace(values("LISTEN_ADDR"))
	if listenAddr == "" {
		appPort := values.stringValue("APP_PORT", defaultAppPort)
		parsedPort, portErr := strconv.Atoi(appPort)
		if portErr != nil || parsedPort < 1 || parsedPort > 65535 {
			return Config{}, fmt.Errorf("APP_PORT must be an integer between 1 and 65535")
		}
		listenAddr = "0.0.0.0:" + appPort
	}

	return Config{
		ListenAddr:             listenAddr,
		Upstream:               upstream,
		MaxAttempts:            maxAttempts,
		MaxElapsed:             maxElapsed,
		MaxBodyBytes:           maxBody,
		MemoryBodyBytes:        memoryBody,
		InitialBackoff:         initialBackoff,
		MaxBackoff:             maxBackoff,
		BackoffJitter:          jitter,
		RetryAfterCap:          retryAfterCap,
		MaxResponseDrainBytes:  drainBytes,
		MaxInflight:            maxInflight,
		ConnectTimeout:         connectTimeout,
		HeaderTimeout:          headerTimeout,
		MetricsEnabled:         values.boolValue("METRICS_ENABLED", false),
		BodyDir:                values.stringValue("BODY_DIR", os.TempDir()),
		Debug:                  values.boolValue("DEBUG", false),
		KeyStateFile:           values.stringValue("GUARD_KEY_STATE_FILE", "state/keys.toml"),
		Timezone:               location,
		StreamRetryBufferBytes: streamRetryBuffer,
		Retry429Enabled:        values.boolValue("RETRY_429_ENABLED", true),
		RetryStatuses:          statuses,
	}, nil
}

func (values configValues) stringValue(name, fallback string) string {
	if value := strings.TrimSpace(values(name)); value != "" {
		return value
	}
	return fallback
}

func (values configValues) intValue(name string, fallback, min, max int) (int, error) {
	value := strings.TrimSpace(values(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.Atoi(value)
	if err != nil || parsed < min || parsed > max {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, min, max)
	}
	return parsed, nil
}

func (values configValues) int64Value(name string, fallback, min, max int64) (int64, error) {
	value := strings.TrimSpace(values(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < min || parsed > max {
		return 0, fmt.Errorf("%s must be an integer between %d and %d", name, min, max)
	}
	return parsed, nil
}

func (values configValues) durationMS(name string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(values(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed < 0 || parsed > math.MaxInt64/int64(time.Millisecond) {
		return 0, fmt.Errorf("%s must be a non-negative integer in milliseconds", name)
	}
	return time.Duration(parsed) * time.Millisecond, nil
}

func (values configValues) floatValue(name string, fallback, min, max float64) (float64, error) {
	value := strings.TrimSpace(values(name))
	if value == "" {
		return fallback, nil
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(parsed) || math.IsInf(parsed, 0) || parsed < min || parsed > max {
		return 0, fmt.Errorf("%s must be a number between %g and %g", name, min, max)
	}
	return parsed, nil
}

func (values configValues) boolValue(name string, fallback bool) bool {
	value := strings.TrimSpace(values(name))
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fallback
	}
	return parsed
}

type httpError struct {
	Reset       *mask.QuotaReset
	Status      int
	Message     string
	AdminReason string
}

func (e *httpError) Error() string { return e.Message }

type spooledBody struct {
	dir  string
	path string
	size int64
	data []byte
}

func (b *spooledBody) cleanup() {
	if b == nil || b.dir == "" {
		return
	}
	_ = os.RemoveAll(b.dir)
}

func spoolBody(r *http.Request, cfg Config) (*spooledBody, error) {
	if r.Body == nil || r.ContentLength == 0 {
		return nil, nil
	}
	if r.ContentLength > cfg.MaxBodyBytes {
		return nil, &httpError{Status: http.StatusRequestEntityTooLarge, Message: "request body exceeds configured limit"}
	}
	if cfg.MemoryBodyBytes > 0 && r.ContentLength >= 0 && r.ContentLength <= cfg.MemoryBodyBytes {
		data, readErr := io.ReadAll(io.LimitReader(r.Body, cfg.MaxBodyBytes+1))
		if readErr != nil {
			return nil, fmt.Errorf("read request body in memory: %w", readErr)
		}
		if int64(len(data)) > cfg.MaxBodyBytes {
			return nil, &httpError{Status: http.StatusRequestEntityTooLarge, Message: "request body exceeds configured limit"}
		}
		return &spooledBody{size: int64(len(data)), data: data}, nil
	}

	dir, err := os.MkdirTemp(cfg.BodyDir, "cpa-guard-")
	if err != nil {
		return nil, fmt.Errorf("create request spool directory: %w", err)
	}
	path := filepath.Join(dir, "body")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("create request spool file: %w", err)
	}

	limited := io.LimitReader(r.Body, cfg.MaxBodyBytes+1)
	size, copyErr := io.Copy(file, limited)
	closeErr := file.Close()
	if copyErr != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("read request body to spool: %w", copyErr)
	}
	if closeErr != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("close request spool file: %w", closeErr)
	}
	if size > cfg.MaxBodyBytes {
		_ = os.RemoveAll(dir)
		return nil, &httpError{Status: http.StatusRequestEntityTooLarge, Message: "request body exceeds configured limit"}
	}
	return &spooledBody{dir: dir, path: path, size: size}, nil
}

var hopByHopHeaders = map[string]struct{}{
	"connection":          {},
	"keep-alive":          {},
	"proxy-authenticate":  {},
	"proxy-authorization": {},
	"te":                  {},
	"trailer":             {},
	"transfer-encoding":   {},
	"upgrade":             {},
	"expect":              {},
}

func cloneRequestHeaders(src http.Header) http.Header {
	dst := make(http.Header, len(src))
	for key, values := range src {
		if _, hop := hopByHopHeaders[strings.ToLower(key)]; hop || strings.EqualFold(key, "host") || strings.EqualFold(key, "content-length") {
			continue
		}
		dst[key] = append([]string(nil), values...)
	}

	for _, value := range src.Values("Connection") {
		for _, token := range strings.Split(value, ",") {
			dst.Del(strings.TrimSpace(token))
		}
	}
	return dst
}

func targetURL(base *url.URL, r *http.Request) *url.URL {
	target := *base
	prefix := strings.TrimRight(base.Path, "/")
	path := r.URL.Path
	if path == "" {
		path = "/"
	}
	target.Path = prefix + path
	target.RawPath = ""
	target.RawQuery = r.URL.RawQuery
	return &target
}

type attemptResult struct {
	response *http.Response
	upgrade  *websocket.Conn
	err      error
	release  func()
}

func (p *Proxy) doAttempt(incoming *http.Request, body *spooledBody, attempt int, deadline time.Time) attemptResult {
	if isWebSocketRequest(incoming) {
		return p.doWebSocketAttempt(incoming, attempt, deadline)
	}
	ctx, cancel := context.WithCancel(incoming.Context())
	released := false
	var releaseMu sync.Mutex
	release := func() {
		releaseMu.Lock()
		defer releaseMu.Unlock()
		if !released {
			released = true
			cancel()
		}
	}

	var deadlineTimer *time.Timer
	if !deadline.IsZero() {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			release()
			return attemptResult{err: context.DeadlineExceeded}
		}
		deadlineTimer = time.AfterFunc(remaining, cancel)
	}

	target := targetURL(p.cfg.Upstream, incoming)
	var reader io.Reader
	var bodyFile *os.File
	if body != nil {
		if body.path != "" {
			var err error
			bodyFile, err = os.Open(body.path)
			if err != nil {
				if deadlineTimer != nil {
					deadlineTimer.Stop()
				}
				release()
				return attemptResult{err: err}
			}
			reader = bodyFile
		} else {
			reader = bytes.NewReader(body.data)
		}
	}

	upstreamRequest, err := http.NewRequestWithContext(ctx, incoming.Method, target.String(), reader)
	if err != nil {
		if bodyFile != nil {
			_ = bodyFile.Close()
		}
		if deadlineTimer != nil {
			deadlineTimer.Stop()
		}
		release()
		return attemptResult{err: err}
	}
	upstreamRequest.Header = cloneRequestHeaders(incoming.Header)
	if (p.cfg.ModelRules != nil || p.cfg.ModelACL != nil) && incoming.Method == http.MethodGet && incoming.URL.Path == "/v1/models" {
		upstreamRequest.Header.Set("Accept-Encoding", "identity")
		upstreamRequest.Header.Del("If-None-Match")
		upstreamRequest.Header.Del("If-Modified-Since")
		upstreamRequest.Header.Del("Range")
	}
	if body != nil {
		upstreamRequest.ContentLength = body.size
		upstreamRequest.Header.Set("Content-Length", strconv.FormatInt(body.size, 10))
	} else {
		upstreamRequest.ContentLength = 0
	}
	if incoming.Host != "" {
		upstreamRequest.Host = incoming.Host
	}

	record := mask.RequestRecordFrom(incoming.Context())
	if record != nil {
		record.Submitted(attempt)
	}
	response, err := p.client.Do(upstreamRequest)
	if record != nil {
		record.Responded(response, attempt)
	}
	if bodyFile != nil {
		_ = bodyFile.Close()
	}
	if deadlineTimer != nil {
		deadlineTimer.Stop()
	}
	if err != nil {
		release()
		return attemptResult{err: err}
	}
	return attemptResult{response: response, release: release}
}

func (p *Proxy) canRetry(attempt, maxAttempts int, deadline time.Time, delay time.Duration) bool {
	if attempt >= maxAttempts {
		return false
	}
	if deadline.IsZero() {
		return true
	}
	return time.Now().Add(delay).Before(deadline)
}

func (p *Proxy) retryDelay(attempt int, retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		if p.cfg.RetryAfterCap > 0 && retryAfter > p.cfg.RetryAfterCap {
			return p.cfg.RetryAfterCap
		}
		return retryAfter
	}

	delay := p.cfg.InitialBackoff
	for index := 1; index < attempt && delay < p.cfg.MaxBackoff; index++ {
		if delay > p.cfg.MaxBackoff/2 {
			delay = p.cfg.MaxBackoff
			break
		}
		delay *= 2
	}
	if delay > p.cfg.MaxBackoff {
		delay = p.cfg.MaxBackoff
	}
	if p.cfg.BackoffJitter == 0 || delay == 0 {
		return delay
	}
	factor := 1 + ((mathrand.Float64()*2 - 1) * p.cfg.BackoffJitter)
	if factor < 0 {
		factor = 0
	}
	return time.Duration(float64(delay) * factor)
}

func parseRetryAfter(value string) time.Duration {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		return time.Duration(seconds) * time.Second
	}
	if when, err := http.ParseTime(value); err == nil {
		if delay := time.Until(when); delay > 0 {
			return delay
		}
	}
	return 0
}

func drainResponse(response *http.Response, limit int64) {
	if response == nil || response.Body == nil {
		return
	}
	if limit > 0 {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, limit))
	} else {
		_, _ = io.Copy(io.Discard, response.Body)
	}
	_ = response.Body.Close()
}

func sleepContext(ctx context.Context, delay time.Duration) error {
	if delay <= 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
			return nil
		}
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func responseHeaders(dst, src http.Header) {
	for key, values := range src {
		if _, hop := hopByHopHeaders[strings.ToLower(key)]; hop {
			continue
		}
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

type flushWriter struct {
	w http.ResponseWriter
}

func (f flushWriter) Write(data []byte) (int, error) {
	n, err := f.w.Write(data)
	if flusher, ok := f.w.(http.Flusher); ok {
		flusher.Flush()
	}
	return n, err
}

func forwardResponse(w http.ResponseWriter, response *http.Response, attempts int, exchange *mask.Exchange) (int, error) {
	defer response.Body.Close()
	responseHeaders(w.Header(), response.Header)
	w.Header().Set("X-Cpa-Guard-Attempts", strconv.Itoa(attempts))
	if exchange != nil {
		return exchange.Forward(w, response)
	}
	status := response.StatusCode
	w.WriteHeader(status)
	_, err := io.Copy(flushWriter{w: w}, response.Body)
	return status, err
}

func clientError(status int, message string, reset *mask.QuotaReset) map[string]any {
	if reset != nil {
		at := reset.AvailableAt()
		seconds := max(int64(1), int64((time.Until(at)+time.Second-1)/time.Second))
		data := map[string]any{"type": "cpa_guard_error", "code": "credit_quota_exhausted", "reset_at": at, "retry_after": seconds}
		var limits []string
		if !reset.Weekly.IsZero() {
			data["weekly_reset_at"] = reset.Weekly
			limits = append(limits, "weekly")
		}
		if !reset.Monthly.IsZero() {
			data["monthly_reset_at"] = reset.Monthly
			limits = append(limits, "monthly")
		}
		data["message"] = "Credit quota exhausted (" + strings.Join(limits, " and ") + "). Retry at " + at.Format(time.RFC3339Nano) + "."
		return data
	}
	if status == http.StatusTooManyRequests {
		message = http.StatusText(status)
	}
	return map[string]any{"type": "cpa_guard_error", "message": message}
}

func sendJSONError(w http.ResponseWriter, status int, message string, attempts int) {
	sendGuardError(w, status, message, attempts, nil)
}

func sendGuardError(w http.ResponseWriter, status int, message string, attempts int, reset *mask.QuotaReset) {
	if status == 0 {
		status = http.StatusServiceUnavailable
	}
	detail := clientError(status, message, reset)
	if reset != nil {
		w.Header().Set("Retry-After", fmt.Sprint(detail["retry_after"]))
	}
	payload, _ := json.Marshal(map[string]any{"error": detail})
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if attempts > 0 {
		w.Header().Set("X-Cpa-Guard-Attempts", strconv.Itoa(attempts))
	}
	w.WriteHeader(status)
	_, _ = w.Write(payload)
}

type metrics struct {
	requests        atomic.Uint64
	attempts        atomic.Uint64
	retries         atomic.Uint64
	retry502        atomic.Uint64
	retry503        atomic.Uint64
	retry504        atomic.Uint64
	retryNetwork    atomic.Uint64
	clientCancelled atomic.Uint64
	inflight        atomic.Int64
	statusClasses   [5]atomic.Uint64
}

func (m *metrics) recordStatus(status int) {
	class := status / 100
	if class >= 1 && class <= 5 {
		m.statusClasses[class-1].Add(1)
	}
}

func (m *metrics) render(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "# HELP cpa_guard_requests_total API requests handled by cpa-guard.\n# TYPE cpa_guard_requests_total counter\ncpa_guard_requests_total %d\n", m.requests.Load())
	fmt.Fprintf(w, "# HELP cpa_guard_attempts_total Upstream attempts, including the initial attempt.\n# TYPE cpa_guard_attempts_total counter\ncpa_guard_attempts_total %d\n", m.attempts.Load())
	fmt.Fprintf(w, "# HELP cpa_guard_retries_total Upstream retries performed.\n# TYPE cpa_guard_retries_total counter\ncpa_guard_retries_total %d\n", m.retries.Load())
	fmt.Fprintf(w, "# TYPE cpa_guard_retry_responses_total counter\ncpa_guard_retry_responses_total{status=\"502\"} %d\ncpa_guard_retry_responses_total{status=\"503\"} %d\ncpa_guard_retry_responses_total{status=\"504\"} %d\n", m.retry502.Load(), m.retry503.Load(), m.retry504.Load())
	fmt.Fprintf(w, "# TYPE cpa_guard_retry_network_errors_total counter\ncpa_guard_retry_network_errors_total %d\n", m.retryNetwork.Load())
	fmt.Fprintf(w, "# TYPE cpa_guard_client_cancellations_total counter\ncpa_guard_client_cancellations_total %d\n", m.clientCancelled.Load())
	fmt.Fprintf(w, "# TYPE cpa_guard_inflight_requests gauge\ncpa_guard_inflight_requests %d\n", m.inflight.Load())
	fmt.Fprintln(w, "# TYPE cpa_guard_responses_total counter")
	for index := 1; index <= 5; index++ {
		fmt.Fprintf(w, "cpa_guard_responses_total{status_class=\"%dxx\"} %d\n", index, m.statusClasses[index-1].Load())
	}
}

type Proxy struct {
	archive  *session.Store
	cfg      Config
	client   *http.Client
	metrics  metrics
	inflight chan struct{}
	journal  *mask.Journal
}

func newProxy(cfg Config) *Proxy {
	maxSockets := cfg.MaxInflight
	if maxSockets <= 0 {
		maxSockets = 256
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           (&net.Dialer{Timeout: cfg.ConnectTimeout, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          maxSockets,
		MaxIdleConnsPerHost:   maxSockets,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   cfg.ConnectTimeout,
		ResponseHeaderTimeout: cfg.HeaderTimeout,
		ExpectContinueTimeout: 1 * time.Second,
	}
	proxy := &Proxy{
		cfg:     cfg,
		journal: mask.NewJournal(),
		client: &http.Client{
			Transport: transport,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	if cfg.Sessions != nil {
		var err error
		proxy.archive, err = session.Open(cfg.Sessions)
		if err != nil {
			fmt.Fprintln(os.Stderr, "Codex session archive unavailable, recording disabled. Check the directory, index and encryption key.")
		}
		proxy.journal.Archive = proxy.archive
	}
	if proxy.cfg.KeyControls == nil {
		proxy.cfg.KeyControls, _ = mask.LoadKeyControls("", cfg.Timezone, false)
	}
	for key := range cfg.ModelACL {
		proxy.cfg.KeyControls.Remember(key, maskAPIKey(key))
	}
	for _, rule := range cfg.ModelRules {
		for _, key := range rule.AllowKeys {
			proxy.cfg.KeyControls.Remember(key, maskAPIKey(key))
		}
	}
	for key := range cfg.RetryKeys {
		proxy.cfg.KeyControls.Remember(key, maskAPIKey(key))
	}
	if cfg.Mask != nil {
		cfg.Mask.BindKeys(proxy.cfg.KeyControls)
		cfg.Mask.BindJournal(proxy.journal)
	}
	if cfg.MaskAdmin != nil && cfg.MaskAdmin != cfg.Mask {
		cfg.MaskAdmin.BindJournal(proxy.journal)
		cfg.MaskAdmin.BindKeys(proxy.cfg.KeyControls)
	}
	if cfg.MaxInflight > 0 {
		proxy.inflight = make(chan struct{}, cfg.MaxInflight)
	}
	return proxy
}

func (p *Proxy) acquire() bool {
	if p.inflight == nil {
		p.metrics.inflight.Add(1)
		return true
	}
	select {
	case p.inflight <- struct{}{}:
		p.metrics.inflight.Add(1)
		return true
	default:
		return false
	}
}

func (p *Proxy) release() {
	if p.inflight != nil {
		<-p.inflight
	}
	p.metrics.inflight.Add(-1)
}

func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/favicon.ico":
		w.WriteHeader(http.StatusNoContent)
		return
	case "/healthz", "/readyz":
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.WriteString(w, "ok\n")
		}
		return
	case "/metrics":
		if !p.cfg.MetricsEnabled {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		p.metrics.render(w)
		return
	}

	if r.URL.Path == "/admin/masking" || r.URL.Path == "/admin/masking/" || r.URL.Path == "/guard" {
		target := "/guard/"
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		http.Redirect(w, r, target, http.StatusPermanentRedirect)
		return
	}
	if r.URL.Path == session.APIPath || strings.HasPrefix(r.URL.Path, session.APIPath+"/") {
		p.archive.SyncAPI(w, r)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/guard/") {
		admin := p.cfg.MaskAdmin
		if admin == nil {
			admin = p.cfg.Mask
		}
		if admin == nil {
			http.NotFound(w, r)
		} else {
			admin.Dashboard(w, r, version)
		}
		return
	}

	p.metrics.requests.Add(1)
	if r.Body != nil {
		defer r.Body.Close()
	}
	start := time.Now()
	requestID := newRequestID()
	w.Header().Set("X-Cpa-Guard-Request-ID", requestID)
	key, credentialError := requestAPIKey(r)
	keyID := mask.KeyID(key)
	record := p.journal.Begin(mask.RequestIdentity{ID: requestID, Method: r.Method, Path: requestLogPath(r), APIKey: maskAPIKey(key), KeyID: keyID, RemoteIP: r.RemoteAddr, ReceivedAt: start})
	r = r.WithContext(mask.WithRequestRecord(r.Context(), record))
	w = record.Wrap(w)
	rejectKey := func(limit *mask.KeyLimit) {
		record.SetRejectionReason(limit.AdminReason)
		sendGuardError(w, limit.Status, limit.Message, 0, limit.Reset)
		p.metrics.recordStatus(limit.Status)
		p.logRequest(requestID, r, limit.Status, 0, limit.Outcome, start)
	}
	if limit := p.cfg.KeyControls.CheckAccess(keyID); limit != nil {
		rejectKey(limit)
		return
	}
	rejectACL := func(err *httpError) {
		record.SetRejectionReason(err.AdminReason)
		sendJSONError(w, err.Status, err.Message, 0)
		p.metrics.recordStatus(err.Status)
		p.logRequest(requestID, r, err.Status, 0, "acl_rejected", start)
	}
	policy, aclErr := p.cfg.authenticateACL(r)
	if aclErr != nil {
		rejectACL(aclErr)
		return
	}
	if credentialError != nil && p.cfg.KeyControls.HasRuleForRequest(r) {
		record.SetRejectionReason(credentialError.AdminReason)
		sendJSONError(w, http.StatusUnauthorized, "ambiguous key credentials", 0)
		p.logRequest(requestID, r, http.StatusUnauthorized, 0, "key_credential_rejected", start)
		return
	}
	var selectedMask *mask.Request
	if p.cfg.Mask != nil && credentialError == nil {
		selectedMask = p.cfg.Mask.ForKey(key)
	}
	if !p.acquire() {
		sendJSONError(w, http.StatusServiceUnavailable, "retry capacity is currently full", 0)
		p.logRequest(requestID, r, http.StatusServiceUnavailable, 0, "capacity_full", start)
		return
	}
	defer p.release()
	modelCatalog := r.Method == http.MethodGet && r.URL.Path == "/v1/models" && !isWebSocketRequest(r)
	releaseKey, keyLimit := p.cfg.KeyControls.Acquire(key, !modelCatalog)
	if keyLimit != nil {
		rejectKey(keyLimit)
		return
	}
	defer releaseKey()

	var body *spooledBody
	var err error
	if selectedMask != nil {
		body, err = spoolMaskBody(r, p.cfg)
	} else {
		body, err = spoolBody(r, p.cfg)
	}
	if body != nil {
		defer body.cleanup()
	}
	if err != nil {
		p.logRequestBodyDebug(requestID, r, err)
		var requestErr *httpError
		if errors.As(err, &requestErr) {
			sendJSONError(w, requestErr.Status, requestErr.Message, 0)
			p.metrics.recordStatus(requestErr.Status)
			p.logRequest(requestID, r, requestErr.Status, 0, "request_rejected", start)
			return
		}
		if r.Context().Err() != nil {
			p.metrics.clientCancelled.Add(1)
			p.logRequest(requestID, r, 0, 0, "client_cancelled", start)
			return
		}
		sendJSONError(w, http.StatusBadRequest, "unable to read request body", 0)
		p.metrics.recordStatus(http.StatusBadRequest)
		p.logRequest(requestID, r, http.StatusBadRequest, 0, "request_body_error", start)
		return
	}

	if policy != nil {
		model, aclErr := policy.authorize(r, body)
		if model != "" || aclErr != nil {
			record.SetRequestedModel(r, model)
		}
		if aclErr != nil {
			rejectACL(aclErr)
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" && r.URL.RawQuery == "" && policy.allow != nil && !policy.unrestricted() {
			policy.allow.writeModels(w)
			p.metrics.recordStatus(http.StatusOK)
			p.logRequest(requestID, r, http.StatusOK, 0, "acl_models", start)
			return
		}
	}
	var counter *mask.CreditMeter
	if r.Method == http.MethodPost {
		var denied *mask.KeyLimit
		counter, denied = p.cfg.KeyControls.Meter(keyID)
		if denied != nil {
			rejectKey(denied)
			return
		}
		if counter != nil {
			model := requestCreditModel(r, body)
			counter.SetModel(r, model)
			record.SetRequestedModel(r, model)
		}
	}
	originalBody := body
	var capture *session.Capture
	if p.archive != nil && credentialError == nil && body != nil {
		capture = p.archive.Begin(w, r, session.Source{
			RequestID: requestID, KeyID: keyID, KeyLabel: maskAPIKey(key),
			Data: body.data, Path: body.path, Size: body.size, Report: record.UpdateSession,
		})
		if capture != nil {
			w = capture
		}
	}
	var exchange *mask.Exchange
	var socketExchange *webSocketExchange
	if isWebSocketRequest(r) {
		socketExchange = &webSocketExchange{keyID: keyID, policy: policy, selected: selectedMask}
	}
	if selectedMask != nil && socketExchange == nil {
		record.MaskStarted()
		body, exchange = p.prepareMask(w, r, body, selectedMask)
		record.MaskProcessed()
	}
	if counter != nil || exchange != nil {
		r = r.Clone(r.Context())
		r.Header.Set("Accept-Encoding", "identity")
	}
	if counter != nil {
		body = includeStreamUsage(r, body)
	}
	status, attempts, outcome := p.forwardWithRetries(w, r, body, exchange, socketExchange, counter)
	if status >= 400 && (policy == nil || policy.unrestricted()) {
		record.SetRequestedModel(r, inspectRequestModel(r, originalBody))
	}
	if status > 0 {
		p.metrics.recordStatus(status)
	}
	if outcome == "client_cancelled" {
		p.metrics.clientCancelled.Add(1)
	}
	p.logRequest(requestID, r, status, attempts, outcome, start)
	if capture != nil {
		var masked []byte
		if body != nil && exchange != nil {
			masked = body.data
		}
		capture.Finish(record.Timing(), masked)
	}
}

func (p *Proxy) forwardWithRetries(w http.ResponseWriter, incoming *http.Request, body *spooledBody, exchange *mask.Exchange, socketExchange *webSocketExchange, counter *mask.CreditMeter) (int, int, string) {
	if exchange != nil {
		defer exchange.Complete()
	}
	deadline := time.Time{}
	if p.cfg.MaxElapsed > 0 {
		deadline = time.Now().Add(p.cfg.MaxElapsed)
	}
	attemptsMade := 0
	maxAttempts := p.cfg.requestMaxAttempts(incoming)

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if incoming.Context().Err() != nil {
			return 0, attempt - 1, "client_cancelled"
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			break
		}
		attemptsMade = attempt
		p.metrics.attempts.Add(1)
		result := p.doAttempt(incoming, body, attempt, deadline)
		if exchange != nil {
			exchange.ObserveResponse(result.response, attempt)
		}
		if result.err != nil {
			if incoming.Context().Err() != nil {
				return 0, attempt, "client_cancelled"
			}
			if !p.canRetry(attempt, maxAttempts, deadline, p.retryDelay(attempt, 0)) {
				break
			}
			delay := p.retryDelay(attempt, 0)
			p.metrics.retries.Add(1)
			p.metrics.retryNetwork.Add(1)
			if err := sleepContext(incoming.Context(), delay); err != nil {
				if incoming.Context().Err() != nil {
					return 0, attempt, "client_cancelled"
				}
				break
			}
			continue
		}

		response := result.response
		if result.upgrade != nil {
			status, copyErr := p.forwardWebSocket(w, incoming, response, result.upgrade, attempt, socketExchange)
			result.release()
			if incoming.Context().Err() != nil {
				return status, attempt, "client_cancelled"
			}
			if copyErr != nil {
				return status, attempt, "response_stream_error"
			}
			return status, attempt, "response"
		}
		if (p.cfg.ModelRules != nil || p.cfg.ModelACL != nil) && incoming.Method == http.MethodGet && incoming.URL.Path == "/v1/models" && (response.StatusCode >= 200 && response.StatusCode < 300 || response.StatusCode == http.StatusNotModified) {
			policy, policyErr := p.cfg.authenticateACL(incoming)
			if policyErr != nil || !policy.unrestricted() && filterModelList(response, policy, p.cfg.MaxBodyBytes) != nil {
				result.release()
				sendJSONError(w, http.StatusBadGateway, "unable to filter upstream model list", attempt)
				return http.StatusBadGateway, attempt, "model_list_error"
			}
		}
		_, retryable := p.cfg.RetryStatuses[response.StatusCode]
		if response.StatusCode == http.StatusTooManyRequests {
			retryable = p.cfg.Retry429Enabled
		}
		streamError := false
		if !retryable && incoming.Method == http.MethodPost && incoming.URL.Path == "/v1/responses" && maxAttempts > 1 {
			streamError = retryableErrorStream(response, p.cfg.StreamRetryBufferBytes)
		}
		retry := retryable || streamError
		var delay time.Duration
		if retry {
			delay = p.retryDelay(attempt, parseRetryAfter(response.Header.Get("Retry-After")))
		}
		if !retry || !p.canRetry(attempt, maxAttempts, deadline, delay) {
			if response.StatusCode == http.StatusTooManyRequests {
				response.Body.Close()
				result.release()
				sendJSONError(w, http.StatusTooManyRequests, "", 0)
				if retry {
					return response.StatusCode, attempt, "retry_budget_exhausted"
				}
				return response.StatusCode, attempt, "upstream_rate_limited"
			}
			trackTokenUsage(incoming, response, counter)
			dst, completion := trackResponseCompletion(w, incoming, response)
			status, copyErr := forwardResponse(dst, response, attempt, exchange)
			result.release()
			if copyErr != nil {
				if incoming.Context().Err() == nil {
					return status, attempt, "response_stream_error"
				}
				if !completion.confirmed() {
					return status, attempt, "client_cancelled"
				}
			}
			if retry {
				return status, attempt, "retry_budget_exhausted"
			}
			return status, attempt, "response"
		}

		switch response.StatusCode {
		case http.StatusBadGateway:
			p.metrics.retry502.Add(1)
		case http.StatusServiceUnavailable:
			p.metrics.retry503.Add(1)
		case http.StatusGatewayTimeout:
			p.metrics.retry504.Add(1)
		}
		p.metrics.retries.Add(1)
		if streamError {
			result.release()
			_ = response.Body.Close()
		} else {
			drainResponse(response, p.cfg.MaxResponseDrainBytes)
			result.release()
		}
		if err := sleepContext(incoming.Context(), delay); err != nil {
			if incoming.Context().Err() != nil {
				return 0, attempt, "client_cancelled"
			}
			break
		}
	}

	if incoming.Context().Err() != nil {
		return 0, attemptsMade, "client_cancelled"
	}

	sendJSONError(w, http.StatusServiceUnavailable, "upstream unavailable after retry budget", attemptsMade)
	return http.StatusServiceUnavailable, attemptsMade, "retry_budget_exhausted"
}

func requestLogPath(r *http.Request) string {
	if r == nil || r.URL == nil {
		return "/"
	}
	path := r.URL.EscapedPath()
	if path == "" {
		return "/"
	}
	return path
}

func addRequestLogIdentity(entry map[string]any, r *http.Request) {
	peer := r.RemoteAddr
	if host, _, err := net.SplitHostPort(peer); err == nil {
		peer = host
	}
	entry["remote_ip"] = peer
	entry["forwarded"] = strings.Join(r.Header.Values("Forwarded"), ", ")
	entry["x_forwarded_for"] = strings.Join(r.Header.Values("X-Forwarded-For"), ", ")
	entry["x_real_ip"] = strings.Join(r.Header.Values("X-Real-IP"), ", ")
	key, err := requestAPIKey(r)
	if err != nil {
		key = ""
	}
	entry["api_key"] = maskAPIKey(key)
}

func maskAPIKey(key string) string {
	return mask.MaskedKey(key)
}

func (p *Proxy) logRequestBodyDebug(requestID string, r *http.Request, err error) {
	if !p.cfg.Debug {
		return
	}

	entry := map[string]any{
		"event":             "request_body_debug",
		"request_id":        requestID,
		"method":            r.Method,
		"path":              requestLogPath(r),
		"content_length":    r.ContentLength,
		"transfer_encoding": append([]string(nil), r.TransferEncoding...),
		"content_type":      r.Header.Get("Content-Type"),
		"content_encoding":  r.Header.Get("Content-Encoding"),
		"expect":            r.Header.Get("Expect"),
		"max_body_bytes":    p.cfg.MaxBodyBytes,
		"memory_body_bytes": p.cfg.MemoryBodyBytes,
		"body_dir":          p.cfg.BodyDir,
		"error":             err.Error(),
	}
	addRequestLogIdentity(entry, r)
	payload, _ := json.Marshal(entry)
	fmt.Println(string(payload))
}

func (p *Proxy) logRequest(requestID string, r *http.Request, status, attempts int, outcome string, start time.Time) {
	entry := map[string]any{
		"event":       "request",
		"request_id":  requestID,
		"method":      r.Method,
		"path":        requestLogPath(r),
		"status":      status,
		"attempts":    attempts,
		"outcome":     outcome,
		"duration_ms": time.Since(start).Milliseconds(),
	}
	if record := mask.RequestRecordFrom(r.Context()); record != nil {
		record.Finish(status, attempts, outcome)
		for key, value := range record.LogFields() {
			entry[key] = value
		}
	}
	addRequestLogIdentity(entry, r)
	payload, _ := json.Marshal(entry)
	fmt.Println(string(payload))
}

func newRequestID() string {
	var data [16]byte
	if _, err := cryptorand.Read(data[:]); err == nil {
		return hex.EncodeToString(data[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

func main() {
	version = buildVersion(version)
	if handled, err := runMaskCommand(); handled {
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		return
	}
	cfg, err := loadConfig()
	if err != nil {
		fmt.Fprintf(os.Stderr, "configuration error: %v\n", err)
		os.Exit(2)
	}
	proxy := newProxy(cfg)
	server := &http.Server{
		Addr:              cfg.ListenAddr,
		Handler:           proxy,
		ReadHeaderTimeout: defaultServerReadHeader,
		IdleTimeout:       defaultServerIdleTimeout,
		MaxHeaderBytes:    64 << 10,
	}

	go func() {
		fmt.Printf("cpa-guard %s listening on %s, upstream=%s, max_attempts=%d\n", version, cfg.ListenAddr, cfg.Upstream.Redacted(), cfg.MaxAttempts)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintf(os.Stderr, "server error: %v\n", err)
			os.Exit(1)
		}
	}()

	shutdown := make(chan os.Signal, 1)

	signal.Notify(shutdown, os.Interrupt, syscall.SIGTERM)
	<-shutdown
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = server.Shutdown(ctx)
	proxy.archive.Close()
	proxy.cfg.KeyControls.Close()
}
