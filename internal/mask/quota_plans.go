package mask

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

var defaultRates = map[string]creditAmount{"luna": 1, "sol": 20, "astra": 80}
var familyModel = regexp.MustCompile(`^(?:gpt-[0-9]+(?:\.[0-9]+)?-)?(luna|sol|astra)(?:-[0-9]{4}-[0-9]{2}-[0-9]{2})?$`)

type quotaPlan struct {
	ID               string                  `json:"id" toml:"-"`
	Name             string                  `json:"name" toml:"name"`
	TokenQuota       creditAmount            `json:"tokenQuota" toml:"token_quota"`
	WeeklyTokenQuota creditAmount            `json:"weeklyTokenQuota" toml:"weekly_token_quota"`
	TokenResetDay    int                     `json:"tokenResetDay" toml:"token_reset_day"`
	Rates            map[string]creditAmount `json:"rates" toml:"rates"`
}

func (rule KeyRule) metered() bool { return rule.TokenQuota > 0 || rule.WeeklyTokenQuota > 0 }

func (p quotaPlan) valid() bool {
	if p.Name == "" || strings.TrimSpace(p.Name) != p.Name || utf8.RuneCountInString(p.Name) > 64 || strings.IndexFunc(p.Name, unicode.IsControl) >= 0 || len(p.ID) != 26 || len(p.Rates) > 128 ||
		p.TokenQuota < 0 || p.WeeklyTokenQuota < 0 || p.TokenResetDay < 1 || p.TokenResetDay > 31 {
		return false
	}
	for model, rate := range p.Rates {
		if model == "" || len(model) > 512 || strings.TrimSpace(model) != model || strings.ToLower(model) != model || strings.IndexFunc(model, unicode.IsControl) >= 0 ||
			rate < 1 {
			return false
		}
	}
	return true
}

func (p quotaPlan) apply(rule *KeyRule) {
	rule.PlanID = p.ID
	rule.WeeklyTokenQuota = p.WeeklyTokenQuota
	rule.TokenQuota = p.TokenQuota
	rule.TokenResetDay = p.TokenResetDay
}

func creditRate(rates map[string]creditAmount, requested, actual string) int64 {
	for _, model := range []string{requested, actual} {
		model = strings.ToLower(strings.TrimSpace(model))
		if rate, found := rates[model]; found {
			return int64(rate)
		}
		name := model[strings.LastIndexByte(model, '/')+1:]
		if family := familyModel.FindStringSubmatch(name); family != nil {
			rate, found := rates[family[1]]
			if !found {
				rate = defaultRates[family[1]]
			}
			return int64(rate)
		}
	}
	if rate, found := rates["*"]; found {
		return int64(rate)
	}
	return 1
}

func (control *KeyControls) planList() []quotaPlan {
	list := make([]quotaPlan, 0, len(control.plans))
	for _, plan := range control.plans {
		list = append(list, plan)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func (control *KeyControls) changePlan(w http.ResponseWriter, edit *quotaPlan, remove string) {
	plans := maps.Clone(control.plans)
	if plans == nil {
		plans = make(map[string]quotaPlan)
	}
	id := remove
	if edit != nil {
		id = edit.ID
		if id == "" {
			id = rand.Text()
		} else if _, ok := plans[id]; !ok {
			http.Error(w, "规则不存在。", 404)
			return
		}
		edit.ID = id
		edit.Name = strings.TrimSpace(edit.Name)
		normalized := make(map[string]creditAmount, len(edit.Rates))
		for name, rate := range edit.Rates {
			name = strings.ToLower(strings.TrimSpace(name))
			if _, ok := normalized[name]; ok {
				http.Error(w, "模型名称重复。", 400)
				return
			}
			normalized[name] = rate
		}
		edit.Rates = normalized
		if !edit.valid() {
			http.Error(w, "请检查规则名称、额度、起始日和模型倍率。", 400)
			return
		}
		for oldID, old := range plans {
			if id != oldID && strings.EqualFold(old.Name, edit.Name) {
				http.Error(w, "规则名称已存在。", 409)
				return
			}
		}
		plans[id] = *edit
	} else {
		if _, ok := plans[id]; !ok {
			http.Error(w, "规则不存在。", 404)
			return
		}
		delete(plans, id)
	}
	next := maps.Clone(control.rules)
	var ids []string
	for key, rule := range next {
		if rule.PlanID != id {
			continue
		}
		if edit == nil {
			http.Error(w, "仍有 Key 使用此规则，请先解除绑定。", 409)
			return
		}
		edit.apply(&rule)
		next[key] = rule
		ids = append(ids, key)
	}
	if err := control.savePolicies(next, plans, ids); err != nil {
		if errors.Is(err, errInvalidQuota) {
			http.Error(w, err.Error(), 400)
		} else {
			http.Error(w, "无法保存额度规则。", 500)
		}
		return
	}
	json.NewEncoder(w).Encode(map[string]any{"ok": true, "id": id})
}
