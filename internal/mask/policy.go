package mask

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

type Rule struct {
	Kind    string `json:"kind" toml:"kind"`
	Pattern string `json:"pattern,omitempty" toml:"pattern"`
	Prefix  string `json:"prefix,omitempty" toml:"prefix"`
	Regex   string `json:"regex,omitempty" toml:"regex"`
	Action  string `json:"action,omitempty" toml:"action"`
}

type Policy struct {
	Words            []string          `json:"words" toml:"words"`
	IgnoreCase       bool              `json:"ignore_case" toml:"ignore_case"`
	WholeWords       bool              `json:"whole_words" toml:"whole_words"`
	Rules            []Rule            `json:"rules" toml:"rules"`
	Allow            []string          `json:"allow" toml:"allow"`
	AllowAttachments *bool             `json:"allow_attachments,omitempty" toml:"allow_attachments"`
	Secrets          *bool             `json:"secrets,omitempty" toml:"secrets"`
	Personal         *bool             `json:"personal,omitempty" toml:"personal"`
	Kinds            map[string]bool   `json:"kinds,omitempty" toml:"kinds"`
	Actions          map[string]string `json:"actions,omitempty" toml:"actions"`
	Shape            bool              `json:"shape,omitempty" toml:"shape"`
}

type policy struct {
	model     *localModel
	threshold float64
	options   redact.Options
	mode      string
	wait      time.Duration
}

var limitError = errors.New("privacy processing limit exceeded")

func compilePolicy(cfg Policy) (*policy, error) {
	o := redact.Options{Secrets: true, Personal: true, Words: cfg.Words, WordsAnyCase: cfg.IgnoreCase, WordsWhole: cfg.WholeWords, Kinds: cfg.Kinds, Allow: cfg.Allow, Shape: cfg.Shape, Actions: map[string]string{}}
	if cfg.Secrets != nil {
		o.Secrets = *cfg.Secrets
	}
	if cfg.Personal != nil {
		o.Personal = *cfg.Personal
	}
	for kind, action := range cfg.Actions {
		if !redact.KindName(kind) || !in(action, "mask", "warn", "block", "") {
			return nil, errors.New("invalid privacy action")
		}
		if action != "mask" && action != "block" {
			o.Actions[kind] = action
		}
	}
	for _, r := range cfg.Rules {
		pattern := r.Regex
		if r.Pattern != "" {
			if pattern != "" {
				return nil, errors.New("duplicate rule expression")
			}
			pattern = r.Pattern
		}
		if !in(r.Action, "mask", "warn", "block", "") {
			return nil, errors.New("invalid policy action")
		}
		o.Rules = append(o.Rules, redact.Rule{Kind: r.Kind, Prefix: r.Prefix, Regex: pattern})
		if r.Action != "mask" && r.Action != "block" && r.Action != "" {
			o.Actions[redact.RuleKind(r.Kind)] = r.Action
		}
	}
	var err error
	o.Rules, err = redact.CheckRules(o.Rules)
	if err != nil {
		return nil, errors.New("invalid policy rules")
	}
	for _, word := range cfg.Words {
		if strings.TrimSpace(word) == "" {
			return nil, errors.New("empty protected word")
		}
	}
	return &policy{options: o, threshold: 0.8}, nil
}

type vault struct {
	id     string
	key    []byte
	engine *redact.Engine
}

func newVault(seed []byte, id string) *vault {
	h := hmac.New(sha256.New, seed)
	h.Write([]byte(id))
	key := h.Sum(nil)
	return &vault{id: id, key: key, engine: redact.NewEngine(key)}
}

type pass struct {
	counts      map[string]int
	warnings    map[string]int
	matches     []auditMatch
	matchIndex  map[auditMatchKey]int
	omittedMask int
	omittedWarn int
}
