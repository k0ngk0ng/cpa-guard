package e2e

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestUnifiedInstallerPreservesConfiguration(t *testing.T) {
	for _, mode := range []string{"fresh", "unified", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			base := filepath.Join(dir, "user", "cpa-guard")
			tools := filepath.Join(dir, "tools")
			downloads := filepath.Join(dir, "downloads")
			for _, path := range []string{base, tools, downloads, filepath.Join(dir, "system"), filepath.Join(dir, "bin"), filepath.Join(dir, "tmp")} {
				if err := os.MkdirAll(path, 0755); err != nil {
					t.Fatal(err)
				}
			}
			original := ""
			name := "config.toml"
			if mode == "unified" {
				original = "[guard]\napp_port=9188\n[mask]\nenabled=false\nseed='installer-test-private-seed-value'\nallow_keys=[]\n"
			}
			if mode == "legacy" {
				name = ".env"
				original = "APP_PORT=9317\nUPSTREAM_URL=http://127.0.0.1:8317\nMASK_ENABLED=false\n"
			}
			if original != "" {
				if err := os.WriteFile(filepath.Join(base, name), []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			var archive bytes.Buffer
			compressed := gzip.NewWriter(&archive)
			bundle := tar.NewWriter(compressed)
			for _, entry := range []struct {
				source, target string
				mode           int64
			}{
				{os.Getenv("CPA_GUARD_TEST_BINARY"), "cpa-guard", 0755},
				{"../config.example.toml", "config.example.toml", 0644},
				{"../.env.example", ".env.example", 0644},
			} {
				data, err := os.ReadFile(entry.source)
				if err != nil {
					t.Fatal(err)
				}
				if err := bundle.WriteHeader(&tar.Header{Name: entry.target, Mode: entry.mode, Size: int64(len(data))}); err != nil {
					t.Fatal(err)
				}
				if _, err := bundle.Write(data); err != nil {
					t.Fatal(err)
				}
			}
			if err := bundle.Close(); err != nil {
				t.Fatal(err)
			}
			if err := compressed.Close(); err != nil {
				t.Fatal(err)
			}
			arch := runtime.GOARCH
			if arch == "arm64" {
				arch = "aarch64"
			}
			file := "cpa-guard_0.3.0_linux_" + arch + ".tar.gz"
			if err := os.WriteFile(filepath.Join(downloads, file), archive.Bytes(), 0600); err != nil {
				t.Fatal(err)
			}
			digest := sha256.Sum256(archive.Bytes())
			if err := os.WriteFile(filepath.Join(downloads, file+".sha256"), []byte(fmt.Sprintf("%x  %s\n", digest, file)), 0600); err != nil {
				t.Fatal(err)
			}
			stubs := map[string]string{
				"id":        "exit 0\n",
				"chown":     "exit 0\n",
				"systemctl": "printf '%s\\n' \"$*\" >> \"$INSTALL_TEST_SYSTEM_LOG\"\n",
				"runuser":   "shift 3\nexec \"$@\"\n",
				"curl":      "case \"$*\" in *healthz*) printf 200; exit 0;; esac\noutput=\nurl=\nwhile [ $# -gt 0 ]; do\ncase \"$1\" in -o) output=$2; shift 2;; https://*) url=$1; shift;; *) shift;; esac\ndone\n[ -n \"$output\" ] && [ -n \"$url\" ] || exit 1\ncp \"$INSTALL_TEST_DOWNLOADS/${url##*/}\" \"$output\"\n",
			}
			for name, body := range stubs {
				if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+body), 0755); err != nil {
					t.Fatal(err)
				}
			}
			source, err := os.ReadFile("../scripts/cpa-guard-install")
			if err != nil {
				t.Fatal(err)
			}
			script := string(source)
			script = strings.Replace(script, `HOME_DIR="/home/${APP_USER}"`, fmt.Sprintf("HOME_DIR=%q", filepath.Join(dir, "user")), 1)
			script = strings.Replace(script, `BIN_LINK="/usr/local/bin/cpa-guard"`, fmt.Sprintf("BIN_LINK=%q", filepath.Join(dir, "bin", "cpa-guard")), 1)
			unit := filepath.Join(dir, "system", "cpa-guard.service")
			script = strings.Replace(script, `UNIT_FILE="/etc/systemd/system/${SERVICE_NAME}.service"`, fmt.Sprintf("UNIT_FILE=%q", unit), 1)
			script = strings.Replace(script, `if [[ "${EUID}" -ne 0 ]]; then`, "if false; then", 1)
			script = strings.ReplaceAll(script, `"/tmp/${tarball}.XXXXXX"`, `"${TMPDIR}/${tarball}.XXXXXX"`)
			installer := filepath.Join(dir, "installer")
			if err := os.WriteFile(installer, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("bash", installer, "--version", "0.3.0")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+tools+string(os.PathListSeparator)+os.Getenv("PATH"), "INSTALL_TEST_DOWNLOADS="+downloads, "INSTALL_TEST_SYSTEM_LOG="+filepath.Join(dir, "systemctl.log"), "TMPDIR="+filepath.Join(dir, "tmp"), "HEALTH_CHECK_TIMEOUT=1")
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Contains(string(out), "installer-test-private-seed-value") {
				t.Fatal("installer failed or exposed secrets", err, string(out))
			}
			data, err := os.ReadFile(filepath.Join(base, name))
			if err != nil || original != "" && string(data) != original {
				t.Fatal("installer replaced an existing configuration", err)
			}
			installed, err := os.ReadFile(unit)
			if err != nil {
				t.Fatal(err)
			}
			usesEnvironment := strings.Contains(string(installed), "EnvironmentFile="+filepath.Join(base, ".env"))
			if usesEnvironment != (mode == "legacy") {
				t.Fatal("installer mixed legacy environment and unified configuration", mode)
			}
			if mode == "unified" && !strings.Contains(string(out), "http://127.0.0.1:9188/healthz") || mode == "legacy" && !strings.Contains(string(out), "http://127.0.0.1:9317/healthz") {
				t.Fatal("installer checked the wrong health port", string(out))
			}
		})
	}
}
