package wire

import (
	"reflect"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
)

// Each method's body decodes once into the core's method; a body of
// another shape is bad params, and a method no daemon serves is contract.
func TestClientMethod(t *testing.T) {
	for body, want := range map[string]core.ClientMethod{
		`port {"name":"web"}`:    core.ClientPort{Name: "web"},
		`release {"name":"web"}`: core.ClientRelease{Name: "web"},
		`spawn {"name":"svc","argv":["/bin/sleep","9"],"env":{"B":"2","A":"1"},"ready":"tcp:web","stop":["/bin/kill"],"stop_signal":"INT"}`: core.ClientSpawn{Proc: core.Proc{
			Name: "svc", Exe: "/bin/sleep", Argv: []core.Word{core.Text("/bin/sleep"), core.Text("9")}, Env: []core.EnvVar{{Key: "A", Value: core.Text("1")}, {Key: "B", Value: core.Text("2")}},
			Ready: core.ProbeTCP{Port: "web"}, Stop: core.Hook{Argv: []core.Word{core.Text("/bin/kill")}}, StopSignal: "INT"}},
		`need {"name":"db","kind":"pg","params":{"major":"17","extensions":["vector"]}}`: core.ClientNeed{Need: core.Need{Name: "db",
			Of: core.NeedKind{Kind: "pg", Params: []byte(`{"extensions":["vector"],"major":"17"}`)}}},
		`need {"name":"db","recipe":"dev"}`: core.ClientNeed{Need: core.Need{Name: "db", Of: core.NeedRecipe{Recipe: "dev", Params: map[string]string{}}}},
	} {
		method, b, _ := strings.Cut(body, " ")
		got, rf := (&Request{Method: method, Body: []byte(b)}).ClientMethod()
		if rf != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %#v %v, want %#v", body, got, rf, want)
		}
	}
	for body, class := range map[string]core.Class{
		`port {"name":5}`: core.ClassRefused, `release []`: core.ClassRefused, `spawn {"argv":"/bin/sleep"}`: core.ClassRefused,
		`spawn {"name":"s"}`: core.ClassRefused, `spawn {"argv":["/x"],"ready":"udp:web"}`: core.ClassRefused,
		`need {"name":"db"}`: core.ClassRefused, `need {"name":"db","kind":"pg","recipe":"dev"}`: core.ClassRefused,
		`need {"name":"db","kind":"pg","params":[1]}`: core.ClassRefused, `need {"name":"db","recipe":"dev","params":{"a":1}}`: core.ClassRefused,
		`frob {}`: core.ClassContract, `hello {}`: core.ClassContract,
	} {
		method, b, _ := strings.Cut(body, " ")
		got, rf := (&Request{Method: method, Body: []byte(b)}).ClientMethod()
		if rf == nil || rf.Class != class || (class == core.ClassRefused && !strings.HasPrefix(rf.Cause, "bad params: ")) {
			t.Errorf("%s: %#v %v, want a %s refusal", body, got, rf, class)
		}
	}
}

// hello answers only this major; a hello naming none is bad params.
func TestHello(t *testing.T) {
	for body, class := range map[string]core.Class{
		`{"protocol":"lease-client/1"}`: "", `{"protocol":"lease-client/2"}`: core.ClassContract,
		`{}`: core.ClassRefused, `[]`: core.ClassRefused,
	} {
		rf := (&Request{Method: MethodHello, Body: []byte(body)}).Hello()
		if (rf == nil) != (class == "") || (rf != nil && rf.Class != class) {
			t.Errorf("%s: %v, want %q", body, rf, class)
		}
	}
}

// An owns line reads back as the Owned it printed; anything else is none.
func TestOwnedLine(t *testing.T) {
	o := Owned{Pid: 4242, Lease: "dev-k2345", Owner: "t3:thread/9f1c"}
	if got, ok := ParseOwned(o.Line()); !ok || got != o || o.Line() != "4242 dev-k2345 t3:thread/9f1c" {
		t.Errorf("%q read back %+v %v", o.Line(), got, ok)
	}
	for _, l := range []string{"", "4242 dev-k2345", "x dev-k2345 t3:a", "0 dev-k2345 t3:a", "1 a b c"} {
		if _, ok := ParseOwned(l); ok {
			t.Errorf("%q read as a line", l)
		}
	}
}
