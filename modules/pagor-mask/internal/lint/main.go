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
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var packages = map[string]string{"cmd/pagor-mask": "main", "internal/gateway": "gateway", "internal/guard": "guard", "internal/lint": "main", "e2e": "e2e"}
var filename = regexp.MustCompile(`^[a-z][a-z0-9]*(_[a-z0-9]+)*\.go$`)

func inspect(path string) error {
	raw, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	dir := filepath.ToSlash(filepath.Dir(path))
	name := filepath.Base(path)
	if !filename.MatchString(name) || strings.HasSuffix(name, "_test.go") != (dir == "e2e") {
		return fmt.Errorf("%s: invalid source name or test location", path)
	}
	f, e := parser.ParseFile(token.NewFileSet(), path, raw, parser.ParseComments)
	if e != nil {
		return e
	}
	if packages[dir] != f.Name.Name || len(f.Comments) > 0 {
		return fmt.Errorf("%s: invalid package location or source comment", path)
	}
	formatted, e := format.Source(raw)
	if e != nil || !bytes.Equal(formatted, raw) {
		return fmt.Errorf("%s: run gofmt", path)
	}
	var bad string
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && id.Name != "_" && strings.Contains(id.Name, "_") {
			bad = id.Name
		}
		return true
	})
	if bad != "" {
		return fmt.Errorf("%s: use Go mixed caps for %s", path, bad)
	}
	return nil
}

func run() error {
	modules, e := exec.Command("go", "list", "-m", "all").Output()
	if e != nil {
		return e
	}
	if len(strings.Fields(string(modules))) != 1 {
		return fmt.Errorf("service must build with the Go standard library")
	}
	return filepath.WalkDir(".", func(path string, d fs.DirEntry, e error) error {
		if e != nil {
			return e
		}
		if d.IsDir() {
			if path != "." && (strings.HasPrefix(d.Name(), ".") || d.Name() == "bin" || d.Name() == "artifacts") {
				return filepath.SkipDir
			}
			return nil
		}
		if filepath.Ext(path) == ".go" {
			return inspect(path)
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
