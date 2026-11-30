package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// pure is every package the core may import: no file, network, process,
// clock or randomness. The toml package is used only to decode bytes.
var pure = []string{
	"encoding/json", "errors", "fmt", "slices", "sort", "strconv", "strings",
	"github.com/BurntSushi/toml",
}

// tomlPure is what the core may call in the toml package.
var tomlPure = []string{"Decode", "Key"}

// impurities lists every import and toml call in dir's non-test files that
// is not pure.
func impurities(t *testing.T, dir string) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var bad []string
	fset := token.NewFileSet()
	for _, path := range files {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if !slices.Contains(pure, p) {
				bad = append(bad, filepath.Base(path)+" imports "+p)
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if x, ok := sel.X.(*ast.Ident); ok && x.Name == "toml" && !slices.Contains(tomlPure, sel.Sel.Name) {
				bad = append(bad, filepath.Base(path)+" calls toml."+sel.Sel.Name)
			}
			return true
		})
	}
	return bad
}

// The core imports no I/O package (design §1: "the core package imports none").
func TestCoreImportsNoIO(t *testing.T) {
	if bad := impurities(t, "."); len(bad) > 0 {
		t.Fatalf("core is not pure:\n%s", strings.Join(bad, "\n"))
	}
}

// The check itself catches a file read and a clock.
func TestPurityCheckCatchesIO(t *testing.T) {
	dir := t.TempDir()
	src := "package core\n\nimport (\n\t\"os\"\n\t\"time\"\n\t\"github.com/BurntSushi/toml\"\n)\n\nvar _ = os.Args\nvar _ = time.Now\nvar _ = toml.DecodeFile\n"
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := impurities(t, dir)
	for _, want := range []string{"imports os", "imports time", "calls toml.DecodeFile"} {
		if !slices.ContainsFunc(bad, func(b string) bool { return strings.HasSuffix(b, want) }) {
			t.Errorf("the check missed %q: %v", want, bad)
		}
	}
}
