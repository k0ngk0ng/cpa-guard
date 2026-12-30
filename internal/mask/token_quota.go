package mask

import (
	"database/sql"
	"errors"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

const maxTokenQuota = 1<<53 - 1

var errInvalidQuota = errors.New("Token 月额度与本期追加额度之和超出范围")
var errTokenStorage = errors.New("无法保存 Token 用量，请检查存储后重试")

type tokenBalance struct {
	used, topUp int64
	day         int
	next        time.Time
	failed      bool
}

type TokenCounter struct {
	db      *sql.DB
	id      string
	writer  sync.Mutex
	current atomic.Pointer[tokenBalance]
	removed bool
}

func nextReset(now time.Time, day int) time.Time {
	year, month, _ := now.Date()
	for {
		last := time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
		target := min(day, last)
		start := time.Date(year, month, target, 0, 0, 0, 0, now.Location())
		if start.Day() < target || target == 1 && start.Day() > 1 {
			_, start = start.ZoneBounds()
		}
		if now.Before(start) {
			return start
		}
		month++
	}
}

func (counter *TokenCounter) balance(now time.Time) tokenBalance {
	b := *counter.current.Load()
	if !now.Before(b.next) {
		b.used, b.topUp = 0, 0
		b.next = nextReset(now.In(b.next.Location()), b.day)
	}
	return b
}

func (counter *TokenCounter) persist(b tokenBalance, now time.Time) error {
	result, err := counter.db.Exec("UPDATE token_usage SET used=?, top_up=?, updated_at=? WHERE key_id=?", b.used, b.topUp, now.Unix(), counter.id)
	if err != nil {
		return errTokenStorage
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errTokenStorage
	}
	return nil
}

func (counter *TokenCounter) topUp(amount, quota int64) error {
	counter.writer.Lock()
	defer counter.writer.Unlock()
	now := time.Now()
	b := counter.balance(now)
	if amount > maxTokenQuota-quota-b.topUp {
		return errInvalidQuota
	}
	b.topUp += amount
	if err := counter.persist(b, now); err != nil {
		return err
	}
	b.failed = false
	counter.current.Store(&b)
	return nil
}

func (counter *TokenCounter) Charge(tokens int64, record *RequestRecord) {
	if tokens <= 0 {
		return
	}
	counter.writer.Lock()
	defer counter.writer.Unlock()
	if counter.removed {
		return
	}
	now := time.Now()
	b := counter.balance(now)
	b.used += min(tokens, maxTokenQuota-b.used)
	b.failed = counter.persist(b, now) != nil
	counter.current.Store(&b)
	if b.failed {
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
