package gateway

import (
	"container/list"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k0ngk0ng/cpa-guard/modules/pagor-mask/internal/guard"
)

type Rule struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	Action  string `json:"action"`
}

type Policy struct {
	Words            []string `json:"words"`
	IgnoreCase       bool     `json:"ignore_case"`
	WholeWords       bool     `json:"whole_words"`
	Rules            []Rule   `json:"rules"`
	Allow            []string `json:"allow"`
	AllowAttachments bool     `json:"allow_attachments"`
}

type matcher struct {
	kind     string
	re       *regexp.Regexp
	group    int
	block    bool
	whole    bool
	validate func(string) bool
}

type policy struct {
	model       *localModel
	threshold   float64
	matchers    []matcher
	allow       map[string]bool
	attachments bool
}

type span struct {
	score      float64
	start, end int
	kind       string
}

var kindName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,31}$`)
var canonicalToken = regexp.MustCompile(`\{\{[A-Z][A-Z0-9_]{0,31}_[a-z2-7]{16}\}\}`)
var secretField = regexp.MustCompile(`(?i)^(?:.*[_-])?(?:password|passwd|secret|api[_-]?key|access[_-]?token|refresh[_-]?token|private[_-]?key|token|credential)$`)

const credentialPrefix = `(?i)\b(?:[a-z0-9_.-]*[_-])?(?:password|passwd|api[_-]?key|access[_-]?token|client[_-]?secret|token|secret)["']?\s*[:=]\s*`

var blocked = errors.New("request blocked by privacy policy")
var limitError = errors.New("privacy processing limit exceeded")

func compilePolicy(cfg Policy) (*policy, error) {
	p := &policy{allow: map[string]bool{}, attachments: cfg.AllowAttachments}
	for _, s := range cfg.Allow {
		p.allow[strings.ToLower(s)] = true
	}
	for _, w := range cfg.Words {
		if strings.TrimSpace(w) == "" {
			return nil, errors.New("empty protected word")
		}
		pat := regexp.QuoteMeta(w)
		if cfg.IgnoreCase {
			pat = "(?i)" + pat
		}
		re, err := regexp.Compile(pat)
		if err != nil {
			return nil, errors.New("invalid protected word")
		}
		p.matchers = append(p.matchers, matcher{kind: "TERM", re: re, whole: cfg.WholeWords})
	}
	for i, r := range cfg.Rules {
		re, e := regexp.Compile(r.Pattern)
		if e != nil || !kindName.MatchString(r.Kind) || re.MatchString("") || r.Action != "" && r.Action != "mask" && r.Action != "block" {
			return nil, fmt.Errorf("invalid policy rule %d", i+1)
		}
		group := 0
		if re.NumSubexp() > 0 {
			group = 1
		}
		p.matchers = append(p.matchers, matcher{kind: r.Kind, re: re, group: group, block: r.Action == "block"})
	}
	for _, v := range []struct {
		k, pattern string
		g          int
		ok         func(string) bool
	}{
		{"PRIVATE_KEY", `(?s)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----.*?-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----`, 0, nil},
		{"API_KEY", `\b(?:sk-(?:ant-|proj-)?[A-Za-z0-9_-]{16,}|gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,}|glpat-[A-Za-z0-9_-]{16,}|AIza[A-Za-z0-9_-]{35}|(?:AKIA|ASIA)[A-Z0-9]{16}|xox[baprs]-[A-Za-z0-9-]{10,}|(?:sk|rk)_live_[A-Za-z0-9]{16,}|hf_[A-Za-z0-9]{20,})`, 0, nil},
		{"TOKEN", `\beyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`, 0, nil},
		{"SECRET", credentialPrefix + `"((?:[^"\\]|\\(?s:.))+)(?:"|$)`, 1, nil},
		{"SECRET", credentialPrefix + `'((?:[^'\\]|\\(?s:.))+)(?:'|$)`, 1, nil},
		{"SECRET", credentialPrefix + `([^"'\s,;}]{4,})`, 1, nil},
		{"PASSWORD", `[a-zA-Z][a-zA-Z0-9+.-]*://[^\s/:@]*:([^\s/@]+)@`, 1, nil},
		{"EMAIL", `[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+`, 0, nil},
		{"ID_CARD", `[0-9]{17}[0-9Xx]`, 0, idCard},
		{"BANK_CARD", `[0-9](?:[ -]?[0-9]){12,18}`, 0, card},
		{"PHONE", `(?:\+86[ -]?)?1[3-9][0-9]{9}`, 0, nil},
	} {
		p.matchers = append(p.matchers, matcher{kind: v.k, re: regexp.MustCompile(v.pattern), group: v.g, validate: v.ok})
	}
	return p, nil
}

func idCard(s string) bool {
	weights := [...]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2}
	sum := 0
	for i, w := range weights {
		sum += int(s[i]-'0') * w
	}
	return "10X98765432"[sum%11] == strings.ToUpper(s)[17]
}

func card(s string) bool {
	sum, count := 0, 0
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == ' ' || s[i] == '-' {
			continue
		}
		n := int(s[i] - '0')
		if count%2 == 1 {
			n *= 2
			if n > 9 {
				n -= 9
			}
		}
		sum += n
		count++
	}
	return sum != 0 && sum%10 == 0
}

func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) || r == '_' }
func whole(s string, a, b int) bool {
	prev, _ := utf8.DecodeLastRuneInString(s[:a])
	next, _ := utf8.DecodeRuneInString(s[b:])
	return !word(prev) && !word(next)
}

func digit(c byte) bool { return c >= '0' && c <= '9' }

type binding struct {
	value, kind, token string
	score              float64
}

type entry struct {
	binding
	at time.Time
}

type vault struct {
	id      string
	key     []byte
	mu      sync.Mutex
	entries map[string]*list.Element
	order   list.List
	bytes   int
}

const maxEntries = 4096
const maxVaultBytes = 8 << 20

func newVault(seed []byte, id string) *vault {
	h := hmac.New(sha256.New, seed)
	h.Write([]byte(id))
	return &vault{id: id, key: h.Sum(nil), entries: map[string]*list.Element{}}
}

func (v *vault) token(kind, value string) string {
	h := hmac.New(sha256.New, v.key)
	h.Write([]byte(kind))
	h.Write([]byte{0})
	h.Write([]byte(value))
	suffix := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(h.Sum(nil)[:10])
	return "{{" + kind + "_" + strings.ToLower(suffix) + "}}"
}

func (v *vault) remove(e *list.Element) {
	x := e.Value.(entry)
	delete(v.entries, x.token)
	v.bytes -= len(x.value)
	v.order.Remove(e)
}

func (v *vault) remember(bs map[string]binding) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := time.Now()
	for _, b := range bs {
		if e := v.entries[b.token]; e != nil {
			old := e.Value.(entry).binding
			if old.score == 0 || b.score != 0 && old.score > b.score {
				b.score = old.score
			}
			e.Value = entry{b, now}
			v.order.MoveToBack(e)
			continue
		}
		v.entries[b.token] = v.order.PushBack(entry{b, now})
		v.bytes += len(b.value)
		for v.order.Len() > maxEntries || v.bytes > maxVaultBytes {
			v.remove(v.order.Front())
		}
	}
}

type pass struct {
	counts       map[string]int
	blockKind    string
	modelContext context.Context
	expanded     int
	restoreErr   error
	policy       *policy
	vault        *vault
	byToken      map[string]binding
	learned      map[string]binding
	known        map[string][]binding
	bytes        int
}

func (v *vault) begin(p *policy) *pass {
	x := &pass{policy: p, vault: v, byToken: map[string]binding{}, learned: map[string]binding{}, known: map[string][]binding{}}
	v.mu.Lock()
	defer v.mu.Unlock()
	cut := time.Now().Add(-time.Hour)
	for e := v.order.Front(); e != nil && e.Value.(entry).at.Before(cut); e = v.order.Front() {
		v.remove(e)
	}
	for e := v.order.Front(); e != nil; e = e.Next() {
		x.add(e.Value.(entry).binding)
	}
	return x
}

func (x *pass) add(b binding) {
	x.byToken[b.token] = b
	if len(b.value) >= 8 && b.kind != "TERM" && (b.score == 0 || x.policy.model != nil && b.score >= x.policy.threshold) {
		head := b.value[:8]
		x.known[head] = append(x.known[head], b)
	}
}

func (x *pass) bind(kind, value string, score float64) (string, error) {
	p := x.vault.token(kind, value)
	if old, ok := x.byToken[p]; ok {
		if old.value != value {
			return "", errors.New("placeholder conflict")
		}
		if score == 0 || old.score != 0 && score > old.score {
			old.score = score
			x.byToken[p] = old
		}
		x.learned[p] = old
		return p, nil
	}
	if len(x.learned) >= maxEntries || x.bytes+len(value) > maxVaultBytes {
		return "", limitError
	}
	b := binding{strings.Clone(value), kind, p, score}
	x.add(b)
	x.learned[p] = b
	x.bytes += len(value)
	return p, nil
}

func (x *pass) mask(s string, named bool) (string, error) {
	return x.applyMask(s, named, nil)
}

func (x *pass) applyMask(s string, named bool, modelHits []guard.Span) (string, error) {
	var found []span
	var reserved [][]int
	if len(x.byToken) > 0 {
		for _, bounds := range canonicalToken.FindAllStringIndex(s, -1) {
			if _, known := x.byToken[s[bounds[0]:bounds[1]]]; known {
				reserved = append(reserved, bounds)
			}
		}
	}
	appendHit := func(a, b int, k string, deny bool, score float64) error {
		if a < 0 || b <= a || x.policy.allow[strings.ToLower(s[a:b])] {
			return nil
		}
		i := sort.Search(len(reserved), func(i int) bool { return reserved[i][1] > a })
		if i < len(reserved) && reserved[i][0] < b {
			if reserved[i][0] <= a && b <= reserved[i][1] {
				return nil
			}
			return blocked
		}
		if deny {
			x.blockKind = k
			return blocked
		}
		if len(found) >= 65536 {
			return limitError
		}
		found = append(found, span{start: a, end: b, kind: k, score: score})
		return nil
	}
	for _, m := range x.policy.matchers {
		ms := m.re.FindAllStringSubmatchIndex(s, 65537)
		if len(ms) > 65536 {
			return "", limitError
		}
		for _, idx := range ms {
			a, b := idx[2*m.group], idx[2*m.group+1]
			if a < 0 || b <= a || m.whole && !whole(s, a, b) || m.validate != nil && !m.validate(s[a:b]) {
				continue
			}
			if m.kind == "PHONE" || m.kind == "BANK_CARD" || m.kind == "ID_CARD" {
				if a > 0 && digit(s[a-1]) || b < len(s) && digit(s[b]) {
					continue
				}
			}
			if err := appendHit(a, b, m.kind, m.block, 0); err != nil {
				return "", err
			}
		}
	}
	if named && s != "" {
		if err := appendHit(0, len(s), "SECRET", false, 0); err != nil {
			return "", err
		}
	}
	if len(x.known) > 0 {
		for i := 0; i+8 <= len(s); i++ {
			for _, b := range x.known[s[i:i+8]] {
				if strings.HasPrefix(s[i:], b.value) {
					if err := appendHit(i, i+len(b.value), b.kind, false, b.score); err != nil {
						return "", err
					}
				}
			}
		}
	}
	for _, h := range modelHits {
		kind := modelKinds[h.Label]
		if kind == "" || h.Score < x.policy.threshold {
			continue
		}
		if h.Start < 0 || h.End > len(s) || h.Start >= h.End {
			return "", modelUnavailable
		}
		if err := appendHit(h.Start, h.End, kind, false, h.Score); err != nil {
			return "", err
		}
	}
	sort.SliceStable(found, func(i, j int) bool {
		if found[i].start != found[j].start {
			return found[i].start < found[j].start
		}
		return found[i].end > found[j].end
	})
	if len(found) == 0 {
		return s, nil
	}
	covered := found[:0]
	for _, f := range found {
		if len(covered) == 0 || covered[len(covered)-1].end <= f.start {
			covered = append(covered, f)
			continue
		}
		last := &covered[len(covered)-1]
		if f.end > last.end {
			last.end = f.end
			last.score = max(last.score, f.score)
		}
	}
	var out strings.Builder
	pos := 0
	for _, f := range covered {
		p, err := x.bind(f.kind, s[f.start:f.end], f.score)
		if err != nil {
			return "", err
		}
		if x.counts == nil {
			x.counts = map[string]int{}
		}
		x.counts[f.kind]++
		out.WriteString(s[pos:f.start])
		out.WriteString(p)
		pos = f.end
	}
	out.WriteString(s[pos:])
	return out.String(), nil
}
