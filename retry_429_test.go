package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRetry429HTTP(t *testing.T) {
	for _, tc := range []struct {
		name, enabled, statuses string
		disabled, exhaust       bool
		want                    int
	}{
		{"default_on", "", "", false, false, 2},
		{"independent_of_50x", "true", "500,502,503,504", false, false, 2},
		{"off", "false", "", false, false, 1},
		{"off_overrides_status_list", "false", "429,503", false, false, 1},
		{"key_disabled", "true", "", true, false, 1},
		{"exhausted", "true", "", false, true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("RETRY_429_ENABLED", tc.enabled)
			t.Setenv("RETRY_STATUSES", tc.statuses)
			loaded, err := loadConfig()
			if err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != "request" {
					t.Error("body changed")
				}
				n := calls.Add(1)
				if n == 1 || tc.exhaust {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(429)
					io.WriteString(w, "limited")
					return
				}
				io.WriteString(w, "ok")
			}))
			defer upstream.Close()
			cfg := testConfig(t, upstream.URL)
			cfg.RetryStatuses = loaded.RetryStatuses
			cfg.Retry429Enabled = loaded.Retry429Enabled
			cfg.MaxAttempts = 3
			if tc.disabled {
				cfg.RetryKeys = map[string]bool{}
			}
			guard := httptest.NewServer(newProxy(cfg))
			defer guard.Close()
			response, err := http.Post(guard.URL+"/v1/responses", "application/json", strings.NewReader("request"))
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			status, wantBody := 429, `{"error":{"message":"Too Many Requests","type":"cpa_guard_error"}}`
			if tc.want == 2 {
				status, wantBody = 200, "ok"
			}
			if int(calls.Load()) != tc.want || response.StatusCode != status || string(body) != wantBody {
				t.Fatalf("attempts=%d status=%d body=%s", calls.Load(), response.StatusCode, body)
			}
		})
	}
}
