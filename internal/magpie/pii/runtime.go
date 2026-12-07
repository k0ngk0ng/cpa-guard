package pii

import (
	"context"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
	"github.com/k0ngk0ng/cpa-guard/internal/mask/guard"
)

type Finder struct{ backend *backend }

func New(directory string, classify func([]string) ([][]redact.Found, error), heldBack func() error) *Finder {
	_ = os.MkdirAll(directory, 0700)
	b := &backend{turn: make(chan struct{}, guard.Cores()), waiting: new(atomic.Int32), cache: newLRU(20000), disk: new(diskState), path: func() string { return filepath.Join(directory, "found-"+guard.Revision[:12]+".bin") }, classify: classify, heldBack: heldBack, chunk: guardChunk}
	return &Finder{backend: b}
}
func (f *Finder) Find(ctx context.Context, texts []string) ([][]redact.Found, error) {
	return f.backend.find(ctx, texts)
}
func (f *Finder) Flush() error { return f.backend.saveCache() }
