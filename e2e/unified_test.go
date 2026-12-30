package e2e

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func startUnified(t *testing.T, text string, serve http.HandlerFunc, extraEnv ...string) *fixture {
	t.Helper()
	return startUnifiedIn(t, t.TempDir(), text, serve, extraEnv...)
}

func startUnifiedIn(t *testing.T, dir, text string, serve http.HandlerFunc, extraEnv ...string) *fixture {
	t.Helper()
	f := &fixture{}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		serve(w, r)
	}))
	t.Cleanup(origin.Close)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	f.url = "http://" + address
	f.configPath = filepath.Join(dir, "config.toml")
	var document map[string]any
	if _, err := toml.Decode(text, &document); err != nil {
		t.Fatal(err)
	}
	guard, _ := document["guard"].(map[string]any)
	if guard == nil {
		guard = map[string]any{}
		document["guard"] = guard
	}
	guard["listen_addr"], guard["upstream_url"], guard["body_dir"] = address, origin.URL, dir
	var encoded bytes.Buffer
	if err := toml.NewEncoder(&encoded).Encode(document); err != nil {
		t.Fatal(err)
	}
	text = encoded.String()
	writeUnified(t, f, text)
	for _, name := range []string{"mask.json", "model-acl.toml"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("broken legacy file"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"))
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CONFIG_FILE=", "LISTEN_ADDR=invalid-legacy-listener", "UPSTREAM_URL=broken", "MASK_ENABLED=invalid", "PAGOR_MASK_SEED=", "MODEL_ACL_FILE=missing", "MASK_CONFIG_FILE=missing", "MAX_ATTEMPTS=broken")
	cmd.Env = append(cmd.Env, extraEnv...)
	f.logPath = filepath.Join(dir, "stderr.log")
	stderr, err := os.Create(f.logPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { stderr.Close() })
	cmd.Stdout = io.Discard
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill()
		cmd.Wait()
		raw, _ := os.ReadFile(f.logPath)
		for _, private := range []string{"DATA RACE", "unified-seed-with-at-least-thirty-two-bytes", "mask-selected-key", term, email} {
			if strings.Contains(string(raw), private) {
				t.Error("unified configuration leaked data or raced", private)
			}
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		res, err := (&http.Client{Timeout: time.Second}).Get(f.url + "/healthz")
		if err == nil {
			res.Body.Close()
			if res.StatusCode == 200 {
				return f
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	raw, _ := os.ReadFile(f.logPath)
	t.Fatal("unified configuration failed to start", string(raw))
	return nil
}

func writeUnified(t *testing.T, f *fixture, text string) {
	t.Helper()
	path := f.configPath + ".next"
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, f.configPath); err != nil {
		t.Fatal(err)
	}
}

const unifiedMask = `[mask]
enabled = true
seed = "unified-seed-with-at-least-thirty-two-bytes"
allow_keys = ["mask-selected-key"]
[mask.policy]
words = ["夜莺计划"]
ignore_case = true
`

func TestUnifiedMaskKeySelectionAndPrecedence(t *testing.T) {
	seen := make(chan string, 16)
	f := startUnified(t, unifiedMask, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	for _, tc := range []struct {
		header, key string
		masked      bool
	}{
		{"Authorization", "Bearer mask-selected-key", true},
		{"X-Api-Key", "mask-selected-key", true},
		{"X-Goog-Api-Key", "mask-selected-key", true},
		{"Authorization", "Bearer normal-key", false},
		{"Authorization", "Bearer MASK-SELECTED-KEY", false},
	} {
		n, out := send(t, f, "/v1/responses", `{"model":"alias","input":"夜莺计划"}`, tc.header, tc.key)
		if n != 200 || !strings.Contains(out, term) {
			t.Fatal(n, out)
		}
		wire := <-seen
		if strings.Contains(wire, term) == tc.masked || tokenPattern.MatchString(wire) != tc.masked {
			t.Fatal("incorrect per-key masking", tc.header, tc.masked, wire)
		}
	}
	for _, headers := range []map[string]string{
		{},
		{"Authorization": "Bearer mask-selected-key", "X-Api-Key": "normal-key"},
		{"Authorization": "Basic mask-selected-key"},
	} {
		req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划"}`))
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatal("mask added credential validation", res.StatusCode)
		}
	}
	n, _ := send(t, f, "/v1/responses?key=normal-key", `{}`, "Authorization", "Bearer mask-selected-key")
	if n != 200 || f.requests.Load() != 9 {
		t.Fatal("query credential bypassed key selection", n, f.requests.Load())
	}
}

func TestUnifiedUnselectedKeyKeepsNormalProxy(t *testing.T) {
	seen := make(chan string, 2)
	f := startUnified(t, unifiedMask, func(w http.ResponseWriter, r *http.Request) {
		seen <- received(r)
		w.Header().Set("Content-Type", "text/plain")
		fmt.Fprint(w, "original-upstream-response")
	})
	input := strings.Repeat("z", (8<<20)+1)
	n, out := send(t, f, "/v1/custom-endpoint", input, "Authorization", "Bearer normal-key")
	if n != 200 || out != "original-upstream-response" || <-seen != input {
		t.Fatal("non-selected request inherited masking route/body restrictions", n)
	}
	n, _ = send(t, f, "/v1/custom-endpoint", `{}`, "Authorization", "Bearer mask-selected-key")
	if n != 200 || f.requests.Load() != 2 || <-seen != `{}` {
		t.Fatal("selected request was blocked by mask route checks", n)
	}
}

func TestUnifiedMaskHotReload(t *testing.T) {
	seen := make(chan string, 16)
	f := startUnified(t, unifiedMask, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	raw, _ := os.ReadFile(f.configPath)
	updated := strings.ReplaceAll(string(raw), "mask-selected-key", "next-selected-key")
	updated = strings.ReplaceAll(updated, "夜莺计划", "银杏工程")
	writeUnified(t, f, updated)
	for _, tc := range []struct {
		key    string
		masked bool
	}{{"next-selected-key", true}, {"mask-selected-key", false}} {
		n, out := send(t, f, "/v1/responses", `{"model":"alias","input":"银杏工程"}`, "Authorization", "Bearer "+tc.key)
		wire := <-seen
		if n != 200 || !strings.Contains(out, "银杏工程") || strings.Contains(wire, "银杏工程") == tc.masked {
			t.Fatal("keywords/key list did not reload", n, wire)
		}
	}
	for _, invalid := range []string{updated + "\nunknown_option = true\n", strings.ReplaceAll(updated, "next-selected-key", "bad key"), "[mask"} {
		writeUnified(t, f, invalid)
		n, _ := send(t, f, "/v1/responses", `{"model":"alias","input":"银杏工程"}`, "Authorization", "Bearer next-selected-key")
		if wire := <-seen; n != 200 || strings.Contains(wire, "银杏工程") {
			t.Fatal("invalid unified edit discarded last valid policy", n, wire)
		}
	}
}

func TestUnifiedMaskWildcardAndEmptySelection(t *testing.T) {
	for _, tc := range []struct {
		keys   string
		masked bool
	}{{`[]`, false}, {`["*"]`, true}, {"", true}} {
		t.Run(tc.keys, func(t *testing.T) {
			text := strings.ReplaceAll(unifiedMask, `allow_keys = ["mask-selected-key"]`, "allow_keys = "+tc.keys)
			if tc.keys == "" {
				text = strings.ReplaceAll(text, "allow_keys = \n", "")
			}
			seen := make(chan string, 1)
			f := startUnified(t, text, func(w http.ResponseWriter, r *http.Request) {
				body := received(r)
				seen <- body
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, body)
			})
			n, _ := send(t, f, "/v1/responses", `{"input":"夜莺计划"}`, "Authorization", "Bearer normal-key")
			if wire := <-seen; n != 200 || strings.Contains(wire, term) == tc.masked {
				t.Fatal("wildcard/empty/omitted selection changed semantics", n, wire)
			}
		})
	}
}

func TestUnifiedACLAndRetryRemainIndependent(t *testing.T) {
	text := `[retry]
max_attempts = 2
initial_backoff_ms = 0
max_backoff_ms = 0
allow_keys = ["retry-key"]
[models."blocked-model"]
allow_keys = ["model-owner"]
` + unifiedMask
	f := startUnified(t, text, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		fmt.Fprint(w, `{}`)
	})
	for _, tc := range []struct {
		key, model string
		requests   int32
		status     int
	}{
		{"normal-key", "alias", 1, 503},
		{"retry-key", "alias", 2, 503},
		{"mask-selected-key", "blocked-model", 0, 403},
		{"model-owner", "blocked-model", 1, 503},
	} {
		before := f.requests.Load()
		n, _ := send(t, f, "/v1/responses", fmt.Sprintf(`{"model":%q,"input":"hello"}`, tc.model), "Authorization", "Bearer "+tc.key)
		if n != tc.status || f.requests.Load()-before != tc.requests {
			t.Fatal("mask selection changed model/retry rights", tc, n, f.requests.Load()-before)
		}
	}
}

func TestUnifiedConfigValidationCLI(t *testing.T) {
	cases := []struct {
		name, text string
		valid      bool
	}{
		{"minimal", `[mask]
enabled = false`, true},
		{"seed-disabled", `[mask]
enabled = false
seed = "short"`, true},
		{"unknown", "secret_unknown_key = 'private-config-value'", false},
		{"duplicate", "[guard]\napp_port=8217\napp_port=8218", false},
		{"type", "[mask]\nenabled='true'", false},
		{"seed-required", "[mask]\nenabled=true", false},
		{"bad-mask-key", "[mask]\nallow_keys=['bad key']", false},
		{"bad-model-key", "[models.alias]\nallow_keys=['bad key']", false},
		{"missing-model-keys", "[models.alias]", false},
		{"mixed-acl", "[legacy_acl]\nkey=['alias']\n[models.alias]\nallow_keys=['key']", false},
		{"attempt-limit", "[retry]\nmax_attempts=501", false},
		{"duration-overflow", "[retry]\nmax_elapsed_ms=9223372036854775807", false},
		{"non-finite", "[retry]\nbackoff_jitter=nan", false},
		{"negative", "[guard]\nmax_body_bytes=-1", false},
		{"timezone", "[guard]\ntimezone='America/New_York'", true},
		{"invalid timezone", "[guard]\ntimezone='Unknown/Nowhere'", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Getenv("CPA_GUARD_TEST_BINARY"), "-check-config")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CONFIG_FILE=", "PAGOR_MASK_SEED=", "MASK_ENABLED=false")
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.valid || ctx.Err() != nil || strings.Contains(string(out), "private-config-value") {
				t.Fatal("wrong configuration validation result", tc.valid, err, string(out))
			}
		})
	}
}

func TestUnifiedConfigExplicitPathAndBrokenDefault(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.toml")
	if err := os.WriteFile(path, []byte("[mask]\nenabled=false"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path  string
		valid bool
	}{{path, true}, {filepath.Join(dir, "missing.toml"), false}} {
		cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-check-config")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "CONFIG_FILE="+tc.path)
		out, err := cmd.CombinedOutput()
		if (err == nil) != tc.valid {
			t.Fatal(tc.valid, err, string(out))
		}
	}
	if err := os.Symlink(filepath.Join(dir, "missing.toml"), filepath.Join(dir, "config.toml")); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-check-config")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CONFIG_FILE=")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatal("broken default unified file fell back to legacy", string(out))
	}
}

func TestUnifiedMigrationPreservesLegacySettings(t *testing.T) {
	for _, format := range []string{"toml", "json"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			aclPath := filepath.Join(dir, "model-acl."+format)
			acl := "[models.\"blocked-model\"]\nallow_keys=['model-owner']\n[retry]\nallow_keys=['retry-key']"
			if format == "json" {
				acl = `{"mask-selected-key":["alias"],"normal-key":["*"]}`
			}
			if err := os.WriteFile(aclPath, []byte(acl), 0600); err != nil {
				t.Fatal(err)
			}
			maskPath := filepath.Join(dir, "mask.json")
			maskText := `{"mask_key_env":"PM_MIGRATE_SEED","admin_key_env":"PM_MIGRATE_ADMIN","allow_keys":["mask-selected-key"],"policy":{"words":["夜莺计划"],"ignore_case":true}}`
			if err := os.WriteFile(maskPath, []byte(maskText), 0600); err != nil {
				t.Fatal(err)
			}
			seed := "migration-secret-seed-at-least-thirty-two-bytes"
			cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-migrate-config", path)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CONFIG_FILE=", "MODEL_ACL_FILE="+aclPath, "MASK_CONFIG_FILE="+maskPath, "MASK_ENABLED=false", "PM_MIGRATE_SEED="+seed, "PM_MIGRATE_ADMIN=migration-admin-secret", "MAX_ATTEMPTS=2", "MAX_ELAPSED_MS=3000", "BODY_DIR=body-files", "APP_PORT=8217", "LISTEN_ADDR=", "UPSTREAM_URL=http://127.0.0.1:8317")
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), seed) || strings.Contains(string(out), "mask-selected-key") || strings.Contains(string(out), "migration-admin-secret") {
				t.Fatal("migration failed or exposed credentials", err, string(out))
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("migrated secrets file permissions", err)
			}
			var document struct {
				Guard struct {
					BodyDir string `toml:"body_dir"`
				} `toml:"guard"`
				Retry struct {
					MaxAttempts int      `toml:"max_attempts"`
					AllowKeys   []string `toml:"allow_keys"`
				} `toml:"retry"`
				Mask struct {
					Enabled  bool   `toml:"enabled"`
					Seed     string `toml:"seed"`
					AdminKey string `toml:"admin_key"`
				} `toml:"mask"`
			}
			if _, err := toml.Decode(string(data), &document); err != nil || document.Mask.Enabled || document.Mask.Seed != seed || document.Mask.AdminKey != "migration-admin-secret" || document.Retry.MaxAttempts != 2 || document.Guard.BodyDir != filepath.Join(dir, "body-files") {
				t.Fatal("legacy settings were not preserved", err)
			}
			if format == "toml" && (len(document.Retry.AllowKeys) != 1 || document.Retry.AllowKeys[0] != "retry-key") {
				t.Fatal("retry key rights changed during migration")
			}
			cmd = exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-migrate-config", path)
			cmd.Dir = dir
			if _, err := cmd.CombinedOutput(); err == nil {
				t.Fatal("migration overwrote an existing configuration")
			}
			preserved, _ := os.ReadFile(path)
			if !bytes.Equal(data, preserved) {
				t.Fatal("failed migration modified the existing file")
			}
			var enabled map[string]any
			if _, err := toml.Decode(string(data), &enabled); err != nil {
				t.Fatal(err)
			}
			enabled["mask"].(map[string]any)["enabled"] = true
			var activated bytes.Buffer
			if err := toml.NewEncoder(&activated).Encode(enabled); err != nil {
				t.Fatal(err)
			}
			text := activated.String()
			seen := make(chan string, 4)
			f := startUnified(t, text, func(w http.ResponseWriter, r *http.Request) {
				body := received(r)
				seen <- body
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, body)
			})
			n, restored := send(t, f, "/v1/responses", `{"model":"alias","input":"夜莺计划"}`, "Authorization", "Bearer mask-selected-key")
			if n != 200 || !strings.Contains(restored, term) || strings.Contains(<-seen, term) {
				t.Fatal("migrated configuration did not mask/restore", n, restored)
			}
			n, _ = send(t, f, "/v1/responses", `{"model":"alias","input":"hello"}`, "Authorization", "Bearer unknown-key")
			if format == "json" && n != 401 || format == "toml" && n != 200 {
				t.Fatal("unknown-key ACL semantics changed during migration", format, n)
			}
			if n == 200 {
				<-seen
			}
		})
	}
}

func TestUnifiedMigrationPreservesEmptyPermissions(t *testing.T) {
	for _, format := range []string{"toml", "json"} {
		t.Run(format, func(t *testing.T) {
			dir := t.TempDir()
			acl := "[retry]\nallow_keys=[]\n[models]"
			if format == "json" {
				acl = "{}"
			}
			aclPath := filepath.Join(dir, "acl."+format)
			if err := os.WriteFile(aclPath, []byte(acl), 0600); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "config.toml")
			cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-migrate-config", path)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "CONFIG_FILE=", "MODEL_ACL_FILE="+aclPath, "MASK_CONFIG_FILE=", "MASK_ENABLED=false")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatal(err, string(out))
			}
			data, _ := os.ReadFile(path)
			var migrated map[string]any
			metadata, err := toml.Decode(string(data), &migrated)
			if err != nil {
				t.Fatal(err)
			}
			if format == "toml" && (!metadata.IsDefined("models") || !metadata.IsDefined("retry", "allow_keys") || len(migrated["retry"].(map[string]any)["allow_keys"].([]any)) != 0) {
				t.Fatal("empty model/retry lists lost during migration")
			}
			if format == "json" && !metadata.IsDefined("legacy_acl") {
				t.Fatal("deny-all legacy ACL was removed during migration")
			}
		})
	}
}

func TestUnifiedHealthURLAndExplicitSecretSource(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[guard]\napp_port=9188\n[mask]\nenabled=false"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-health-url")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CONFIG_FILE=", "APP_PORT=8217")
	out, err := cmd.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "http://127.0.0.1:9188/healthz" {
		t.Fatal("health URL ignored unified port", err, string(out))
	}
	if err := os.WriteFile(path, []byte("[mask]\nenabled=true"), 0600); err != nil {
		t.Fatal(err)
	}
	cmd = exec.Command(os.Getenv("CPA_GUARD_TEST_BINARY"), "-check-config")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "CONFIG_FILE=", "PAGOR_MASK_SEED=unified-seed-with-at-least-thirty-two-bytes")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatal("implicit legacy seed filled an omitted unified secret", string(out))
	}
}

func TestUnifiedInFlightRequestKeepsMaskSnapshot(t *testing.T) {
	seen := make(chan string, 1)
	f := startUnified(t, unifiedMask, func(w http.ResponseWriter, r *http.Request) {
		body := received(r)
		seen <- body
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	connection, err := net.DialTimeout("tcp", strings.TrimPrefix(f.url, "http://"), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	connection.SetDeadline(time.Now().Add(5 * time.Second))
	body := `{"model":"alias","input":"夜莺计划"}`
	fmt.Fprintf(connection, "POST /v1/responses HTTP/1.1\r\nHost: localhost\r\nAuthorization: Bearer mask-selected-key\r\nContent-Type: application/json\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n", len(body))
	reader := bufio.NewReader(connection)
	interim, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	interim.Body.Close()
	if interim.StatusCode != 100 {
		t.Fatal("guard read the body before selecting its configuration", interim.StatusCode)
	}
	before, _ := os.ReadFile(f.configPath)
	updated := strings.ReplaceAll(string(before), "mask-selected-key", "next-selected-key")
	updated = strings.ReplaceAll(updated, term, "银杏工程")
	writeUnified(t, f, updated)
	if _, err := io.WriteString(connection, body); err != nil {
		t.Fatal(err)
	}
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	out, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 || !strings.Contains(string(out), term) {
		t.Fatal("in-flight request lost its original policy", err, response.StatusCode)
	}
	if wire := <-seen; strings.Contains(wire, term) || !tokenPattern.MatchString(wire) {
		t.Fatal("configuration reload bypassed an already selected mask", wire)
	}
}
