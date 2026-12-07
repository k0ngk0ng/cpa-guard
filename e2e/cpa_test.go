package e2e

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGuardMaskRetries(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			var calls atomic.Int32
			var first string
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				wire := received(r)
				token := tokenPattern.FindString(wire)
				if token == "" || strings.Contains(wire, term) || r.Header.Get("Authorization") != "Bearer client-a-test" || r.URL.Path != "/up/v1/responses" {
					t.Error("guard forwarded an unmasked request or changed the CPA identity", wire, r.URL.Path)
					w.WriteHeader(500)
					return
				}
				if calls.Add(1) == 1 {
					first = wire
					if stream {
						w.Header().Set("Content-Type", "text/event-stream")
						fmt.Fprint(w, "data: {\"type\":\"response.failed\",\"response\":{\"error\":{\"code\":\"server_error\"}}}\n\n")
					} else {
						w.WriteHeader(503)
					}
					return
				}
				if wire != first {
					t.Error("retry changed the masked request")
				}
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: {\"type\":\"response.output_text.delta\",\"delta\":%q}\n\ndata: [DONE]\n\n", token[:9], token[9:])
				} else {
					fmt.Fprintf(w, `{"output_text":%q}`, token)
				}
			})
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(fmt.Sprintf(`{"model":"alias","input":%q,"stream":%t}`, term, stream)))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer client-a-test")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			out, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 || calls.Load() != 2 || res.Header.Get("X-Cpa-Guard-Attempts") != "2" || !strings.Contains(string(out), term) || strings.Contains(string(out), "{{") || strings.Contains(string(out), "server_error") {
				t.Fatalf("integrated round trip: status=%d calls=%d attempts=%s body=%s error=%v", res.StatusCode, calls.Load(), res.Header.Get("X-Cpa-Guard-Attempts"), out, err)
			}
		})
	}
}

func TestGuardMaskACLAndRetryKeys(t *testing.T) {
	var a, b atomic.Int32
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		if strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
			t.Error("missing inline masking", wire)
		}
		key := r.Header.Get("Authorization")
		if key == "Bearer client-a-test" {
			if a.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprintf(w, `{"output_text":%q}`, tokenPattern.FindString(wire))
			return
		}
		if key != "Bearer client-b-test" {
			t.Error("unexpected upstream credential", key)
		}
		b.Add(1)
		w.WriteHeader(503)
	}, true, "[retry]\nallow_keys = [\"client-a-test\"]\n[models.denied]\nallow_keys = []\n")
	if n, _ := send(t, f, "/v1/responses", `{"model":"denied","input":"夜莺计划"}`, "Authorization", "Bearer client-a-test"); n != 403 || f.requests.Load() != 0 {
		t.Fatal("model ACL did not reject before masking and forwarding", n)
	}
	if n, out := ask(t, f, term, "client-a-test"); n != 200 || !strings.Contains(out, term) || a.Load() != 2 {
		t.Fatal("allowed retry key lost its policy", n, out, a.Load())
	}
	if n, _ := ask(t, f, term, "client-b-test"); n != 503 || b.Load() != 1 {
		t.Fatal("other key retried or changed identity", n, b.Load())
	}
}

func TestGuardWithoutMask(t *testing.T) {
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		if r.URL.Path == "/up/v1/responses" && (!strings.Contains(wire, term) || r.Header.Get("Authorization") != "Bearer original-cpa-key") {
			t.Error("disabled mask changed the request", wire)
		}
		fmt.Fprintf(w, `{"output_text":%q}`, term)
	}, false, "")
	if n, out := ask(t, f, term, "original-cpa-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal(n, out)
	}
}

func TestGuardMaskFilteredModels(t *testing.T) {
	f := startGuard(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/up/v1/models" || r.Header.Get("Authorization") != "Bearer client-a-test" {
			t.Error("model listing identity changed")
		}
		fmt.Fprint(w, `{"object":"list","data":[{"id":"alias"},{"id":"denied"}]}`)
	}, true, "[models.denied]\nallow_keys = []\n")
	req, _ := http.NewRequest("GET", f.url+"/v1/models", nil)
	req.Header.Set("Authorization", "Bearer client-a-test")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(out), "alias") || strings.Contains(string(out), "denied") {
		t.Fatal("mask bypassed model filtering", res.StatusCode, string(out))
	}
}

func TestGuardMaskModelListBodyIsRejected(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("model listing forwarded an uninspected request body")
		fmt.Fprint(w, `{}`)
	})
	for _, path := range []string{"/v1/models", "/v1beta/models"} {
		req, _ := http.NewRequest("GET", f.url+path, strings.NewReader(term))
		req.Header.Set("Authorization", "Bearer client-a-test")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 400 || f.requests.Load() != 0 {
			t.Fatal("model list body was not rejected", res.StatusCode, f.requests.Load())
		}
	}
}
