package turn_test

import (
	"encoding/json"
	"go/parser"
	"go/token"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	module  = "github.com/urmzd/humagen-sdk/orchestration"
	humagen = "github.com/urmzd/humagen-sdk"
)

// typeSeam is the part of humagen's agent side that every orchestration package may
// import: the message and RAG types, the text extractor, and the test
// models. The agent loop and the providers are not in it.
var typeSeam = map[string]bool{
	humagen + "/agent/types":            true,
	humagen + "/agent/selector/rank":    true, // a dependency of agent/types
	humagen + "/agent/agenttest":        true,
	humagen + "/rag/types":              true,
	humagen + "/rag/extractor":          true,
	humagen + "/rag/internal/textclean": true, // a dependency of rag/extractor
}

// mayImportHumagen reports whether a package may import humagen: the native
// runtime and its alias packages, and orchestration/definition,
// whose agents are humagen definitions.
func mayImportHumagen(pkg string) bool {
	for _, root := range []string{module + "/turn/native", module + "/definition"} {
		if pkg == root || strings.HasPrefix(pkg, root+"/") {
			return true
		}
	}
	return false
}

// testsMayImportHumagen lists the test files that still import humagen directly.
// These runtime tests build humagen scripts and tools directly. A new test file
// in the same package is checked like any other.
var testsMayImportHumagen = map[string]map[string]bool{
	module + "/runtime": {
		"actor_test.go":             true,
		"approving_test.go":         true,
		"catalog_test.go":           true,
		"compact_test.go":           true,
		"delegator_test.go":         true,
		"files_test.go":             true,
		"hostcall_approval_test.go": true,
		"park_test.go":              true,
		"stop_durable_test.go":      true,
		"stop_test.go":              true,
		"thread_test.go":            true,
		"toolsfor_test.go":          true,
		"unavailable_test.go":       true,
		"usage_test.go":             true,
	},
}

// isHumagen reports whether an import path is humagen or one of its packages.
// isHumagen reports whether imp is humagen's agent side: anything in the module
// outside orchestration and its sandbox and durable engine.
func isHumagen(imp string) bool {
	if imp != humagen && !strings.HasPrefix(imp, humagen+"/") {
		return false
	}
	for _, own := range []string{"/orchestration", "/durable", "/sandbox"} {
		if p := humagen + own; imp == p || strings.HasPrefix(imp, p+"/") {
			return false
		}
	}
	return true
}

// isAgentLoop reports whether imp is humagen's agent side beyond the type seam.
func isAgentLoop(imp string) bool { return isHumagen(imp) && !typeSeam[imp] }

// testFileImports returns the humagen imports of each test file of a package
// that is not on its allowlist.
func testFileImports(t *testing.T, dir string, files []string, allowed map[string]bool) []string {
	t.Helper()
	var bad []string
	fset := token.NewFileSet()
	for _, name := range files {
		f, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, spec := range f.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("parse %s: %v", name, err)
			}
			if isAgentLoop(imp) && !allowed[name] {
				bad = append(bad, name+": "+imp)
			}
		}
	}
	return bad
}

// Every orchestration package and its tests reach humagen's agent loop and providers
// only under orchestration/turn/native and orchestration/definition; the rest import humagen's
// types (typeSeam) and nothing else of its agent side.
func TestOnlyNativeImportsHumagen(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-json=ImportPath,Dir,Imports,TestImports,XTestImports,TestGoFiles,XTestGoFiles", module+"/...").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	dec := json.NewDecoder(strings.NewReader(string(out)))
	seen := 0
	for dec.More() {
		var p struct {
			ImportPath, Dir                    string
			Imports, TestImports, XTestImports []string
			TestGoFiles, XTestGoFiles          []string
		}
		if err := dec.Decode(&p); err != nil {
			t.Fatalf("decode go list: %v", err)
		}
		seen++
		if mayImportHumagen(p.ImportPath) {
			continue
		}
		imports := p.Imports
		allowed, ok := testsMayImportHumagen[p.ImportPath]
		if ok {
			files := append(append([]string{}, p.TestGoFiles...), p.XTestGoFiles...)
			for _, bad := range testFileImports(t, p.Dir, files, allowed) {
				t.Errorf("%s: %s", p.ImportPath, bad)
			}
		} else {
			imports = append(append(imports, p.TestImports...), p.XTestImports...)
		}
		for _, imp := range imports {
			if isAgentLoop(imp) {
				t.Errorf("%s imports %s", p.ImportPath, imp)
			}
		}
	}
	if seen == 0 {
		t.Fatal("go list returned no packages")
	}
}

// The turn API, its conformance suite, the sandbox decorator and the event
// envelope compile without humagen's agent side or the native runtime,
// directly or through a dependency.
func TestTurnDoesNotDependOnNative(t *testing.T) {
	t.Parallel()
	for _, pkg := range []string{
		module + "/turn",
		module + "/turn/runtimetest",
		module + "/turn/sandbox",
		module + "/event",
	} {
		out, err := exec.Command("go", "list", "-deps", pkg).CombinedOutput()
		if err != nil {
			t.Fatalf("go list %s: %v\n%s", pkg, err, out)
		}
		for _, dep := range strings.Fields(string(out)) {
			if isHumagen(dep) {
				t.Errorf("%s depends on %s", pkg, dep)
			}
			if mayImportHumagen(dep) {
				t.Errorf("%s depends on %s", pkg, dep)
			}
		}
	}
}
