package e2e

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTokenQuotaCreditEquivalence(t *testing.T) {
	for _, tc := range []struct {
		model        string
		rate, tokens int64
	}{
		{"gpt-6-luna", 1, 160_000_000},
		{"gpt-6.2-sol", 20, 8_000_000},
		{"gpt-6.3-astra", 80, 2_000_000},
	} {
		t.Run(tc.model, func(t *testing.T) {
			var count atomic.Int64
			f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"usage":{"total_tokens":%d}}`, count.Load())
			})
			_, csrf := listedKeys(t, f)
			if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": "160M", "weeklyTokenQuota": "4B"}, csrf); n != 200 {
				t.Fatal(n)
			}
			count.Store(tc.tokens - 1)
			creditRequest(t, f, quotaKey, tc.model, 200)
			item := checkQuota(t, f, 160_000_000, 160_000_000-tc.rate)
			if *item.TokensRemaining != tc.rate || item.WeeklyTokensUsed != 160_000_000-tc.rate {
				t.Fatal(item)
			}
			count.Store(1)
			creditRequest(t, f, quotaKey, tc.model, 200)
			item = checkQuota(t, f, 160_000_000, 160_000_000)
			if *item.WeeklyTokensRemaining != 3_840_000_000 {
				t.Fatal(item)
			}
			expectQuotaRejection(t, f)
			if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": "80M"}, csrf); n != 200 {
				t.Fatal(n)
			}
			count.Store(80_000_000 / tc.rate)
			creditRequest(t, f, quotaKey, tc.model, 200)
			checkQuota(t, f, 240_000_000, 240_000_000)
			expectQuotaRejection(t, f)
		})
	}
}

func TestTokenQuotaModelFamilies(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		rates                          map[string]int64
		sol, exact, luna, astra, other int64
	}{
		{"default", nil, 20, 20, 1, 80, 1},
		{"shared rule", map[string]int64{"sol": 11, "gpt-6.2-sol-2026-12-01": 13, "astra": 40, "luna": 2, "*": 3}, 11, 13, 2, 40, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"usage":{"total_tokens":1}}`)
			})
			_, csrf := listedKeys(t, f)
			settings := map[string]any{"key": quotaKey, "tokenQuota": 1000, "weeklyTokenQuota": 1000}
			if tc.rates != nil {
				plan := map[string]any{"name": "Model families", "tokenQuota": 1000, "weeklyTokenQuota": 1000, "tokenResetDay": 1, "rates": tc.rates}
				if n := postKeySettings(t, f, map[string]any{"plan": plan}, csrf); n != 200 {
					t.Fatal("create rule", n)
				}
				settings = map[string]any{"key": quotaKey, "planId": plans(t, f)[0].ID}
			}
			if n := postKeySettings(t, f, settings, csrf); n != 200 {
				t.Fatal("add key", n)
			}
			var used int64
			for _, model := range []struct {
				name string
				rate int64
			}{
				{"sol", tc.sol}, {"gpt-6-sol", tc.sol}, {"gpt-6.1-sol", tc.sol}, {"gpt-6.2-sol", tc.sol},
				{"team/gpt-6.2-SOL", tc.sol}, {"gpt-6.2-sol-2026-12-01", tc.exact},
				{"gpt-6-luna", tc.luna}, {"gpt-6.3-astra", tc.astra},
				{"gpt-6.2-solar", tc.other}, {"console", tc.other},
			} {
				creditRequest(t, f, quotaKey, model.name, 200)
				used += model.rate
				items, _ := listedKeys(t, f)
				if len(items) != 1 || items[0].TokensUsed != used || items[0].WeeklyTokensUsed != used {
					t.Fatalf("%s: expected rate %d, cumulative %d, got %+v", model.name, model.rate, used, items)
				}
			}
		})
	}
}

func creditWire(t *testing.T, f *fixture) map[string]json.RawMessage {
	t.Helper()
	var data struct{ Items []map[string]json.RawMessage }
	if err := json.Unmarshal([]byte(adminQuery(t, f, "keys")), &data); err != nil || len(data.Items) != 1 {
		t.Fatal(err, len(data.Items))
	}
	return data.Items[0]
}

func TestTokenQuotaInt64(t *testing.T) {
	dir := t.TempDir()
	var tokens atomic.Int64
	serve := func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"usage":{"total_tokens":%d}}`, tokens.Load())
	}
	var id string
	t.Run("exact and durable", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, serve)
		_, csrf := listedKeys(t, f)
		for _, bad := range []string{"9223372036854775808", "9223372036.854775808B", "-1"} {
			if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": bad}, csrf); n != 400 {
				t.Fatal(bad, n)
			}
		}
		if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "tokenQuota": "9223372036854775806", "weeklyTokenQuota": int64(math.MaxInt64)}, csrf); n != 200 {
			t.Fatal(n)
		}
		row := creditWire(t, f)
		if string(row["tokenQuota"]) != `"9223372036854775806"` || string(row["weeklyTokenQuota"]) != `"9223372036854775807"` {
			t.Fatal(string(row["tokenQuota"]), string(row["weeklyTokenQuota"]))
		}
		if err := json.Unmarshal(row["id"], &id); err != nil {
			t.Fatal(err)
		}
		for _, add := range []struct{ n, want int }{{2, 400}, {1, 200}, {1, 400}} {
			if n := postKeySettings(t, f, map[string]any{"id": id, "addTokens": add.n}, csrf); n != add.want {
				t.Fatal(n, add)
			}
		}
		tokens.Store(math.MaxInt64 - 1)
		creditRequest(t, f, quotaKey, "luna", 200)
		row = creditWire(t, f)
		if string(row["tokensRemaining"]) != "1" || string(row["weeklyTokensRemaining"]) != "1" {
			t.Fatal("lost low bits", string(row["tokensRemaining"]))
		}
	})
	f := startUnifiedIn(t, dir, quotaAdmin, serve)
	row := creditWire(t, f)
	if string(row["tokensUsed"]) != `"9223372036854775806"` || string(row["tokensRemaining"]) != "1" {
		t.Fatal(string(row["tokensUsed"]))
	}
	tokens.Store(math.MaxInt64)
	creditRequest(t, f, quotaKey, "astra", 200)
	creditRequest(t, f, quotaKey, "luna", 429)
	_, feed := guardFeed(t, f, `{"pageSize":2}`, true)
	check(t, feed.RowsHTML, "扣减 9,223,372,036,854,775,807 Credit · 9,223,372,036,854,775,807 Token")
	row = creditWire(t, f)
	for _, field := range []string{"tokensUsed", "weeklyTokensUsed", "tokenLimit", "weeklyTokenLimit"} {
		if strings.Trim(string(row[field]), "\"") != strconv.FormatInt(math.MaxInt64, 10) {
			t.Fatal(field, string(row[field]))
		}
	}
	db, err := sql.Open("sqlite3", filepath.Join(dir, "state", "keys.toml.usage.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var month, week int64
	if err := db.QueryRow("SELECT used,weekly_used FROM token_usage WHERE key_id=?", id).Scan(&month, &week); err != nil || month != math.MaxInt64 || week != month {
		t.Fatal(month, week, err)
	}
}
