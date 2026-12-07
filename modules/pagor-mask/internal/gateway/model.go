package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/k0ngk0ng/cpa-guard/modules/pagor-mask/internal/guard"
)

type ModelConfig struct {
	Directory string   `json:"directory"`
	MinScore  *float64 `json:"min_score,omitempty"`
}

type localModel struct {
	dir   string
	turn  chan struct{}
	net   *guard.Model
	cache map[[32]byte][]guard.Span
}

var modelUnavailable = errors.New("local privacy model unavailable; nothing was sent")
var modelKinds = map[string]string{"private_person": "PERSON", "private_address": "ADDRESS", "email": "EMAIL", "phone": "PHONE", "account": "ACCOUNT", "payment_card": "BANK_CARD", "common_secret": "SECRET"}

const modelBudget = 30 * time.Second

func newLocalModel(dir string) *localModel {
	return &localModel{dir: dir, turn: make(chan struct{}, 1), cache: map[[32]byte][]guard.Span{}}
}

func (m *localModel) find(ctx context.Context, text string) (hits []guard.Span, err error) {
	select {
	case m.turn <- struct{}{}:
	case <-ctx.Done():
		return nil, modelUnavailable
	}
	defer func() {
		<-m.turn
		if recover() != nil {
			hits = nil
			err = modelUnavailable
		}
	}()
	if ctx.Err() != nil {
		return nil, modelUnavailable
	}
	if m.net == nil {
		model, e := guard.Open(m.dir)
		if e != nil {
			return nil, modelUnavailable
		}
		m.net = model
	}
	if text == "" {
		return nil, nil
	}
	if len(text) > 256<<10 {
		return nil, modelUnavailable
	}
	key := sha256.Sum256([]byte(text))
	if hits, ok := m.cache[key]; ok {
		return hits, nil
	}
	hits, err = m.net.Find(ctx, text)
	if err != nil || ctx.Err() != nil {
		return nil, modelUnavailable
	}
	if len(hits) <= 64 {
		if len(m.cache) >= 512 {
			clear(m.cache)
		}
		m.cache[key] = hits
	}
	return hits, nil
}

func (x *pass) detect(text string) ([]guard.Span, error) {
	if x.modelContext == nil || strings.TrimSpace(text) == "" {
		return nil, nil
	}
	return x.policy.model.find(x.modelContext, text)
}
