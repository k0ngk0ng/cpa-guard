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
	path       string
	mu         sync.Mutex
	active     *processor
	checked    [32]byte
	unreadable bool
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
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	raw, err := configBytes(path)
	if err != nil {
		return nil, err
	}
	g, err := buildConfig(raw, filepath.Dir(path), nil)
	if err != nil {
		return nil, err
	}
	return &Service{path: path, active: g, checked: sha256.Sum256(raw)}, nil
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
	next, err := buildConfig(raw, filepath.Dir(s.path), s.active)
	s.checked = sum
	if err != nil {
		log.Printf("configuration update rejected: %v", err)
		return s.active
	}
	s.active = next
	log.Print("configuration updated")
	return next
}

func (s *Service) Dashboard(w http.ResponseWriter, r *http.Request) { s.current().dashboard(w, r) }
