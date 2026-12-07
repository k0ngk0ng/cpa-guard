package mask

import (
	"container/list"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"sync"
	"time"
)

const maxClientVaults = 256
const clientVaultTTL = time.Hour

type clientVault struct {
	key   [32]byte
	vault *vault
	at    time.Time
}

type vaultRegistry struct {
	mu      sync.Mutex
	seed    []byte
	entries map[[32]byte]*list.Element
	order   list.List
}

func newVaultRegistry(seed []byte) *vaultRegistry {
	return &vaultRegistry{seed: append([]byte(nil), seed...), entries: map[[32]byte]*list.Element{}}
}

func (r *vaultRegistry) remove(e *list.Element) {
	delete(r.entries, e.Value.(clientVault).key)
	r.order.Remove(e)
}

func (r *vaultRegistry) get(credential string) *vault {
	h := hmac.New(sha256.New, r.seed)
	h.Write([]byte("client\x00"))
	h.Write([]byte(credential))
	var key [32]byte
	copy(key[:], h.Sum(nil))
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	cut := now.Add(-clientVaultTTL)
	for e := r.order.Front(); e != nil && e.Value.(clientVault).at.Before(cut); e = r.order.Front() {
		r.remove(e)
	}
	if e := r.entries[key]; e != nil {
		v := e.Value.(clientVault)
		v.at = now
		e.Value = v
		r.order.MoveToBack(e)
		return v.vault
	}
	if r.order.Len() >= maxClientVaults {
		r.remove(r.order.Front())
	}
	v := newVault(r.seed, hex.EncodeToString(key[:16]))
	r.entries[key] = r.order.PushBack(clientVault{key: key, vault: v, at: now})
	return v
}
