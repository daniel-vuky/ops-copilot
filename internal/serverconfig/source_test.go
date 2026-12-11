package serverconfig_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// viewDirs are the packages of the view: the domain and its adapter.
var viewDirs = []string{".", filepath.Join("adapters", "httpapi")}

// TestViewNeverRevealsASecret is the source rule of ADR 0019 decision 3:
// the view's non-test files never call Reveal and never name
// config.Secret, so a credential cannot reach the answer in any form.
func TestViewNeverRevealsASecret(t *testing.T) {
	files := 0
	for _, dir := range viewDirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read %s: %v", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			path := filepath.Join(dir, name)
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatalf("parse %s: %v", path, err)
			}
			files++
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if sel.Sel.Name == "Reveal" {
					t.Errorf("%s calls or names Reveal", path)
				}
				if x, ok := sel.X.(*ast.Ident); ok && x.Name == "config" && sel.Sel.Name == "Secret" {
					t.Errorf("%s names config.Secret", path)
				}
				return true
			})
		}
	}
	if files < 4 {
		t.Fatalf("checked %d files, want the domain and adapter files", files)
	}
}
