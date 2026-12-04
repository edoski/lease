package core

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"testing"
)

// §4.1's exit codes, by class: 2 refused (rights, held, conflict, bad
// params, no owner, no recipe, socket path, gone); 3 still waiting; 4 a
// start, a stop or a delete failed; 5 foreign; 6 mismatch or
// unsatisfiable; 7 daemon unavailable.
var designExits = map[Class]int{
	ClassRefused: 2, ClassGone: 2, ClassConflict: 2, ClassNoRecipe: 2, ClassContract: 2, ClassToolchain: 2,
	ClassWaiting:     3,
	ClassStartFailed: 4, ClassStopFailed: 4,
	ClassForeign:  5,
	ClassMismatch: 6, ClassUnsatisfiable: 6,
	ClassUnavailable: 7,
}

// Every class declared in refusal.go exits as §4.1 says, and none is left
// out of the table.
func TestEveryClassExitsAsTheDesignSays(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "refusal.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared := 0
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || len(v.Values) != 1 {
			return true
		}
		if id, ok := v.Type.(*ast.Ident); !ok || id.Name != "Class" {
			return true
		}
		lit, _ := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
		declared++
		want, ok := designExits[Class(lit)]
		if !ok {
			t.Errorf("class %s has no exit code in §4.1's table", lit)
			return true
		}
		if got := Class(lit).Exit(); got != want {
			t.Errorf("%s exits %d, §4.1 says %d", lit, got, want)
		}
		return true
	})
	if declared != len(designExits) {
		t.Errorf("refusal.go declares %d classes, the table has %d", declared, len(designExits))
	}
}

// A class's default next command names the facts its refusal carries.
func TestARefusalsLine(t *testing.T) {
	for _, c := range []struct {
		r    Refusal
		want string
	}{
		{Refusal{Class: ClassRefused, Cause: "dev-k2345 is held"}, "refused: dev-k2345 is held"},
		{Refusal{Class: ClassGone, Cause: "dev-k2345"}, "gone: dev-k2345; next: lease ls"},
		{Refusal{Class: ClassStartFailed, Cause: "dev-k2345: job: up up exited 1", Lease: "dev-k2345", Step: "up"}, "start-failed: dev-k2345: job: up up exited 1; next: lease logs dev-k2345 up"},
		{Refusal{Class: ClassStartFailed, Cause: "brew install container: exit 1"}, "start-failed: brew install container: exit 1"},
		{Refusal{Class: ClassForeign, Cause: "port 21412 answers from outside app-q2w3e", Port: 21412}, "foreign: port 21412 answers from outside app-q2w3e; next: lease why 21412"},
		{Refusal{Class: ClassStopFailed, Cause: "app-q2w3e: web 1 process survives SIGKILL", Lease: "app-q2w3e"}, "stop-failed: app-q2w3e: web 1 process survives SIGKILL; next: lease rm app-q2w3e"},
		{Refusal{Class: ClassUnsatisfiable, Cause: "pg major=16: this machine's packages give 17", Next: "lease get pg major=17"}, "unsatisfiable: pg major=16: this machine's packages give 17; next: lease get pg major=17"},
	} {
		if got := c.r.Error(); got != c.want {
			t.Errorf("%+v:\n got %s\nwant %s", c.r, got, c.want)
		}
	}
}

// A refusal read back from its JSON renders the line it was written with,
// for every class: the default next goes out resolved, so a client prints
// the CLI's line from the wire alone (§5.4).
func TestARefusalsJSONRendersItsLine(t *testing.T) {
	for c := range designExits {
		for _, next := range []string{"", "do this"} {
			rf := &Refusal{Class: c, Cause: "c", Next: next, Lease: "dev-abcde", Step: "web", Port: 20001}
			b, err := json.Marshal(rf)
			var back Refusal
			if err == nil {
				err = json.Unmarshal(b, &back)
			}
			if err != nil || back.Error() != rf.Error() {
				t.Errorf("%s: %s reads back as %q, want %q (%v)", c, b, back.Error(), rf.Error(), err)
			}
		}
	}
}
