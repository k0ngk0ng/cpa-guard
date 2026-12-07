package redact

import (
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/lazyre"
)

type Rule struct {
	Kind   string `json:"kind"`
	Prefix string `json:"prefix,omitempty"`

	Regex string `json:"regex,omitempty"`
}

const (
	MaxRules     = 32
	maxKind      = 24
	maxPrefix    = 64
	minPrefix    = 3
	maxRegex     = 300
	prefixTail   = `[A-Za-z0-9_\-]{8,}`
	customKind   = "CUSTOM"
	minCustomLen = 4
)

func RuleKind(kind string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(kind)) {
		switch {
		case r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_':
			b.WriteRune(r)
		case r == ' ' || r == '-' || r == '.':
			b.WriteByte('_')
		}
	}
	k := strings.Trim(b.String(), "_")
	if k == "" {
		return customKind
	}
	if k[0] < 'A' || k[0] > 'Z' {
		k = customKind + "_" + k
	}
	if len(k) > maxKind {
		k = strings.TrimRight(k[:maxKind], "_")
	}
	return k
}

func KindName(k string) bool { return k != "" && RuleKind(k) == k }

func CheckRules(in []Rule) ([]Rule, error) {
	var out []Rule
	for _, r := range in {
		r.Prefix, r.Regex = strings.TrimSpace(r.Prefix), strings.TrimSpace(r.Regex)
		if r.Prefix == "" && r.Regex == "" {
			continue
		}
		r.Kind = RuleKind(r.Kind)
		if r.Prefix != "" && r.Regex != "" {
			return nil, fmt.Errorf("a masking rule has a prefix or a regular expression, not both: %s", r.Kind)
		}
		if r.Prefix != "" && (len(r.Prefix) < minPrefix || len(r.Prefix) > maxPrefix) {
			return nil, fmt.Errorf("a masking rule's prefix is %d to %d characters long, not %q", minPrefix, maxPrefix, r.Prefix)
		}
		if len(r.Regex) > maxRegex {
			return nil, fmt.Errorf("a masking rule's regular expression is at most %d characters long", maxRegex)
		}
		re, err := r.compile()
		if err != nil {
			return nil, fmt.Errorf("the masking rule %s has a regular expression that doesn't work: %v", r.Kind, err)
		}
		if re.MatchString("") {
			return nil, fmt.Errorf("the masking rule %s matches nothing at all, so it would mask everywhere: %s", r.Kind, r.Regex)
		}
		dup := false
		for _, o := range out {
			dup = dup || o == r
		}
		if !dup {
			out = append(out, r)
		}
	}
	if len(out) > MaxRules {
		return nil, fmt.Errorf("at most %d masking rules, not %d", MaxRules, len(out))
	}
	return out, nil
}

func (r Rule) compile() (*regexp.Regexp, error) {
	if r.Prefix != "" {
		return regexp.Compile(regexp.QuoteMeta(r.Prefix) + prefixTail)
	}
	return regexp.Compile(r.Regex)
}

var compiled sync.Map

func customRules(in []Rule) []rule {
	var out []rule
	for _, r := range in {
		if strings.TrimSpace(r.Prefix) == "" && strings.TrimSpace(r.Regex) == "" || len(r.Regex) > maxRegex {
			continue
		}
		v, ok := compiled.Load(r)
		if !ok {
			re, err := r.compile()
			if err != nil || re.MatchString("") {
				re = nil
			}
			v, _ = compiled.LoadOrStore(r, re)
		}
		re := v.(*regexp.Regexp)
		if re == nil {
			continue
		}
		c := rule{kind: RuleKind(r.Kind), yours: true, re: lazyre.Of(re), ok: func(v string) bool { return len(v) >= minCustomLen }}
		if r.Prefix != "" {
			c.markers = []string{r.Prefix}
		}
		out = append(out, c)
	}
	return out
}
