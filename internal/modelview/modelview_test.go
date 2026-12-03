package modelview_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const typesPath = "github.com/urmzd/saige/agent/types"

// requestTypes are the agent/types structs whose Messages field is sent to a
// provider.
var requestTypes = map[string]bool{"Request": true, "BatchRequest": true}

// moduleRoot is the repository root, two levels above this package.
func moduleRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(wd, "..", "..")
}

// Every request built for a provider, anywhere in the module outside tests
// and examples, sets its Messages through types.ForModel, so no builder
// (the agent loop, compaction, summarization, a batch, a judge, a decorator)
// can send an internal message or a metadata part to a model. A new builder
// that skips it fails here.
func TestEveryProviderRequestGoesThroughForModel(t *testing.T) {
	root := moduleRoot(t)
	fset := token.NewFileSet()
	var bad []string
	checked := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".worktrees", "testdata", "node_modules", "examples":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		inTypes := filepath.ToSlash(filepath.Dir(rel)) == "agent/types"
		alias := typesAlias(f)
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || !isRequest(lit.Type, alias, inTypes) {
				return true
			}
			for _, el := range lit.Elts {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				if k, ok := kv.Key.(*ast.Ident); !ok || k.Name != "Messages" {
					continue
				}
				checked++
				if !isForModel(kv.Value, alias, inTypes) {
					bad = append(bad, fset.Position(kv.Pos()).String())
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if checked < 20 {
		t.Fatalf("checked %d request literals; the walk missed the module", checked)
	}
	for _, b := range bad {
		t.Errorf("%s: a provider request sets Messages without types.ForModel", b)
	}
}

// typesAlias is the name a file imports agent/types under, or "".
func typesAlias(f *ast.File) string {
	for _, imp := range f.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		if p != typesPath {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "types"
	}
	return ""
}

func isRequest(typ ast.Expr, alias string, inTypes bool) bool {
	switch v := typ.(type) {
	case *ast.SelectorExpr:
		x, ok := v.X.(*ast.Ident)
		return ok && alias != "" && x.Name == alias && requestTypes[v.Sel.Name]
	case *ast.Ident:
		return inTypes && requestTypes[v.Name]
	}
	return false
}

func isForModel(e ast.Expr, alias string, inTypes bool) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch f := call.Fun.(type) {
	case *ast.SelectorExpr:
		x, ok := f.X.(*ast.Ident)
		return ok && x.Name == alias && f.Sel.Name == "ForModel"
	case *ast.Ident:
		return inTypes && f.Name == "ForModel"
	}
	return false
}
