package mask

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	MaskedKey   string `json:"maskedKey" toml:"masked_key"`
	Label       string `json:"label" toml:"label"`
	Enabled     bool   `json:"enabled" toml:"enabled"`
	Locked      bool   `json:"locked" toml:"locked,omitempty"`
	RPM         int    `json:"rpm" toml:"rpm"`
	Concurrency int    `json:"concurrency" toml:"concurrency"`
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
	known  map[string]string
	mu     sync.Mutex
	writer sync.Mutex
	path   string
	csrf   string
	rules  map[string]KeyRule
	states map[string]*keyRuntime
}

type KeyLimit struct {
	Status                        int
	Message, Outcome, AdminReason string
	RetryAfter                    int
}
type keyView struct {
	ID string `json:"id"`
	KeyRule
	Active int `json:"active"`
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

func LoadKeyControls(path string) (*KeyControls, error) {
	control := &KeyControls{known: make(map[string]string), path: path, csrf: rand.Text(), rules: make(map[string]KeyRule), states: make(map[string]*keyRuntime)}
	if path == "" {
		return control, nil
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return control, nil
	}
	if err != nil || len(raw) > 1<<20 {
		return nil, errors.New("cannot read guard key state")
	}
	var stored struct {
		Keys map[string]KeyRule `toml:"keys"`
	}
	metadata, err := toml.Decode(string(raw), &stored)
	if err != nil || len(metadata.Undecoded()) != 0 || len(stored.Keys) > 1000 {
		return nil, errors.New("invalid guard key state")
	}
	for id, rule := range stored.Keys {
		if !validKeyRule(id, rule) {
			return nil, errors.New("invalid guard key state")
		}
		control.rules[id] = rule
	}
	return control, nil
}

func validKeyRule(id string, rule KeyRule) bool {
	decoded, err := hex.DecodeString(id)
	return err == nil && len(decoded) == 32 && id == strings.ToLower(id) && rule.RPM >= 0 && rule.RPM <= 1000000 && rule.Concurrency >= 0 && rule.Concurrency <= 100000 && utf8.RuneCountInString(rule.Label) <= 64 && len(rule.Label) <= 256 && !strings.ContainsAny(rule.Label, "\r\n\x00")
}

func (rule KeyRule) lockLimit() *KeyLimit {
	if !rule.Locked {
		return nil
	}
	return &KeyLimit{Status: http.StatusTooManyRequests, Message: "API key locked by guard", Outcome: "key_locked", AdminReason: "此 Key 已锁定，请在「Key 管理」中将状态改为「启用」。"}
}

func (control *KeyControls) CheckLock(id string) *KeyLimit {
	if id == "" {
		return nil
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	return control.rules[id].lockLimit()
}

func (control *KeyControls) Acquire(key string) (func(), *KeyLimit) {
	if key == "" {
		return func() {}, nil
	}
	id := KeyID(key)
	now := time.Now().Unix()
	control.mu.Lock()
	rule, configured := control.rules[id]
	if limit := rule.lockLimit(); limit != nil {
		control.mu.Unlock()
		return nil, limit
	}
	if configured && !rule.Enabled {
		control.mu.Unlock()
		return nil, &KeyLimit{Status: 403, Message: "API key disabled by guard", Outcome: "key_disabled"}
	}
	state := control.states[id]
	if state == nil {
		state = &keyRuntime{}
		control.states[id] = state
	}
	if rule.Concurrency > 0 && state.active >= rule.Concurrency {
		control.mu.Unlock()
		return nil, &KeyLimit{Status: 429, Message: "API key concurrency limit exceeded", Outcome: "key_concurrency_limited", RetryAfter: 1}
	}
	if rule.RPM > 0 {
		used := 0
		oldest := now
		for _, bucket := range state.buckets {
			if bucket.count > 0 && bucket.second > now-60 {
				used += bucket.count
				if bucket.second < oldest {
					oldest = bucket.second
				}
			}
		}
		if used >= rule.RPM {
			control.mu.Unlock()
			return nil, &KeyLimit{Status: 429, Message: "API key RPM limit exceeded", Outcome: "key_rate_limited", RetryAfter: max(1, int(oldest+60-now))}
		}
		bucket := &state.buckets[now%60]
		if bucket.second != now {
			*bucket = keyBucket{second: now}
		}
		bucket.count++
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

func (control *KeyControls) save(id string, rule KeyRule) error {
	if !validKeyRule(id, rule) {
		return errors.New("invalid key settings")
	}
	if control.path == "" {
		return errors.New("key state path is unavailable")
	}
	control.mu.Lock()
	next := make(map[string]KeyRule, len(control.rules)+1)
	for id, rule := range control.rules {
		next[id] = rule
	}
	control.mu.Unlock()
	next[id] = rule
	if len(next) > 1000 {
		return errors.New("too many key policies")
	}
	var output bytes.Buffer
	stored := struct {
		Keys map[string]KeyRule `toml:"keys"`
	}{Keys: next}
	if toml.NewEncoder(&output).Encode(stored) != nil {
		return errors.New("cannot encode key settings")
	}
	dir := filepath.Dir(control.path)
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
	if _, err = file.Write(output.Bytes()); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil || closeErr != nil || os.Rename(name, control.path) != nil {
		return errors.New("cannot save key state")
	}
	control.mu.Lock()
	previous := control.rules[id]
	control.rules = next
	if previous.RPM != rule.RPM {
		if state := control.states[id]; state != nil {
			state.buckets = [60]keyBucket{}
		}
	}
	control.mu.Unlock()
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
	for id, item := range known {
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
		json.NewEncoder(w).Encode(map[string]any{"items": control.list(g.audit.journal), "csrfToken": control.csrf})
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
		ID          string  `json:"id"`
		Key         *string `json:"key"`
		Enabled     *bool   `json:"enabled"`
		Locked      *bool   `json:"locked"`
		RPM         *int    `json:"rpm"`
		Concurrency *int    `json:"concurrency"`
		Label       string  `json:"label"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&input) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid key settings", 400)
		return
	}
	creating := input.Key != nil
	rule := KeyRule{Enabled: true}
	if creating {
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
			http.Error(w, "此 Key 已存在，请在列表中点击「设置」修改。", http.StatusConflict)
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
	rule.Label = strings.TrimSpace(input.Label)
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
	if err := control.save(input.ID, rule); err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true})
}

func (s *Service) BindKeys(control *KeyControls) {
	s.mu.Lock()
	s.active.audit.controls = control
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
				if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
					continue
				}
				value = parts[1]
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
