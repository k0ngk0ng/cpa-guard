package mask

import (
	"crypto/rand"
	"strings"
	"unicode/utf8"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

const maxAuditMatches = 256

type auditMatch struct {
	Kind, Original, Replacement, Action, Source string
	Count, Length                               int
	RevealID, Full                              string
	Revealed                                    bool
	original                                    string
}

type auditMatchKey struct{ kind, replacement, action string }

func auditPreview(hit redact.Hit) string {
	n := hit.Len
	if n < 1 {
		return "***"
	}
	head := []rune(hit.Head)
	if len(head) >= n {
		head = head[:max(0, n-1)]
	}
	tail := ""
	if n >= 9 && n <= 128 {
		if value, ok := redact.Value(hit.Placeholder); ok {
			runes := []rune(value)
			if len(runes) == n {
				switch hit.Kind {
				case "PHONE", "ID_CARD":
					if n >= 11 {
						head, tail = runes[:3], string(runes[n-4:])
					} else {
						head, tail = runes[:2], string(runes[n-2:])
					}
				case "BANK_CARD":
					if n >= 12 {
						head, tail = runes[:4], string(runes[n-4:])
					}
				case "EMAIL":
					head, tail = runes[:1], string(runes[n-4:])
				}
			}
		}
	}
	hidden := max(1, n-len(head)-utf8.RuneCountInString(tail))
	out := string(head) + strings.Repeat("*", min(hidden, 24))
	if hidden > 24 {
		out += "…"
	}
	return out + tail
}

func (x *pass) observe(hit redact.Hit) {
	if hit.Action == redact.Warn {
		x.warnings[hit.Kind]++
	} else {
		x.counts[hit.Kind]++
	}
	action := hit.Action
	if action == "" {
		action = "mask"
	}
	key := auditMatchKey{hit.Kind, hit.Placeholder, action}
	if x.matchIndex == nil {
		x.matchIndex = make(map[auditMatchKey]int)
	}
	if index, ok := x.matchIndex[key]; ok {
		x.matches[index].Count++
		return
	}
	if len(x.matches) >= maxAuditMatches {
		if action == redact.Warn {
			x.omittedWarn++
		} else {
			x.omittedMask++
		}
		return
	}
	source := map[string]string{redact.ByWord: "关键词", redact.ByRule: "规则", redact.ByModel: "模型", redact.ByKnown: "已知映射"}[hit.By]
	if source == "" {
		source = "规则"
	}
	x.matchIndex[key] = len(x.matches)
	x.matches = append(x.matches, auditMatch{Kind: hit.Kind, Original: auditPreview(hit), Replacement: hit.Placeholder, Action: action, Source: source, Count: 1, Length: hit.Len, RevealID: rand.Text(), original: strings.Clone(hit.Original)})
}

func (e auditEntry) withMatches(action string) auditEntry {
	matches := e.Matches
	e.Matches = nil
	e.MatchCount = 0
	for _, match := range matches {
		if action == "warned" && match.Action != redact.Warn || action == "masked" && match.Action == redact.Warn {
			continue
		}
		e.Matches = append(e.Matches, match)
		e.MatchCount += match.Count
	}
	switch action {
	case "masked":
		e.Omitted = e.omittedMask
	case "warned":
		e.Omitted = e.omittedWarn
	default:
		e.Omitted = e.omittedMask + e.omittedWarn
	}
	e.MatchCount += e.Omitted
	return e
}
