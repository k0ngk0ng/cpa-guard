package mask

import (
	"database/sql"
	"errors"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

var errInvalidQuota = errors.New("Credit 额度与本期追加额度之和超出范围")
var errTokenStorage = errors.New("无法保存 Credit 用量，请检查存储后重试")

const quotaWeek = 7 * 24 * time.Hour

type tokenBalance struct {
	used, weeklyUsed            creditAmount
	topUp, weeklyTopUp          creditAmount
	day                         int
	next, weekStart, weeklyNext time.Time
	failed                      bool
}

type TokenCounter struct {
	db      *sql.DB
	id      string
	writer  sync.Mutex
	current atomic.Pointer[tokenBalance]
	removed bool
}

type QuotaReset struct {
	Weekly, Monthly time.Time
}

func (reset *QuotaReset) AvailableAt() time.Time {
	if reset.Weekly.After(reset.Monthly) {
		return reset.Weekly
	}
	return reset.Monthly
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
	if !b.weeklyNext.IsZero() && !now.Before(b.weeklyNext) {
		b.weeklyUsed, b.weeklyTopUp = 0, 0
		b.weeklyNext = now.In(b.weekStart.Location()).Add(quotaWeek - now.Sub(b.weekStart)%quotaWeek)
	}
	return b
}

func (counter *TokenCounter) persist(b tokenBalance, now time.Time) error {
	var start, next int64
	if !b.weekStart.IsZero() {
		start = b.weekStart.UnixNano()
		next = b.weeklyNext.UnixNano()
	}
	result, err := counter.db.Exec(`UPDATE token_usage SET used=?, top_up=?, updated_at=?,
		weekly_used=?, weekly_top_up=?, week_start_ns=?,weekly_next_ns=? WHERE key_id=?`,
		b.used, b.topUp, now.Unix(), b.weeklyUsed, b.weeklyTopUp, start, next, counter.id)
	if err != nil {
		return errTokenStorage
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return errTokenStorage
	}
	return nil
}

func (counter *TokenCounter) topUp(amount, quota creditAmount, weekly bool) error {
	counter.writer.Lock()
	defer counter.writer.Unlock()
	now := time.Now()
	b := counter.balance(now)
	added := &b.topUp
	if weekly {
		added = &b.weeklyTopUp
	}
	if amount > maxTokenQuota-quota-*added {
		return errInvalidQuota
	}
	*added += amount
	if err := counter.persist(b, now); err != nil {
		return err
	}
	b.failed = false
	counter.current.Store(&b)
	return nil
}

func (counter *TokenCounter) startWeek() error {
	if !counter.current.Load().weekStart.IsZero() {
		return nil
	}
	counter.writer.Lock()
	defer counter.writer.Unlock()
	now := time.Now()
	b := counter.balance(now)
	if !b.weekStart.IsZero() || counter.removed {
		return nil
	}
	b.weekStart = now.In(b.next.Location())
	b.weeklyNext = b.weekStart.Add(quotaWeek)
	if err := counter.persist(b, now); err != nil {
		return err
	}
	counter.current.Store(&b)
	return nil
}

type CreditMeter struct {
	counter         *TokenCounter
	monthly, weekly bool
	model           string
	rates           map[string]creditAmount
}

func (meter *CreditMeter) SetModel(r *http.Request, model string) {
	if path := routeFor(r).model; path != "" {
		model = path
	}
	meter.model = model
}

func (control *KeyControls) Meter(id string) (*CreditMeter, *KeyLimit) {
	control.mu.Lock()
	limit := control.accessLimit(id)
	rule := control.rules[id]
	rates := control.plans[rule.PlanID].Rates
	control.mu.Unlock()
	if limit != nil || !rule.metered() {
		return nil, limit
	}
	if rule.WeeklyTokenQuota > 0 {
		if err := rule.counter.startWeek(); err != nil {
			return nil, &KeyLimit{Status: 503, Message: "service unavailable", Outcome: "key_usage_error", AdminReason: err.Error()}
		}
	}
	return &CreditMeter{counter: rule.counter, monthly: rule.TokenQuota > 0, weekly: rule.WeeklyTokenQuota > 0, rates: rates}, nil
}

func (meter *CreditMeter) Charge(tokens int64, model string, record *RequestRecord) {
	if tokens <= 0 {
		return
	}
	rate := creditRate(meter.rates, meter.model, model)
	cost := creditAmount(maxTokenQuota)
	if tokens <= maxTokenQuota/rate {
		cost = creditAmount(tokens * rate)
	}
	counter := meter.counter
	counter.writer.Lock()
	defer counter.writer.Unlock()
	if counter.removed {
		return
	}
	now := time.Now()
	b := counter.balance(now)
	if meter.monthly {
		b.used += min(cost, maxTokenQuota-b.used)
	}
	if meter.weekly {
		b.weeklyUsed += min(cost, maxTokenQuota-b.weeklyUsed)
	}
	b.failed = counter.persist(b, now) != nil
	counter.current.Store(&b)
	if b.failed {
		log.Print("cannot persist guard token usage, check key state storage and save the affected key again")
	}
	record.mu.Lock()
	record.entry.TokensCharged += min(tokens, maxTokenQuota-record.entry.TokensCharged)
	record.entry.CreditsCharged += min(cost, maxTokenQuota-record.entry.CreditsCharged)
	record.mu.Unlock()
}
