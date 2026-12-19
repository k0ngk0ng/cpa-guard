package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var packages = map[string]string{".": "main", "internal/session": "session", "internal/mask": "mask", "internal/mask/guard": "guard", "internal/mask/guard/coreml": "coreml", "internal/magpie/redact": "redact", "internal/magpie/lazyre": "lazyre", "internal/magpie/pii": "pii", "internal/lint": "main", "e2e": "e2e"}
var filename = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*\.go$`)

func hasProseComments(file *ast.File) bool {
	for _, group := range file.Comments {
		for _, comment := range group.List {
			value := comment.Text
			if strings.HasPrefix(value, "//go:build ") || strings.HasPrefix(value, "//go:embed ") || value == "//go:noescape" {
				continue
			}
			if strings.HasPrefix(value, "/*") && strings.Contains(value, "#cgo") {
				continue
			}
			return true
		}
	}
	return false
}

func inspect(path string) error {
	raw, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	name := filepath.Base(path)
	if !filename.MatchString(name) || strings.HasSuffix(name, "_test.go") && dir != "." && dir != "e2e" || dir == "e2e" && !strings.HasSuffix(name, "_test.go") {
		return fmt.Errorf("%s: invalid source name or test location", path)
	}
	f, e := parser.ParseFile(token.NewFileSet(), path, raw, parser.ParseComments)
	if e != nil {
		return e
	}
	if packages[dir] != f.Name.Name || hasProseComments(f) {
		return fmt.Errorf("%s: invalid package location or source comment", path)
	}
	formatted, e := format.Source(raw)
	if e != nil || !bytes.Equal(formatted, raw) {
		return fmt.Errorf("%s: run gofmt", path)
	}
	for _, spec := range f.Imports {
		if spec.Path.Value == `"os/exec"` && dir != "e2e" {
			return fmt.Errorf("%s: child processes are only allowed in E2E tests", path)
		}
	}
	if strings.HasPrefix(dir, "internal/mask") || dir == "internal/session" {
		var listener bool
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Listen", "ListenPacket", "ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS":
					listener = true
				}
			}
			return true
		})
		if listener {
			return fmt.Errorf("%s: use the existing guard listener", path)
		}
	}
	var bad string
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Obj != nil && id.Name != "_" && strings.Contains(id.Name, "_") {
			bad = id.Name
		}
		return true
	})
	if bad != "" {
		return fmt.Errorf("%s: use Go mixed caps for %s", path, bad)
	}
	return nil
}

func inspectAssembly(path string) error {
	if filepath.ToSlash(filepath.Dir(path)) != "internal/mask/guard" || !regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*\.s$`).MatchString(filepath.Base(path)) {
		return fmt.Errorf("%s: invalid assembly location or filename", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if bytes.Contains(raw, []byte("//")) || bytes.Contains(raw, []byte("/*")) {
		return fmt.Errorf("%s: assembly comments are forbidden", path)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "TEXT ") && !regexp.MustCompile(`^TEXT [ ]*·[a-z][A-Za-z0-9]*\(SB\)`).MatchString(strings.TrimSpace(line)) {
			return fmt.Errorf("%s: assembly symbols must use mixed caps", path)
		}
	}
	return nil
}

func run() error {
	return filepath.WalkDir(".", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bin" || d.Name() == "artifacts" || d.Name() == "models" || d.Name() == "dist" || d.Name() == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) == ".go" {
			return inspect(path)
		}
		if filepath.Ext(path) == ".s" {
			return inspectAssembly(path)
		}
		return nil
	})
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
