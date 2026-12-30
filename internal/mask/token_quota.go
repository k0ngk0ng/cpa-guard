package mask

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

const maxTokenQuota = 1<<53 - 1

type TokenCounter struct {
	path   string
	writer sync.Mutex
	used   atomic.Int64
	failed atomic.Bool
}

func (control *KeyControls) loadCounter(id string, required bool) (*TokenCounter, error) {
	path := filepath.Join(control.path+".usage", id)
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) && !required {
		return nil, nil
	}
	if err != nil {
		return nil, errors.New("cannot read guard token usage")
	}
	used, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil || used < 0 || used > maxTokenQuota {
		return nil, errors.New("invalid guard token usage")
	}
	counter := &TokenCounter{path: path}
	counter.used.Store(used)
	return counter, nil
}

func (counter *TokenCounter) persist(tokens int64) error {
	counter.writer.Lock()
	defer counter.writer.Unlock()
	used := counter.used.Load()
	used += min(tokens, maxTokenQuota-used)
	counter.used.Store(used)
	err := saveKeyFile(counter.path, []byte(strconv.FormatInt(used, 10)+"\n"))
	counter.failed.Store(err != nil)
	return err
}

func (counter *TokenCounter) Charge(tokens int64, record *RequestRecord) {
	if tokens <= 0 {
		return
	}
	if err := counter.persist(tokens); err != nil {
		log.Print("cannot persist guard token usage, check key state storage and save the affected key again")
	}
	record.mu.Lock()
	record.entry.TokensCharged += tokens
	record.mu.Unlock()
}

func (control *KeyControls) Counter(id string) *TokenCounter {
	control.mu.Lock()
	defer control.mu.Unlock()
	rule := control.rules[id]
	if rule.TokenQuota == 0 {
		return nil
	}
	return rule.counter
}
