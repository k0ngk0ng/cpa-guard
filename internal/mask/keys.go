package mask

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

type KeyRule struct {
	MaskedKey        string       `json:"maskedKey" toml:"masked_key"`
	Label            string       `json:"label" toml:"label"`
	Enabled          bool         `json:"enabled" toml:"enabled"`
	Locked           bool         `json:"locked" toml:"locked,omitempty"`
	RPM              int          `json:"rpm" toml:"rpm"`
	Concurrency      int          `json:"concurrency" toml:"concurrency"`
	TokenQuota       creditAmount `json:"tokenQuota" toml:"token_quota,omitzero"`
	WeeklyTokenQuota creditAmount `json:"weeklyTokenQuota" toml:"weekly_token_quota,omitzero"`
	PlanID           string       `json:"planId" toml:"plan_id,omitempty"`
	TokenResetDay    int          `json:"tokenResetDay" toml:"token_reset_day,omitzero"`
	counter          *TokenCounter
}

type keyBucket struct {
	second int64
	count  int
}
type keyRuntime struct {
	active  int
	buckets [60]keyBucket
}
type KeyControls struct {
	zone   *time.Location
	db     *sql.DB
	known  map[string]string
	mu     sync.Mutex
	writer sync.Mutex
	path   string
	csrf   string
	rules  map[string]KeyRule
	plans  map[string]quotaPlan
	states map[string]*keyRuntime
}

type keyState struct {
	Plans      map[string]quotaPlan `toml:"plans,omitempty"`
	UsageStore string               `toml:"usage_store,omitempty"`
	Keys       map[string]KeyRule   `toml:"keys"`
}

type KeyLimit struct {
	Reset                         *QuotaReset
	Status                        int
	Message, Outcome, AdminReason string
}
type keyView struct {
	ID string `json:"id"`
	KeyRule
	Active                int           `json:"active"`
	TokensUsed            creditAmount  `json:"tokensUsed"`
	TokenTopUp            creditAmount  `json:"tokenTopUp"`
	TokenLimit            creditAmount  `json:"tokenLimit"`
	NextResetAt           *time.Time    `json:"nextResetAt,omitempty"`
	TokensRemaining       *creditAmount `json:"tokensRemaining"`
	WeeklyTokensUsed      creditAmount  `json:"weeklyTokensUsed"`
	WeeklyTokensRemaining *creditAmount `json:"weeklyTokensRemaining"`
	WeeklyNextResetAt     *time.Time    `json:"weeklyNextResetAt,omitempty"`
	WeeklyTokenLimit      creditAmount  `json:"weeklyTokenLimit"`
	WeeklyTokenTopUp      creditAmount  `json:"weeklyTokenTopUp"`
	UsageError            bool          `json:"usageError,omitempty"`
}

func KeyID(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

func MaskedKey(key string) string {
	if key == "" {
		return ""
	}
	chars := []rune(key)
	if len(chars) <= 8 {
		return "****"
	}
	return string(chars[:4]) + "****" + string(chars[len(chars)-4:])
}

func validNewKey(key string) bool {
	return key != "" && key != "*" && !strings.Contains(key, "****") && !strings.ContainsFunc(key, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	})
}

func LoadKeyControls(path string, zone *time.Location, readonly bool) (*KeyControls, error) {
	if zone == nil {
		zone = defaultZone
	}
	control := &KeyControls{zone: zone, known: make(map[string]string), path: path, csrf: rand.Text(), rules: make(map[string]KeyRule), states: make(map[string]*keyRuntime)}
	if path == "" {
		return control, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		if _, dbErr := os.Lstat(path + ".usage.sqlite"); !os.IsNotExist(dbErr) {
			return nil, errors.New("guard token database exists without its key state")
		}
		return control, nil
	}
	if err != nil || len(raw) > 1<<20 {
		return nil, errors.New("cannot read guard key state")
	}
	var stored keyState
	metadata, err := toml.Decode(string(raw), &stored)
	if err != nil || len(metadata.Undecoded()) != 0 || len(stored.Keys) > 1000 ||
		stored.UsageStore != "" && stored.UsageStore != "sqlite" {
		return nil, errors.New("invalid guard key state")
	}
	control.plans = stored.Plans
	for id, plan := range control.plans {
		plan.ID = id
		if !plan.valid() {
			return nil, errors.New("invalid Guard credit rule")
		}
		control.plans[id] = plan
	}
	for id, rule := range stored.Keys {
		if !metadata.IsDefined("keys", id, "token_reset_day") {
			rule.TokenResetDay = 1
		}
		if rule.PlanID != "" {
			plan, ok := control.plans[rule.PlanID]
			if !ok {
				return nil, errors.New("missing Guard credit rule")
			}
			plan.apply(&rule)
		}
		if !validKeyRule(id, rule) {
			return nil, errors.New("invalid guard key state")
		}
		control.rules[id] = rule
	}
	if err := control.loadUsage(readonly, stored.UsageStore == "sqlite"); err != nil {
		control.Close()
		return nil, fmt.Errorf("cannot load token quotas: %w", err)
	}
	if readonly {
		control.Close()
	} else if control.db != nil && stored.UsageStore == "" {
		if err := control.writeRules(control.rules); err != nil {
			control.Close()
			return nil, err
		}
	}
	return control, nil
}

func validKeyRule(id string, rule KeyRule) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 32 && id == strings.ToLower(id) &&
		rule.RPM >= 0 && rule.RPM <= 1000000 && rule.Concurrency >= 0 && rule.Concurrency <= 100000 &&
		rule.TokenQuota >= 0 &&
		rule.WeeklyTokenQuota >= 0 &&
		rule.TokenResetDay >= 1 && rule.TokenResetDay <= 31 &&
		utf8.RuneCountInString(rule.Label) <= 64 && len(rule.Label) <= 256 && !strings.ContainsAny(rule.Label, "\r\n\x00")
}

func (control *KeyControls) accessLimit(id string) *KeyLimit {
	rule, configured := control.rules[id]
	switch {
	case !configured:
		return nil
	case rule.Locked:
		return &KeyLimit{Status: http.StatusTooManyRequests, Outcome: "key_locked", AdminReason: "此 Key 已锁定，请在「Key 管理」中将状态改为「启用」。"}
	case !rule.Enabled:
		return &KeyLimit{Status: http.StatusForbidden, Message: "API key disabled by guard", Outcome: "key_disabled"}
	case !rule.metered():
		return nil
	}
	balance := rule.counter.balance(time.Now())
	if balance.failed {
		return &KeyLimit{Status: http.StatusServiceUnavailable, Message: "service unavailable", Outcome: "key_usage_error", AdminReason: "用量保存失败，请检查存储并重新保存此 Key 的设置。"}
	}
	var reset QuotaReset
	if rule.TokenQuota > 0 && balance.used >= rule.TokenQuota+balance.topUp {
		reset.Monthly = balance.next
	}
	if rule.WeeklyTokenQuota > 0 && balance.weeklyUsed >= rule.WeeklyTokenQuota+balance.weeklyTopUp {
		reset.Weekly = balance.weeklyNext
	}
	if !reset.AvailableAt().IsZero() {
		return &KeyLimit{Status: http.StatusTooManyRequests, Outcome: "key_quota_exhausted", Reset: &reset, AdminReason: "Credit 额度耗尽，预计可用时间为 " + reset.AvailableAt().Format(time.RFC3339) + "。"}
	}
	return nil
}

func (control *KeyControls) CheckAccess(id string) *KeyLimit {
	if id == "" {
		return nil
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	return control.accessLimit(id)
}

func (control *KeyControls) Acquire(key string, countConcurrency bool) (func(), *KeyLimit) {
	if key == "" {
		return func() {}, nil
	}
	id := KeyID(key)
	now := time.Now().Unix()
	control.mu.Lock()
	if limit := control.accessLimit(id); limit != nil {
		control.mu.Unlock()
		return nil, limit
	}
	rule := control.rules[id]
	state := control.states[id]
	if state == nil && (countConcurrency || rule.RPM > 0) {
		state = &keyRuntime{}
		control.states[id] = state
	}
	if countConcurrency && rule.Concurrency > 0 && state.active >= rule.Concurrency {
		control.mu.Unlock()
		return nil, &KeyLimit{Status: 429, Outcome: "key_concurrency_limited", AdminReason: "此 Key 已达到并发上限。"}
	}
	if rule.RPM > 0 {
		used := 0
		for _, bucket := range state.buckets {
			if bucket.count > 0 && bucket.second > now-60 {
				used += bucket.count
			}
		}
		if used >= rule.RPM {
			control.mu.Unlock()
			return nil, &KeyLimit{Status: 429, Outcome: "key_rate_limited", AdminReason: "此 Key 已达到每分钟请求上限。"}
		}
		bucket := &state.buckets[now%60]
		if bucket.second != now {
			*bucket = keyBucket{second: now}
		}
		bucket.count++
	}
	if !countConcurrency {
		control.mu.Unlock()
		return func() {}, nil
	}
	state.active++
	control.mu.Unlock()
	var once sync.Once
	release := func() {
		once.Do(func() {
			control.mu.Lock()
			state.active--
			if state.active == 0 && control.rules[id].RPM == 0 {
				delete(control.states, id)
			}
			control.mu.Unlock()
		})
	}
	return release, nil
}

func (control *KeyControls) writeRules(rules map[string]KeyRule) error {
	return control.writePolicies(rules, control.plans)
}

func (control *KeyControls) writePolicies(rules map[string]KeyRule, plans map[string]quotaPlan) error {
	var output bytes.Buffer
	stored := keyState{Keys: maps.Clone(rules), Plans: plans}
	if control.db != nil {
		stored.UsageStore = "sqlite"
	}
	for id, rule := range stored.Keys {
		if rule.PlanID != "" {
			rule.TokenQuota, rule.WeeklyTokenQuota, rule.TokenResetDay = 0, 0, 0
			stored.Keys[id] = rule
		} else if rule.TokenResetDay == 1 {
			rule.TokenResetDay = 0
			stored.Keys[id] = rule
		}
	}
	if toml.NewEncoder(&output).Encode(stored) != nil {
		return errors.New("cannot encode key settings")
	}
	if output.Len() > 1<<20 {
		return errors.New("Key 配置超过 1 MiB，无法保存。")
	}
	return saveKeyFile(control.path, output.Bytes())
}

func (control *KeyControls) save(id string, rule KeyRule) error {
	if control.path == "" {
		return errors.New("key state path is unavailable")
	}
	next := maps.Clone(control.rules)
	_, exists := next[id]
	if !exists && len(next) >= 1000 {
		return errors.New("too many key policies")
	}
	next[id] = rule
	return control.savePolicies(next, control.plans, []string{id})
}

func (control *KeyControls) savePolicies(next map[string]KeyRule, plans map[string]quotaPlan, ids []string) error {
	updates := make(map[*TokenCounter]*tokenBalance)
	for _, id := range ids {
		rule := next[id]
		if rule.counter == nil && rule.metered() {
			counter, err := control.newCounter(id, rule.TokenResetDay)
			if err != nil {
				return err
			}
			rule.counter = counter
		} else if c := rule.counter; c != nil {
			c.writer.Lock()
			defer c.writer.Unlock()
			now := time.Now().In(control.zone)
			b := c.balance(now)
			if b.topUp > maxTokenQuota-rule.TokenQuota || b.weeklyTopUp > maxTokenQuota-rule.WeeklyTokenQuota {
				return errInvalidQuota
			}
			if b.failed || b.day != rule.TokenResetDay {
				if err := c.persist(b, now); err != nil {
					return err
				}
				b.failed = false
				b.day = rule.TokenResetDay
				b.next = nextReset(now, b.day)
				updates[c] = &b
			}
		}
		next[id] = rule
	}
	if err := control.writePolicies(next, plans); err != nil {
		return err
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	for counter, b := range updates {
		counter.current.Store(b)
	}
	for _, id := range ids {
		if control.rules[id].RPM != next[id].RPM {
			if state := control.states[id]; state != nil {
				state.buckets = [60]keyBucket{}
			}
		}
	}
	control.rules, control.plans = next, plans
	return nil
}

func (control *KeyControls) remove(id string, journal *Journal) error {
	rule, configured := control.rules[id]
	if configured {
		next := maps.Clone(control.rules)
		delete(next, id)
		var tx *sql.Tx
		if c := rule.counter; c != nil {
			c.writer.Lock()
			defer c.writer.Unlock()
			var err error
			tx, err = c.db.Begin()
			if err != nil {
				return errTokenStorage
			}
			defer tx.Rollback()
			if _, err = tx.Exec("DELETE FROM token_usage WHERE key_id=?", id); err != nil {
				return errTokenStorage
			}
		}
		if err := control.writeRules(next); err != nil {
			return err
		}
		if tx != nil {
			if err := tx.Commit(); err != nil {
				return errors.Join(errTokenStorage, control.writeRules(control.rules))
			}
			rule.counter.removed = true
		}
		control.mu.Lock()
		control.rules = next
		if state := control.states[id]; state != nil {
			state.buckets = [60]keyBucket{}
			if state.active == 0 {
				delete(control.states, id)
			}
		}
		control.mu.Unlock()
	}
	control.mu.Lock()
	delete(control.known, id)
	control.mu.Unlock()
	if journal != nil {
		journal.forgetKey(id)
	}
	return nil
}

func saveKeyFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	if os.MkdirAll(dir, 0700) != nil {
		return errors.New("cannot create guard state directory")
	}
	file, err := os.CreateTemp(dir, ".keys-*")
	if err != nil {
		return errors.New("cannot create key state")
	}
	name := file.Name()
	defer os.Remove(name)
	if file.Chmod(0600) != nil {
		file.Close()
		return errors.New("cannot protect key state")
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil || os.Rename(name, path) != nil {
		return errors.New("cannot save key state")
	}
	return nil
}

func (control *KeyControls) list(journal *Journal) []keyView {
	known := make(map[string]keyView)
	if journal != nil {
		entries, _ := journal.snapshot()
		for _, entry := range entries {
			if entry.KeyID != "" {
				if _, exists := known[entry.KeyID]; !exists {
					known[entry.KeyID] = keyView{ID: entry.KeyID, KeyRule: KeyRule{MaskedKey: entry.APIKey, Enabled: true}}
				}
			}
		}
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	for id, masked := range control.known {
		if _, exists := known[id]; !exists {
			known[id] = keyView{ID: id, KeyRule: KeyRule{MaskedKey: masked, Enabled: true}}
		}
	}
	for id, rule := range control.rules {
		known[id] = keyView{ID: id, KeyRule: rule}
	}
	items := make([]keyView, 0, len(known))
	now := time.Now()
	for id, item := range known {
		if item.TokenResetDay == 0 {
			item.TokenResetDay = 1
		}
		if item.counter != nil {
			b := item.counter.balance(now)
			item.TokensUsed = b.used
			item.TokenTopUp = b.topUp
			item.WeeklyTokensUsed = b.weeklyUsed
			item.WeeklyTokenTopUp = b.weeklyTopUp
			if item.WeeklyTokenQuota > 0 && !b.weeklyNext.IsZero() {
				item.WeeklyNextResetAt = &b.weeklyNext
			}
			item.UsageError = b.failed
			if item.TokenQuota > 0 {
				item.NextResetAt = &b.next
			}
		}
		if item.TokenQuota > 0 {
			item.TokenLimit = item.TokenQuota + item.TokenTopUp
			remaining := max(0, item.TokenLimit-item.TokensUsed)
			item.TokensRemaining = &remaining
		}
		if item.WeeklyTokenQuota > 0 {
			item.WeeklyTokenLimit = item.WeeklyTokenQuota + item.WeeklyTokenTopUp
			remaining := max(0, item.WeeklyTokenLimit-item.WeeklyTokensUsed)
			item.WeeklyTokensRemaining = &remaining
		}
		if state := control.states[id]; state != nil {
			item.Active = state.active
		}
		items = append(items, item)
	}
	sort.Slice(items, func(i, j int) bool { return items[i].MaskedKey < items[j].MaskedKey })
	return items
}

func (g *processor) dashboardKeys(w http.ResponseWriter, r *http.Request) {
	control := g.audit.controls
	if control == nil {
		http.Error(w, "key controls unavailable", 503)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if r.Method == http.MethodGet {
		control.writer.Lock()
		reply := map[string]any{"items": control.list(g.audit.journal), "csrfToken": control.csrf, "plans": control.planList(), "defaultRates": defaultRates}
		control.writer.Unlock()
		json.NewEncoder(w).Encode(reply)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", 405)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Guard-CSRF")), []byte(control.csrf)) != 1 {
		http.Error(w, "invalid request token", 403)
		return
	}
	var input struct {
		ID               string        `json:"id"`
		Key              *string       `json:"key"`
		Enabled          *bool         `json:"enabled"`
		Locked           *bool         `json:"locked"`
		RPM              *int          `json:"rpm"`
		Concurrency      *int          `json:"concurrency"`
		Label            *string       `json:"label"`
		TokenQuota       *creditAmount `json:"tokenQuota"`
		WeeklyTokenQuota *creditAmount `json:"weeklyTokenQuota"`
		PlanID           *string       `json:"planId"`
		Plan             *quotaPlan    `json:"plan"`
		DeletePlan       string        `json:"deletePlan"`
		Period           string        `json:"period"`
		TokenResetDay    *int          `json:"tokenResetDay"`
		AddTokens        *creditAmount `json:"addTokens"`
		Delete           bool          `json:"delete"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 96<<10)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&input); errors.Is(err, errAmount) {
		http.Error(w, errAmount.Error(), 400)
		return
	} else if err != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid key settings", 400)
		return
	}
	creating := input.Key != nil
	quotaFields := input.TokenQuota != nil || input.WeeklyTokenQuota != nil || input.TokenResetDay != nil
	mixed := quotaFields || input.PlanID != nil || input.Label != nil || input.Enabled != nil || input.Locked != nil || input.RPM != nil || input.Concurrency != nil
	if input.Plan != nil || input.DeletePlan != "" {
		if input.Plan != nil && input.DeletePlan != "" || input.ID != "" || input.Delete || input.Period != "" || input.AddTokens != nil || creating || mixed {
			http.Error(w, "invalid plan operation", 400)
			return
		}
		control.writer.Lock()
		defer control.writer.Unlock()
		control.changePlan(w, input.Plan, input.DeletePlan)
		return
	}
	if input.Period != "" && (input.AddTokens == nil || input.Period != "week" && input.Period != "month") {
		http.Error(w, "invalid top-up period", 400)
		return
	}
	rule := KeyRule{Enabled: true, TokenResetDay: 1}
	if input.Delete || input.AddTokens != nil {
		if creating || input.ID == "" || mixed || input.AddTokens != nil && (input.Delete || *input.AddTokens <= 0) {
			http.Error(w, "invalid key operation", http.StatusBadRequest)
			return
		}
	} else if creating {
		key := strings.TrimSpace(*input.Key)
		if input.ID != "" || !validNewKey(key) {
			http.Error(w, "请输入完整的 API Key，不含空格或遮星符号。", http.StatusBadRequest)
			return
		}
		input.ID = KeyID(key)
		rule.MaskedKey = MaskedKey(key)
	} else if input.ID == "" || input.Enabled == nil || input.RPM == nil || input.Concurrency == nil {
		http.Error(w, "invalid key settings", http.StatusBadRequest)
		return
	}
	control.writer.Lock()
	defer control.writer.Unlock()
	found := false
	for _, item := range control.list(g.audit.journal) {
		if item.ID != input.ID {
			continue
		}
		if creating {
			http.Error(w, "此 Key 已存在，请在列表中点击「编辑」。", http.StatusConflict)
			return
		}
		rule = item.KeyRule
		found = true
		break
	}
	if !creating && !found {
		http.Error(w, "key is not in recent requests or saved policies", 404)
		return
	}
	if input.PlanID != nil {
		rule.PlanID = *input.PlanID
	}
	if rule.PlanID != "" {
		plan, ok := control.plans[rule.PlanID]
		if !ok || quotaFields {
			http.Error(w, "请选择有效的额度规则，或改用自定义额度。", 400)
			return
		}
		plan.apply(&rule)
	}
	if input.TokenResetDay != nil {
		rule.TokenResetDay = *input.TokenResetDay
	}
	if input.TokenQuota != nil {
		rule.TokenQuota = *input.TokenQuota
	}
	if input.WeeklyTokenQuota != nil {
		rule.WeeklyTokenQuota = *input.WeeklyTokenQuota
	}
	if input.Label != nil {
		rule.Label = strings.TrimSpace(*input.Label)
	}
	if input.Enabled != nil {
		rule.Enabled = *input.Enabled
	}
	if input.Locked != nil {
		rule.Locked = *input.Locked
	}
	if input.RPM != nil {
		rule.RPM = *input.RPM
	}
	if input.Concurrency != nil {
		rule.Concurrency = *input.Concurrency
	}
	if !validKeyRule(input.ID, rule) {
		http.Error(w, "invalid key settings", 400)
		return
	}
	var err error
	switch {
	case input.Delete:
		err = control.remove(input.ID, g.audit.journal)
	case input.AddTokens != nil:
		weekly := input.Period == "week" || input.Period == "" && rule.TokenQuota == 0
		quota := rule.TokenQuota
		if weekly {
			quota = rule.WeeklyTokenQuota
		}
		if quota == 0 {
			http.Error(w, "请先为所选周期设置 Credit 额度。", http.StatusBadRequest)
			return
		}
		err = rule.counter.topUp(*input.AddTokens, quota, weekly)
	default:
		err = control.save(input.ID, rule)
	}
	if errors.Is(err, errInvalidQuota) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Service) BindKeys(control *KeyControls) {
	s.mu.Lock()
	s.active.audit.controls = control
	s.active.audit.page = defaultDashboard
	if control.zone.String() != DefaultTimezone {
		s.active.audit.page = newDashboardPage(control.zone)
	}
	s.mu.Unlock()
}

func (limit *KeyLimit) Error() string { return fmt.Sprintf("%s (%d)", limit.Message, limit.Status) }

func (control *KeyControls) HasRuleForRequest(r *http.Request) bool {
	control.mu.Lock()
	defer control.mu.Unlock()
	if len(control.rules) == 0 {
		return false
	}
	for _, name := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		for _, value := range r.Header.Values(name) {
			if name == "Authorization" {
				parts := strings.Fields(value)
				if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
					value = parts[1]
				}
			}
			if _, exists := control.rules[KeyID(value)]; exists {
				return true
			}
		}
	}
	for name, values := range r.URL.Query() {
		if strings.EqualFold(name, "key") || strings.EqualFold(name, "api_key") || strings.EqualFold(name, "access_token") {
			for _, value := range values {
				if _, exists := control.rules[KeyID(value)]; exists {
					return true
				}
			}
		}
	}
	return false
}

func (control *KeyControls) Remember(key, masked string) {
	if key == "" || key == "*" {
		return
	}
	control.mu.Lock()
	control.known[KeyID(key)] = masked
	control.mu.Unlock()
}
