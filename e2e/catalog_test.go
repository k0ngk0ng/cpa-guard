package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCodexModelCatalogPreservesACLAndClientMetadata(t *testing.T) {
	config := "[models.restricted]\nallow_keys=['owner']\n[models.blocked]\nallow_keys=[]\n"
	f := startUnified(t, config, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"models":[{"slug":"restricted","context_window":200000},{"slug":"blocked"},{"slug":"public","context_window":100000}],"revision":"catalog-test"}`)
	})
	for _, tc := range []struct{ key, present, absent string }{{"owner", "restricted", "blocked"}, {"normal-key", "public", "restricted"}} {
		req, _ := http.NewRequest("GET", f.url+"/v1/models?client_version=0.74.0", nil)
		req.Header.Set("Authorization", "Bearer "+tc.key)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if res.StatusCode != 200 || !strings.Contains(string(body), tc.present) || strings.Contains(string(body), tc.absent) || strings.Contains(string(body), "blocked") || !strings.Contains(string(body), "catalog-test") || !strings.Contains(string(body), "context_window") {
			t.Fatal("native model catalog failed or bypassed ACL", tc.key, res.StatusCode, string(body))
		}
	}
	if n, _ := send(t, f, "/v1/responses", `{"model":"restricted","input":"hello"}`, "Authorization", "Bearer normal-key"); n != 403 || f.requests.Load() != 2 {
		t.Fatal("catalog compatibility changed model invocation permissions", n)
	}
	for _, query := range []string{"client_version=0.74.0&arbitrary=true", "client_version=a&client_version=b"} {
		req, _ := http.NewRequest("GET", f.url+"/v1/models?"+query, nil)
		req.Header.Set("Authorization", "Bearer normal-key")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 403 || f.requests.Load() != 2 {
			t.Fatal("unknown catalog query bypassed ACL", res.StatusCode)
		}
	}
}

func TestLegacyWhitelistSupportsNativeCatalog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "acl.json")
	if os.WriteFile(path, []byte(`{"owner":["public"]}`), 0600) != nil {
		t.Fatal("cannot write ACL fixture")
	}
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"models":[{"slug":"public","context_window":100000},{"slug":"blocked"}]}`)
	}, true, "", "", "MODEL_ACL_FILE="+path)
	req, _ := http.NewRequest("GET", f.url+"/v1/models?client_version=0.74.0", nil)
	req.Header.Set("Authorization", "Bearer owner")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || !strings.Contains(string(body), `"models"`) || !strings.Contains(string(body), "context_window") || strings.Contains(string(body), "blocked") {
		t.Fatal("legacy whitelist broke native catalog", res.StatusCode, string(body))
	}
}

func TestUnrestrictedNativeCatalogPassesThrough(t *testing.T) {
	const body = `{"models":[{"slug":"public","metadata":{"enabled":true}}]}`
	f := startUnified(t, "[models.public]\nallow_keys=['owner']", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, body)
	})
	req, _ := http.NewRequest("GET", f.url+"/v1/models?client_version=0.74.0", nil)
	req.Header.Set("Authorization", "Bearer owner")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	out, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || string(out) != body {
		t.Fatal("unrestricted catalog was unnecessarily rejected or rewritten", res.StatusCode, string(out))
	}
}
