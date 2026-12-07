package e2e

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMaskDefaultConfigAndCredentialPassthrough(t *testing.T) {
	for _, header := range []string{"Authorization", "X-Api-Key", "X-Goog-Api-Key"} {
		t.Run(header, func(t *testing.T) {
			const key = "not-configured-in-any-mask-client-list"
			value := key
			if header == "Authorization" {
				value = "Bearer " + key
			}
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				wire := received(r)
				if r.Header.Get(header) != value || strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
					t.Error("default mask changed the credential or exposed the request", r.Header.Get(header), wire)
				}
				fmt.Fprintf(w, `{"output_text":%q}`, tokenPattern.FindString(wire))
			})
			n, out := send(t, f, "/v1/responses", `{"model":"alias","input":"夜莺计划"}`, header, value)
			if n != 200 || !strings.Contains(out, term) || f.requests.Load() != 1 {
				t.Fatal("default mask needs extra key configuration", n, out, f.requests.Load())
			}
		})
	}
}

func TestMaskLeavesCredentialValidationToCPA(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer unknown-to-cpa" || strings.Contains(received(r), term) {
			t.Error("original credential was not forwarded with masked content")
		}
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":"invalid upstream credential"}`)
	})
	if n, _ := ask(t, f, term, "unknown-to-cpa"); n != 401 || f.requests.Load() != 1 {
		t.Fatal("mask attempted to validate the CPA key locally", n, f.requests.Load())
	}
}

func TestMaskConcurrentCredentialIsolation(t *testing.T) {
	var mu sync.Mutex
	tokens := map[string]string{}
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Authorization")
		token := tokenPattern.FindString(received(r))
		mu.Lock()
		previous := tokens[key]
		tokens[key] = token
		mu.Unlock()
		if token == "" || previous != "" && previous != token {
			t.Error("credential mapping was unstable")
		}
		fmt.Fprintf(w, `{"output_text":%q}`, token)
	})
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 2; j++ {
				if n, out := ask(t, f, term, fmt.Sprintf("dynamic-key-%d", i)); n != 200 || !strings.Contains(out, term) {
					t.Error("concurrent credential failed", n, out)
				}
			}
		}(i)
	}
	wg.Wait()
	mu.Lock()
	defer mu.Unlock()
	unique := map[string]bool{}
	for _, token := range tokens {
		unique[token] = true
	}
	if len(tokens) != 16 || len(unique) != 16 {
		t.Fatal("credentials shared masking mappings", len(tokens), len(unique))
	}
}

func TestMaskConfigStartupFailures(t *testing.T) {
	for _, name := range []string{"invalid-default", "broken-default", "explicit-missing", "missing-seed"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "mask.json")
			override := ""
			seed := "mock-seed-with-at-least-thirty-two-bytes"
			switch name {
			case "invalid-default":
				if err := os.WriteFile(path, []byte(`{"policy":`), 0600); err != nil {
					t.Fatal(err)
				}
			case "broken-default":
				if err := os.Symlink(filepath.Join(dir, "missing.json"), path); err != nil {
					t.Fatal(err)
				}
			case "explicit-missing":
				override = filepath.Join(dir, "missing.json")
			case "missing-seed":
				seed = ""
				if err := os.WriteFile(path, []byte(`{"policy":{}}`), 0600); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Getenv("CPA_GUARD_TEST_BINARY"))
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "LISTEN_ADDR=127.0.0.1:0", "MASK_CONFIG_FILE="+override, "MODEL_ACL_FILE=", "PAGOR_MASK_SEED="+seed, "MASK_ENABLED=true")
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil || err == nil || !strings.Contains(string(out), "configuration error:") {
				t.Fatalf("invalid masking configuration did not prevent startup: error=%v output=%s", err, out)
			}
		})
	}
}

func TestMaskConfigExplicitOverride(t *testing.T) {
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		wire := received(r)
		if strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
			t.Error("explicit mask path was ignored", wire)
		}
		fmt.Fprintf(w, `{"output_text":%q}`, tokenPattern.FindString(wire))
	}, true, "", "custom-mask.json")
	if n, out := ask(t, f, term, "arbitrary-cpa-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal("explicit path failed", n, out)
	}
}

func TestMaskCredentialCacheEviction(t *testing.T) {
	var saved string
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		token := tokenPattern.FindString(received(r))
		if saved == "" {
			saved = token
		}
		if token != "" && token != saved {
			t.Error("reconstructed mapping changed its placeholder")
		}
		fmt.Fprintf(w, `{"output_text":%q}`, saved)
	})
	if n, out := ask(t, f, term, "first-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal(n, out)
	}
	for i := 0; i < 256; i++ {
		if n, out := ask(t, f, "continue", fmt.Sprintf("cache-key-%d", i)); n != 200 || strings.Contains(out, term) {
			t.Fatal("cache disclosed another credential's mapping", n, out)
		}
	}
	if n, out := ask(t, f, "continue", "first-key"); n != 200 || strings.Contains(out, term) {
		t.Fatal("old credential mapping was not evicted", n, out)
	}
	if n, out := ask(t, f, term, "first-key"); n != 200 || !strings.Contains(out, term) {
		t.Fatal("original history could not rebuild its mapping", n, out)
	}
}

func TestMaskExplicitEnableSwitch(t *testing.T) {
	for _, value := range []string{"", "false", "0"} {
		t.Run("disabled="+value, func(t *testing.T) {
			f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
				if !strings.Contains(received(r), term) {
					t.Error("disabled masking changed the request")
				}
				fmt.Fprintf(w, `{"output_text":%q}`, term)
			}, true, "", "", "MASK_ENABLED="+value)
			if n, out := ask(t, f, term, "existing-key"); n != 200 || !strings.Contains(out, term) {
				t.Fatal(n, out)
			}
		})
	}
}

func TestMaskDisabledIgnoresConfiguration(t *testing.T) {
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(received(r), term) {
			t.Error("disabled mask was applied")
		}
		fmt.Fprint(w, `{}`)
	}, true, "", "", "MASK_ENABLED=false", "MASK_CONFIG_FILE=/nonexistent-mask.json", "PAGOR_MASK_SEED=")
	if n, _ := ask(t, f, term, "existing-key"); n != 200 {
		t.Fatal(n)
	}
}

func TestMaskEnabledRequiresConfiguration(t *testing.T) {
	for _, value := range []string{"true", "invalid-value"} {
		t.Run(value, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Getenv("CPA_GUARD_TEST_BINARY"))
			cmd.Dir = t.TempDir()
			cmd.Env = append(os.Environ(), "LISTEN_ADDR=127.0.0.1:0", "MODEL_ACL_FILE=", "MASK_CONFIG_FILE=", "MASK_ENABLED="+value)
			out, err := cmd.CombinedOutput()
			if ctx.Err() != nil || err == nil || !strings.Contains(string(out), "configuration error:") {
				t.Fatal("enabled mask or malformed switch did not fail safely", err, string(out))
			}
		})
	}
}
