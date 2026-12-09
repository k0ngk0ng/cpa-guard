package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

type magpieCase struct {
	ID       string          `json:"id"`
	Group    string          `json:"group"`
	Path     string          `json:"path"`
	Policy   map[string]any  `json:"policy"`
	Input    json.RawMessage `json:"input"`
	Masked   json.RawMessage `json:"masked"`
	Restored json.RawMessage `json:"restored"`
	Kinds    map[string]int  `json:"kinds"`
}

var parityTokens = regexp.MustCompile(`\{\{([A-Z][A-Z_0-9]*)_[a-z2-7]{8,16}\}\}`)

func canonicalParity(t *testing.T, data []byte, tokens bool) string {
	t.Helper()
	var v any
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(&v); err != nil {
		t.Fatal("invalid parity JSON", err, string(data))
	}
	out, _ := json.Marshal(v)
	if !tokens {
		return string(out)
	}
	seen := map[string]string{}
	return parityTokens.ReplaceAllStringFunc(string(out), func(token string) string {
		if existing := seen[token]; existing != "" {
			return existing
		}
		kind := parityTokens.FindStringSubmatch(token)[1]
		value := fmt.Sprintf("{{%s_%d}}", kind, len(seen)+1)
		seen[token] = value
		return value
	})
}

func TestMagpieReferenceParity(t *testing.T) { runMagpieCorpus(t, "testdata/magpie-parity.json", "") }

func TestUnifiedMagpieReferenceParity(t *testing.T) {
	runMagpieCases(t, "testdata/magpie-parity.json", "", true)
}

func TestMagpieAttachmentReferenceParity(t *testing.T) {
	runMagpieCases(t, "testdata/magpie-attachments-parity.json", "", false)
}

func TestUnifiedMagpieAttachmentReferenceParity(t *testing.T) {
	runMagpieCases(t, "testdata/magpie-attachments-parity.json", "", true)
}

func TestAstrLinkUnifiedMagpieModelParity(t *testing.T) {
	directory := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if directory == "" {
		t.Skip("make test-model supplies the pinned weights")
	}
	runMagpieCases(t, "testdata/magpie-model-parity.json", directory, true)
}

func TestAstrLinkMagpieModelParity(t *testing.T) {
	directory := os.Getenv("PAGOR_MASK_TEST_MODEL")
	if directory == "" {
		t.Skip("make test-model supplies the pinned weights")
	}
	runMagpieCorpus(t, "testdata/magpie-model-parity.json", directory)
}

func runMagpieCorpus(t *testing.T, path, modelDirectory string) {
	t.Helper()
	runMagpieCases(t, path, modelDirectory, false)
}

func runMagpieCases(t *testing.T, path, modelDirectory string, unified bool) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var corpus struct {
		Commit        string       `json:"commit"`
		ModelRevision string       `json:"model_revision"`
		Cases         []magpieCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatal(err)
	}
	minimum := 50
	if strings.HasSuffix(path, "magpie-attachments-parity.json") {
		minimum = 4
	}
	if corpus.Commit != "609e483ffcad985a6da6674ba3574c87e0ca1489" || len(corpus.Cases) < minimum {
		t.Fatal("unverified or incomplete Magpie reference corpus")
	}
	if modelDirectory != "" && corpus.ModelRevision != "7216b6a3b897ef903d4b1ba367ae6fb95b0fa5e4" {
		t.Fatal("unverified model corpus")
	}
	cacheDirectory := t.TempDir()
	seen := make(chan []byte, 1)
	serve := func(w http.ResponseWriter, r *http.Request) {
		wire := []byte(received(r))
		seen <- wire
		w.Header().Set("Content-Type", "application/json")
		w.Write(wire)
	}
	var f *fixture
	if unified {
		f = startUnified(t, strings.Replace(unifiedMask, `["mask-selected-key"]`, `["*"]`, 1), serve)
	} else {
		f = start(t, serve)
	}
	for i, c := range corpus.Cases {
		t.Run(c.ID, func(t *testing.T) {
			settings := map[string]any{}
			if !unified {
				settings = settingsOf(t, f)
			}
			settings["policy"] = c.Policy
			if modelDirectory != "" {
				settings["local_model"] = map[string]any{"directory": modelDirectory, "mode": "strict", "min_score": 0.8, "cache_directory": cacheDirectory}
			}
			if unified {
				raw, err := os.ReadFile(f.configPath)
				if err != nil {
					t.Fatal(err)
				}
				var document map[string]any
				if _, err := toml.Decode(string(raw), &document); err != nil {
					t.Fatal(err)
				}
				settings["enabled"], settings["seed"], settings["allow_keys"] = true, "unified-seed-with-at-least-thirty-two-bytes", []string{"*"}
				document["mask"] = settings
				var encoded bytes.Buffer
				if err := toml.NewEncoder(&encoded).Encode(document); err != nil {
					t.Fatal(err)
				}
				writeUnified(t, f, encoded.String())
			} else {
				saveSettings(t, f, settings)
			}
			key := fmt.Sprintf("parity-key-%d", i)
			if c.Group != "" {
				key = c.Group
			}
			n, out := send(t, f, c.Path, string(c.Input), "Authorization", "Bearer "+key)
			if n != 200 {
				t.Errorf("Magpie accepted this request; guard returned %d: %s", n, out)
				select {
				case <-seen:
				default:
				}
				return
			}
			wire := <-seen
			if got, want := canonicalParity(t, wire, true), canonicalParity(t, c.Masked, true); got != want {
				t.Errorf("masked request differs from Magpie\nactual: %s\nreference: %s", got, want)
			}
			if got, want := canonicalParity(t, []byte(out), false), canonicalParity(t, c.Restored, false); got != want {
				t.Errorf("restoration differs from Magpie\nactual: %s\nreference: %s", got, want)
			}
			if strings.Contains(out, "\x00") {
				t.Error("invalid restoration output")
			}
		})
	}
}

func TestMagpieInterleavedStreamParity(t *testing.T) {
	raw, err := os.ReadFile("testdata/magpie-stream-parity.json")
	if err != nil {
		t.Fatal(err)
	}
	var reference struct {
		Commit  string
		Choices map[string]string
	}
	if err := json.Unmarshal(raw, &reference); err != nil {
		t.Fatal(err)
	}
	if reference.Commit != "609e483ffcad985a6da6674ba3574c87e0ca1489" {
		t.Fatal("unverified stream reference")
	}
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		token := tokenPattern.FindString(received(r))
		if len(token) < 12 {
			t.Error("missing token")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for i, part := range []string{token[:4], token[4:12], token[12:]} {
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]string{"content": part}}}})
			fmt.Fprintf(w, "data: %s\r\n\r\n", data)
			w.(http.Flusher).Flush()
			if i == 0 {
				fmt.Fprint(w, ": keepalive\n\ndata: {\"choices\":[{\"index\":1,\"delta\":{\"content\":\"parallel\"}}]}\n\n")
				w.(http.Flusher).Flush()
			}
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	n, out := send(t, f, "/v1/chat/completions", streamInput("chat", term), "Authorization", "Bearer stream-parity-key")
	if n != 200 {
		t.Fatal(n, out)
	}
	choices := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if !strings.HasPrefix(line, "data: ") {
			continue
		}
		var value struct {
			Choices []struct {
				Index int
				Delta struct{ Content string }
			}
		}
		if json.Unmarshal([]byte(line[6:]), &value) != nil {
			continue
		}
		for _, choice := range value.Choices {
			choices[fmt.Sprint(choice.Index)] += choice.Delta.Content
		}
	}
	got, _ := json.Marshal(choices)
	want, _ := json.Marshal(reference.Choices)
	if canonicalParity(t, got, true) != canonicalParity(t, want, true) {
		t.Fatal("interleaved stream differs from upstream", string(got), string(want))
	}
	if !strings.Contains(out, ": keepalive") || !strings.Contains(out, "[DONE]") {
		t.Fatal("stream lifecycle events were lost")
	}
}

func TestMagpieActionPolicy(t *testing.T) {
	for _, action := range []string{"mask", "warn", "block"} {
		t.Run(action, func(t *testing.T) {
			const value = "PRIVATE-12345678"
			f := start(t, func(w http.ResponseWriter, r *http.Request) {
				body := received(r)
				if action != "warn" && strings.Contains(body, value) {
					t.Error("custom policy was not masked")
				}
				if action == "warn" && !strings.Contains(body, value) {
					t.Error("warn changed the request")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, body)
			})
			settings := settingsOf(t, f)
			settings["policy"] = map[string]any{"rules": []any{map[string]any{"kind": "PRIVATE_CODE", "regex": "PRIVATE-[0-9]{8}"}}, "actions": map[string]string{"PRIVATE_CODE": action}}
			saveSettings(t, f, settings)
			n, out := ask(t, f, value, "policy-key")
			if n != 200 || !strings.Contains(out, value) || f.requests.Load() != 1 {
				t.Fatal(n, out, f.requests.Load())
			}
			if action == "warn" {
				logs, err := os.ReadFile(f.logPath)
				if err != nil || !strings.Contains(string(logs), `"action":"warned"`) || strings.Contains(string(logs), value) {
					t.Fatal("warning was not safely recorded", err, string(logs))
				}
			}
		})
	}
}
