package mask

import (
	"crypto/sha256"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
)

type Service struct {
	path          string
	mu            sync.Mutex
	active        *processor
	checked       [32]byte
	unreadable    bool
	decode        func([]byte) (Config, error)
	dashboardOnly bool
}

func configBytes(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return bounded(f, 1<<20)
}

func Load(path string) (*Service, error) {
	return load(path, nil, false)
}

func LoadWith(path string, decode func([]byte) (Config, error)) (*Service, error) {
	return load(path, decode, false)
}

func load(path string, decode func([]byte) (Config, error), dashboardOnly bool) (*Service, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := configBytes(path)
	if err != nil {
		return nil, err
	}
	s := &Service{path: path, decode: decode, dashboardOnly: dashboardOnly}
	g, err := s.build(raw, nil)
	if err != nil {
		return nil, err
	}
	s.active, s.checked = g, sha256.Sum256(raw)
	return s, nil
}

func (s *Service) build(raw []byte, previous *processor) (*processor, error) {
	if s.decode == nil {
		return buildConfig(raw, filepath.Dir(s.path), previous)
	}
	c, err := s.decode(raw)
	if err != nil {
		return nil, err
	}
	if s.dashboardOnly {
		return buildDashboard(c, previous)
	}
	return buildSettings(c, filepath.Dir(s.path), previous)
}

func (s *Service) current() *processor {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, err := configBytes(s.path)
	if err != nil {
		if !s.unreadable {
			log.Print("cannot read configuration; keeping last applied configuration")
		}
		s.unreadable = true
		return s.active
	}
	s.unreadable = false
	sum := sha256.Sum256(raw)
	if sum == s.checked {
		return s.active
	}
	next, err := s.build(raw, s.active)
	s.checked = sum
	if err != nil {
		log.Printf("configuration update rejected: %v", err)
		return s.active
	}
	s.active = next
	log.Print("configuration updated")
	return next
}

func (s *Service) Dashboard(w http.ResponseWriter, r *http.Request, version string) {
	s.current().dashboard(w, r, version)
}

func (s *Service) BindJournal(journal *Journal) {
	s.mu.Lock()
	s.active.audit.journal = journal
	s.mu.Unlock()
}

type Request struct{ processor *processor }

func (s *Service) ForKey(key string) *Request {
	g := s.current()
	if !g.maskingEnabled {
		return nil
	}
	if g.allowKeys != nil && !g.allowKeys["*"] && !g.allowKeys[key] {
		return nil
	}
	return &Request{processor: g}
}

func (r *Request) Prepare(w http.ResponseWriter, request *http.Request, maxBodyBytes int64) ([]byte, *Exchange, int) {
	return r.processor.prepare(w, request, maxBodyBytes)
}

func LoadDashboardWith(path string, decode func([]byte) (Config, error)) (*Service, error) {
	return load(path, decode, true)
}

func (r *Request) RecordBypass(request *http.Request, reason string) {
	g := r.processor
	e := auditEntry{Protocol: routeFor(request).proto}
	if record := RequestRecordFrom(request.Context()); record != nil {
		record.mu.Lock()
		record.entry.Bypass = reason
		e.RequestID = record.entry.RequestID
		record.mu.Unlock()
	}
	g.audit.record(e, "passthrough", reason, 0, nil)
}
