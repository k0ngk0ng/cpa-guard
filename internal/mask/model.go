package mask

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/pii"
	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
	"github.com/k0ngk0ng/cpa-guard/internal/mask/guard"
)

type ModelConfig struct {
	Directory      string   `json:"directory" toml:"directory"`
	MinScore       *float64 `json:"min_score,omitempty" toml:"min_score"`
	Mode           string   `json:"mode,omitempty" toml:"mode"`
	WaitMS         *int     `json:"wait_ms,omitempty" toml:"wait_ms"`
	CacheDirectory string   `json:"cache_directory,omitempty" toml:"cache_directory"`
}

type localModel struct {
	dir       string
	cacheDir  string
	finder    *pii.Finder
	loadMu    sync.Mutex
	mu        sync.Mutex
	net       *guard.Model
	lastError error
	retryAt   time.Time
	failures  int
	idle      *time.Timer
	behind    atomic.Int64
}

var modelUnavailable = errors.New("local privacy model unavailable; nothing was sent")

func newLocalModel(dir, cacheDir string) *localModel {
	m := &localModel{dir: dir, cacheDir: cacheDir}
	m.finder = pii.New(cacheDir, m.classify, m.heldBack)
	return m
}

func (m *localModel) heldBack() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastError != nil && time.Now().Before(m.retryAt) {
		return m.lastError
	}
	return nil
}

func (m *localModel) classify(texts []string) (out [][]redact.Found, err error) {
	defer func() {
		if recover() != nil {
			out = nil
			err = modelUnavailable
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if errors.Is(err, os.ErrNotExist) {
			m.failures = 0
			m.lastError = nil
			m.retryAt = time.Time{}
		} else if err != nil {
			m.failures++
			delay := 30 * time.Second
			for i := 1; i < m.failures && delay < 10*time.Minute; i++ {
				delay *= 2
			}
			delay = min(delay, 10*time.Minute)
			m.lastError = modelUnavailable
			m.retryAt = time.Now().Add(delay)
		} else {
			m.failures = 0
			m.lastError = nil
			m.retryAt = time.Time{}
		}
	}()
	var network *guard.Model
	func() {
		m.loadMu.Lock()
		defer m.loadMu.Unlock()
		if m.net == nil {
			m.net, err = guard.Open(m.dir)
		}
		network = m.net
	}()
	if err != nil {
		return nil, err
	}
	labels := map[string]string{"phone": "private_phone", "email": "private_email", "account": "account_number", "payment_card": "account_number", "common_secret": "secret", "url": "private_url"}
	out = make([][]redact.Found, len(texts))
	for i, text := range texts {
		for _, span := range network.FindText(text) {
			label := span.Label
			if replacement := labels[label]; replacement != "" {
				label = replacement
			}
			out[i] = append(out[i], redact.Found{Start: span.Start, End: span.End, Label: label, Score: float64(float32(span.Score))})
		}
	}
	m.loadMu.Lock()
	if m.net == network {
		if m.idle != nil {
			m.idle.Stop()
		}
		m.idle = time.AfterFunc(10*time.Minute, func() { m.loadMu.Lock(); m.net = nil; m.loadMu.Unlock() })
	}
	m.loadMu.Unlock()
	return out, nil
}

func (m *localModel) lookup(ctx context.Context, texts []string) ([][]redact.Found, error) {
	type response struct {
		found [][]redact.Found
		err   error
	}
	done := make(chan response, 1)
	go func() {
		defer func() {
			if recover() != nil {
				done <- response{err: modelUnavailable}
			}
		}()
		found, err := m.finder.Find(ctx, texts)
		done <- response{found, err}
	}()
	select {
	case result := <-done:
		return result.found, result.err
	case <-ctx.Done():
	}
	timer := time.NewTimer(100 * time.Millisecond)
	defer timer.Stop()
	select {
	case result := <-done:
		return result.found, result.err
	case <-timer.C:
		return nil, &pii.Partial{Missing: len(texts), Of: len(texts), Err: ctx.Err()}
	}
}

func (m *localModel) read(ctx context.Context, texts []string, mode string, wait time.Duration, minScore float64) (map[string][]redact.Found, string, error) {
	m.loadMu.Lock()
	loaded := m.net != nil
	m.loadMu.Unlock()
	if !loaded && !guard.Installed(m.dir) {
		if mode == "strict" {
			return nil, "unavailable", modelUnavailable
		}
		return nil, "unavailable", nil
	}
	if mode == "auto" {
		ctx = pii.Bounded(ctx)
	}
	if mode == "strict" {
		if t := m.behind.Load(); t != 0 && time.Since(time.Unix(0, t)) < time.Minute {
			wait = min(wait, 2*time.Second)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	got, err := m.lookup(ctx, texts)
	state := "complete"
	var partial *pii.Partial
	switch {
	case errors.As(err, &partial):
		state = "partial"
		if mode == "strict" && partial.Missing > 0 && errors.Is(partial.Err, context.DeadlineExceeded) {
			m.behind.Store(time.Now().UnixNano())
		}
	case err != nil:
		if mode == "strict" {
			return nil, "unavailable", modelUnavailable
		}
		return map[string][]redact.Found{}, "unavailable", nil
	default:
		m.behind.Store(0)
	}
	out := map[string][]redact.Found{}
	for i, text := range texts {
		if i >= len(got) {
			break
		}
		for _, found := range got[i] {
			if found.Score >= minScore {
				out[text] = append(out[text], found)
			}
		}
	}
	return out, state, nil
}

func modelCacheDirectory(configDir, modelDir, configured string) string {
	if configured == "" {
		return filepath.Join(modelDir, "cache")
	}
	if filepath.IsAbs(configured) {
		return configured
	}
	return filepath.Join(configDir, configured)
}
