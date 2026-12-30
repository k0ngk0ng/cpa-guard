package mask

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
)

const maxTokenQuota = math.MaxInt64
const maxExactJSONInteger = 1<<53 - 1

type creditAmount int64

var errAmount = errors.New("请输入整数额度，支持 500K、1.5M、1B")

func (amount *creditAmount) UnmarshalJSON(data []byte) error {
	text := string(data)
	if len(data) > 0 && data[0] == '"' {
		if err := json.Unmarshal(data, &text); err != nil {
			return errAmount
		}
		text = strings.TrimSpace(text)
	}
	if text == "" || len(text) > 48 {
		return errAmount
	}
	scale := 0
	switch text[len(text)-1] {
	case 'K', 'k':
		scale = 3
	case 'M', 'm':
		scale = 6
	case 'B', 'b':
		scale = 9
	}
	if scale > 0 {
		text = text[:len(text)-1]
	}
	whole, fraction, point := strings.Cut(text, ".")
	if whole == "" || point && (fraction == "" || scale == 0) {
		return errAmount
	}
	for _, c := range whole + fraction {
		if c < '0' || c > '9' {
			return errAmount
		}
	}
	fraction = strings.TrimRight(fraction, "0")
	if len(fraction) > scale {
		return errAmount
	}
	n, err := strconv.ParseUint(whole+fraction+strings.Repeat("0", scale-len(fraction)), 10, 64)
	if err != nil || n > maxTokenQuota {
		return errAmount
	}
	*amount = creditAmount(n)
	return nil
}

func (amount creditAmount) MarshalJSON() ([]byte, error) {
	text := strconv.FormatInt(int64(amount), 10)
	if amount > maxExactJSONInteger {
		return json.Marshal(text)
	}
	return []byte(text), nil
}
