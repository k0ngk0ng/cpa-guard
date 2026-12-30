package e2e

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/websocket"
)

func assertReset(t *testing.T, body []byte, week, month time.Time) int64 {
	t.Helper()
	var out struct {
		Error struct {
			Type, Message string
			Reset         time.Time `json:"reset_at"`
			Weekly        time.Time `json:"weekly_reset_at"`
			Monthly       time.Time `json:"monthly_reset_at"`
			Retry         int64     `json:"retry_after"`
		}
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	want := month
	if week.After(month) {
		want = week
	}
	e := out.Error
	if e.Type != "cpa_guard_error" || !e.Reset.Equal(want) || !e.Weekly.Equal(week) || !e.Monthly.Equal(month) || !strings.Contains(e.Message, want.Format("2006-01-02")) || e.Retry <= 0 || e.Retry > int64(time.Until(want).Seconds())+3 || e.Retry < int64(time.Until(want).Seconds()) || bytes.Contains(body, []byte(quotaKey)) {
		t.Fatalf("wrong quota error %s, want week %v month %v", body, week, month)
	}
	return e.Retry
}

func creditRequest(t *testing.T, f *fixture, key, model string, want int) []byte {
	t.Helper()
	n, data := send(t, f, "/v1/responses", fmt.Sprintf("{\"model\":%q}", model), "Authorization", "Bearer "+key)
	if n != want {
		t.Fatal(model, n, data)
	}
	return []byte(data)
}

func TestTokenQuotaWeeklyAndMonthly(t *testing.T) {
	dir := t.TempDir()
	serve := func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"usage":{"total_tokens":5}}`) }
	var deadline time.Time
	t.Run("independent cycles", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, serve)
		_, csrf := listedKeys(t, f)
		if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "weeklyTokenQuota": 5, "tokenQuota": 10}, csrf); n != 200 {
			t.Fatal(n)
		}
		item := checkQuota(t, f, 10, 0)
		if !item.WeeklyNextResetAt.IsZero() {
			t.Fatal("creation started the clock")
		}
		catalog, _ := http.NewRequest("GET", f.url+"/v1/models", nil)
		catalog.Header.Set("Authorization", "Bearer "+quotaKey)
		response, err := http.DefaultClient.Do(catalog)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatal(response.StatusCode)
		}
		if !checkQuota(t, f, 10, 0).WeeklyNextResetAt.IsZero() {
			t.Fatal("catalog started the clock")
		}
		before := time.Now()
		creditRequest(t, f, quotaKey, "gpt-6-luna", 200)
		item = checkQuota(t, f, 10, 5)
		deadline = item.WeeklyNextResetAt
		if start := deadline.Add(-7 * 24 * time.Hour); start.Before(before.Add(-time.Second)) || start.After(time.Now()) || item.WeeklyTokensUsed != 5 || item.WeeklyTokensRemaining == nil || *item.WeeklyTokensRemaining != 0 {
			t.Fatal(item)
		}
		assertReset(t, creditRequest(t, f, quotaKey, "alias", 429), deadline, time.Time{})
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": 5, "period": "week"}, csrf); n != 200 {
			t.Fatal(n)
		}
		creditRequest(t, f, quotaKey, "alias", 200)
		item = checkQuota(t, f, 10, 10)
		if item.WeeklyTokenLimit != 10 || item.WeeklyTokenTopUp != 5 || item.TokenTopUp != 0 || item.WeeklyTokensUsed != 10 {
			t.Fatal(item)
		}
		req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+quotaKey)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		seconds := assertReset(t, data, deadline, item.NextResetAt)
		if res.StatusCode != 429 || res.Header.Get("Retry-After") != strconv.FormatInt(seconds, 10) || f.requests.Load() != 3 {
			t.Fatal(res.StatusCode, res.Header, f.requests.Load())
		}
	})
	f := startUnifiedIn(t, dir, quotaAdmin, serve)
	item := checkQuota(t, f, 10, 10)
	if !item.WeeklyNextResetAt.Equal(deadline) || item.WeeklyTokenTopUp != 5 || item.WeeklyTokensUsed != 10 {
		t.Fatal(item)
	}
	assertReset(t, creditRequest(t, f, quotaKey, "alias", 429), deadline, item.NextResetAt)
}

func TestTokenQuotaCreditAmounts(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"usage":{"total_tokens":1}}`) })
	_, csrf := listedKeys(t, f)
	for _, bad := range []any{"", "M", "1e3", "-1K", "0.0000000001B", "0.1", "9223372036854776K", "Infinity", "1.5MB", 2.5, -1} {
		if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "weeklyTokenQuota": bad}, csrf); n != 400 {
			t.Fatal("invalid amount", bad, n)
		}
	}
	if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "weeklyTokenQuota": "1.5m", "tokenQuota": "1B"}, csrf); n != 200 {
		t.Fatal(n)
	}
	item := checkQuota(t, f, 1_000_000_000, 0)
	if item.WeeklyTokenQuota != 1_500_000 {
		t.Fatal(item)
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": "250K", "period": "week"}, csrf); n != 200 {
		t.Fatal(n)
	}
	if n := postKeySettings(t, f, map[string]any{"id": item.ID, "addTokens": "1M", "period": "typo"}, csrf); n != 400 {
		t.Fatal(n)
	}
	creditRequest(t, f, quotaKey, "gpt-6.2-sol", 200)
	creditRequest(t, f, quotaKey, "gpt-6.3-astra", 200)
	creditRequest(t, f, quotaKey, "luna", 200)
	item = checkQuota(t, f, 1_000_000_000, 101)
	if item.WeeklyTokenLimit != 1_750_000 || item.WeeklyTokensUsed != 101 {
		t.Fatal(item)
	}
}

type creditPlan struct {
	ID, Name                     string
	TokenQuota, WeeklyTokenQuota int64
	Rates                        map[string]float64
}

func plans(t *testing.T, f *fixture) []creditPlan {
	t.Helper()
	var body struct{ Plans []creditPlan }
	if err := json.Unmarshal([]byte(adminQuery(t, f, "keys")), &body); err != nil {
		t.Fatal(err)
	}
	return body.Plans
}

func TestTokenQuotaSharedPlans(t *testing.T) {
	dir := t.TempDir()
	serve := func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"usage":{"total_tokens":3}}`) }
	const other = "another-credit-key"
	var id string
	t.Run("apply", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, serve)
		_, csrf := listedKeys(t, f)
		rule := map[string]any{"name": "研发组", "tokenQuota": "2M", "weeklyTokenQuota": 12, "tokenResetDay": 12, "rates": map[string]any{"sol": 2, "custom": 2}}
		save := func(token string, want int) {
			t.Helper()
			if n := postKeySettings(t, f, map[string]any{"plan": rule}, token); n != want {
				t.Fatal("save rule", n, want)
			}
		}
		save("", 403)
		save(csrf, 200)
		save(csrf, 409)
		ps := plans(t, f)
		if len(ps) != 1 || ps[0].Name != "研发组" || ps[0].TokenQuota != 2_000_000 || ps[0].Rates["sol"] != 2 {
			t.Fatal(ps)
		}
		id = ps[0].ID
		for _, k := range []string{quotaKey, other} {
			if n := postKeySettings(t, f, map[string]any{"key": k, "planId": id}, csrf); n != 200 {
				t.Fatal(n)
			}
		}
		creditRequest(t, f, quotaKey, "gpt-6.2-sol", 200)
		item := checkQuota(t, f, 2_000_000, 6)
		if item.WeeklyTokensUsed != 6 || item.PlanID != id {
			t.Fatal(item)
		}
		rule["id"] = id
		rule["rates"] = map[string]float64{"sol": 0.5}
		save(csrf, 400)
		rule["rates"] = map[string]float64{"sol": -1}
		save(csrf, 400)
		rule["rates"] = map[string]float64{"sol": 3, "custom": 2}
		rule["weeklyTokenQuota"] = 15
		save(csrf, 200)
		creditRequest(t, f, quotaKey, "sol", 200)
		item = checkQuota(t, f, 2_000_000, 15)
		assertReset(t, creditRequest(t, f, quotaKey, "alias", 429), item.WeeklyNextResetAt, time.Time{})
		creditRequest(t, f, other, "custom", 200)
		creditRequest(t, f, other, "custom", 200)
		items, _ := listedKeys(t, f)
		for _, it := range items {
			if it.WeeklyTokenQuota != 15 || it.ID != item.ID && (it.TokensUsed != 12 || it.WeeklyTokensUsed != 12) {
				t.Fatal("shared counters or stale limits", it)
			}
		}
		if n := postKeySettings(t, f, map[string]any{"deletePlan": id}, csrf); n != 409 {
			t.Fatal("deleted referenced rule", n)
		}
	})
	f := startUnifiedIn(t, dir, quotaAdmin, serve)
	if len(plans(t, f)) != 1 {
		t.Fatal("lost rule")
	}
	creditRequest(t, f, quotaKey, "sol", 429)
	creditRequest(t, f, other, "sol", 200)
	items, csrf := listedKeys(t, f)
	for _, item := range items {
		if item.PlanID != id || item.TokenResetDay != 12 {
			t.Fatal(item)
		}
		if n := postKeySettings(t, f, map[string]any{"id": item.ID, "enabled": true, "rpm": 0, "concurrency": 0, "planId": "", "tokenQuota": 100, "weeklyTokenQuota": 0}, csrf); n != 200 {
			t.Fatal(n)
		}
	}
	if n := postKeySettings(t, f, map[string]any{"deletePlan": id}, csrf); n != 200 || len(plans(t, f)) != 0 {
		t.Fatal(n)
	}
	checkQuota(t, f, 100, 15)
}

func TestTokenQuotaLegacySQLite(t *testing.T) {
	dir := t.TempDir()
	var id string
	t.Run("prepare", func(t *testing.T) {
		f := startUnifiedIn(t, dir, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {})
		item, _ := allocateQuota(t, f, 50)
		id = item.ID
	})
	path := filepath.Join(dir, "state", "keys.toml.usage.sqlite")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE token_usage(key_id TEXT PRIMARY KEY,used INTEGER NOT NULL,top_up INTEGER NOT NULL,updated_at INTEGER NOT NULL) STRICT"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO token_usage VALUES(?,7,4,?)", id, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	db.Close()
	f := startUnifiedIn(t, dir, quotaAdmin, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"usage":{"total_tokens":1}}`) })
	item := checkQuota(t, f, 54, 7)
	if item.TokenTopUp != 4 || item.WeeklyTokenQuota != 0 {
		t.Fatal(item)
	}
	creditRequest(t, f, quotaKey, "alias", 200)
	checkQuota(t, f, 54, 8)
}

func TestTokenQuotaWeeklySocket(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		server := websocket.Server{Handler: func(conn *websocket.Conn) {
			for i := 1; i <= 2; i++ {
				var message string
				if websocket.Message.Receive(conn, &message) != nil {
					return
				}
				if websocket.Message.Send(conn, fmt.Sprintf(`{"type":"response.completed","response":{"id":"r-%d","usage":{"total_tokens":1}}}`, i)) != nil {
					return
				}
			}
			var ignored string
			websocket.Message.Receive(conn, &ignored)
		}}
		server.ServeHTTP(w, r)
	})
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "weeklyTokenQuota": 100}, csrf); n != 200 {
		t.Fatal(n)
	}
	conn, reader, res := openWebSocket(t, f, "/v1/responses", quotaKey, nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	defer conn.Close()
	for i, model := range []string{"gpt-6.2-sol", "gpt-6-astra", "luna"} {
		if _, err := conn.Write(webSocketFrame(1, true, []byte(fmt.Sprintf(`{"type":"response.create","model":%q}`, model)))); err != nil {
			t.Fatal(err)
		}
		_, data := readWebSocketFrame(t, reader)
		if i < 2 {
			check(t, string(data), "response.completed")
		} else {
			items, _ := listedKeys(t, f)
			item := items[0]
			if item.WeeklyTokensUsed != 100 || item.TokenQuota != 0 || item.TokensUsed != 0 {
				t.Fatal(item)
			}
			assertReset(t, data, item.WeeklyNextResetAt, time.Time{})
		}
	}
}

func TestTokenQuotaStreamingRate(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"type\":\"response.created\",\"response\":{\"model\":\"gpt-6.2-sol\"}}\n\ndata: {\"usage\":{\"total_tokens\":2}}\n\ndata: {\"usage\":{\"total_tokens\":5}}\n\ndata: {\"usage\":{\"total_tokens\":5}}\n\n")
	})
	_, csrf := listedKeys(t, f)
	if n := postKeySettings(t, f, map[string]any{"key": quotaKey, "weeklyTokenQuota": 100, "tokenQuota": 500}, csrf); n != 200 {
		t.Fatal(n)
	}
	creditRequest(t, f, quotaKey, "remote-alias", 200)
	item := checkQuota(t, f, 500, 100)
	if item.WeeklyTokensUsed != 100 {
		t.Fatal(item)
	}
	assertReset(t, creditRequest(t, f, quotaKey, "alias", 429), item.WeeklyNextResetAt, time.Time{})
	_, data := guardFeed(t, f, `{"pageSize":2}`, true)
	check(t, data.RowsHTML, "扣减 100 Credit", "5 Token")
}

func TestTokenQuotaInterleavedSocket(t *testing.T) {
	f := startUnified(t, quotaAdmin, func(w http.ResponseWriter, r *http.Request) {
		server := websocket.Server{Handler: func(conn *websocket.Conn) {
			receive := func() {
				var message string
				if err := websocket.Message.Receive(conn, &message); err != nil {
					t.Error(err)
				}
			}
			emit := func(kind, id, model string, usage int) {
				event := fmt.Sprintf(`{"type":"response.%s","response":{"id":%q,"model":%q,"usage":{"total_tokens":%d}}}`, kind, id, model, usage)
				if err := websocket.Message.Send(conn, event); err != nil {
					t.Error(err)
				}
			}
			receive()
			emit("created", "r1", "gpt-6.3-astra", 0)
			receive()
			emit("created", "r2", "", 0)
			emit("completed", "r2", "", 3)
			emit("completed", "r1", "", 1)
			receive()
			emit("done", "r2", "", 3)
			emit("completed", "r3", "", 1)
			var ignored string
			websocket.Message.Receive(conn, &ignored)
		}}
		server.ServeHTTP(w, r)
	})
	allocateQuota(t, f, 200)
	conn, reader, res := openWebSocket(t, f, "/v1/responses", quotaKey, nil, nil)
	requireWebSocketUpgrade(t, res, 1)
	defer conn.Close()
	sendTurn := func(model string, count int) {
		if _, err := conn.Write(webSocketFrame(1, true, []byte(fmt.Sprintf(`{"type":"response.create","model":%q}`, model)))); err != nil {
			t.Fatal(err)
		}
		for range count {
			readWebSocketFrame(t, reader)
		}
	}
	sendTurn("remote-alias", 1)
	sendTurn("sol", 3)
	sendTurn("luna", 2)
	checkQuota(t, f, 200, 141)
}
