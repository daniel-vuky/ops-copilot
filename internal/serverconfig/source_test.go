package serverconfig_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// configPath is the import path of the process configuration.
const configPath = "github.com/daniel-vuky/ops-copilot/internal/platform/config"

// TestViewNeverRevealsASecret is the source rule of ADR 0019 decision 3:
// no non-test file of the view, in this package or any package below it,
// calls Reveal or names config.Secret, so a credential cannot reach the
// answer in any form.
func TestViewNeverRevealsASecret(t *testing.T) {
	files := 0
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		checkFile(t, path, f)
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	if files < 4 {
		t.Fatalf("checked %d files, want the domain and adapter files", files)
	}
}

// checkFile fails on a Reveal selector, on a dot import of the
// configuration, and on the configuration's Secret under whatever name f
// imports it.
func checkFile(t *testing.T, path string, f *ast.File) {
	t.Helper()
	local := ""
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil || p != configPath {
			continue
		}
		local = "config"
		if spec.Name != nil {
			local = spec.Name.Name
		}
		if local == "." {
			t.Errorf("%s dot-imports the configuration", path)
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if sel.Sel.Name == "Reveal" {
			t.Errorf("%s calls or names Reveal", path)
		}
		if x, ok := sel.X.(*ast.Ident); ok && local != "" && x.Name == local && sel.Sel.Name == "Secret" {
			t.Errorf("%s names config.Secret", path)
		}
		return true
	})
}
