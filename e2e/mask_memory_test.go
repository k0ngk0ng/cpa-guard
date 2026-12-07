package e2e

import (
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMaskDoesNotSpoolRawRequests(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		t.Run(fmt.Sprint(chunked), func(t *testing.T) {
			var f *fixture
			f = startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
				files, err := filepath.Glob(filepath.Join(filepath.Dir(f.configPath), "cpa-guard-*", "body"))
				if err != nil || len(files) != 0 {
					t.Error("raw masking input reached a disk spool", files, err)
				}
				body := received(r)
				if strings.Contains(body, "pA55w0rd-test-value") {
					t.Error("large request was not masked")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"ok":true}`)
			}, true, "", "", "MEMORY_BODY_BYTES=0")
			body := `{"model":"alias","input":"` + strings.Repeat("z", 16<<10) + ` DB_PASSWORD=pA55w0rd-test-value"}`
			req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer memory-only-key")
			if chunked {
				req.ContentLength = -1
				req.GetBody = nil
			}
			res, err := (&http.Client{Timeout: 15 * time.Second}).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			data, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != 200 {
				t.Fatal(res.StatusCode, string(data), err)
			}
		})
	}
}
