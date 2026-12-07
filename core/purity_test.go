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
	"cmp", "encoding/json", "errors", "fmt", "maps", "path", "slices", "sort", "strconv", "strings",
	"github.com/BurntSushi/toml",
}

// allowed is what the core may call in a pure package that also does I/O:
// toml only decodes bytes, and fmt only formats.
var allowed = map[string][]string{
	"github.com/BurntSushi/toml": {"Decode", "Key"},
	"fmt":                        {"Errorf", "Sprintf", "Sprint"},
}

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
		names := map[string]string{} // local name → import path, aliases included
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			if !slices.Contains(pure, p) {
				bad = append(bad, filepath.Base(path)+" imports "+p)
			}
			name := p[strings.LastIndex(p, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			names[name] = p
		}
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			p, imported := names[x.Name]
			if calls := allowed[p]; imported && calls != nil && !slices.Contains(calls, sel.Sel.Name) {
				bad = append(bad, filepath.Base(path)+" calls "+p+"."+sel.Sel.Name)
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

// The check itself catches a file read, a clock, an aliased toml file read
// and a print.
func TestPurityCheckCatchesIO(t *testing.T) {
	dir := t.TempDir()
	src := "package core\n\nimport (\n\t\"fmt\"\n\t\"os\"\n\t\"time\"\n\tt \"github.com/BurntSushi/toml\"\n)\n\nvar _ = os.Args\nvar _ = time.Now\nvar _ = t.DecodeFile\nvar _ = fmt.Println\n"
	if err := os.WriteFile(filepath.Join(dir, "x.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bad := impurities(t, dir)
	for _, want := range []string{"imports os", "imports time", "calls github.com/BurntSushi/toml.DecodeFile", "calls fmt.Println"} {
		if !slices.ContainsFunc(bad, func(b string) bool { return strings.HasSuffix(b, want) }) {
			t.Errorf("the check missed %q: %v", want, bad)
		}
	}
}
