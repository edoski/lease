package owner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/edoski/lease/core"
)

type fake struct{}

func (fake) Schemes() []string { return []string{"t3"} }
func (fake) Phase(p PhaseParams) []PhaseAnswer {
	out := []PhaseAnswer{}
	for _, o := range p.Owners {
		out = append(out, PhaseAnswer{Owner: o, Phase: "ended", Fresh: p.Fresh, Why: "w"})
	}
	return out
}
func (fake) Ancestors(o string) ([]string, error) {
	if o == "bad" {
		return nil, errors.New("no")
	}
	return nil, nil
}

func TestServe(t *testing.T) {
	in := strings.Join([]string{
		`{"id":1,"method":"initialize","params":{"protocol":"lease-owner/1"}}`,
		`{"id":2,"method":"phase","params":{"owners":["t3:thread/a"],"fresh":true}}`,
		`{"id":3,"method":"phase","params":{"owners":[],"fresh":false}}`,
		`{"id":4,"method":"ancestors","params":{"owner":"t3:thread/a"}}`,
		`{"id":5,"method":"ancestors","params":{"owner":"bad"}}`,
		`{"id":6,"method":"initialize","params":{"protocol":"lease-owner/2"}}`,
		`{"id":7,"method":"nope"}`,
		`not json`,
	}, "\n")
	var out strings.Builder
	if err := NewConn(&out).Serve(strings.NewReader(in), fake{}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`{"id":1,"result":{"protocol":"lease-owner/1","schemes":["t3"]}}`,
		`{"id":2,"result":[{"owner":"t3:thread/a","phase":"ended","fresh":true,"why":"w"}]}`,
		`{"id":3,"result":[]}`,
		`{"id":4,"result":[]}`,
		`{"id":5,"error":{"message":"no"}}`,
		`{"id":6,"error":{"message":"protocol \"lease-owner/2\" not served; this source serves lease-owner/1"}}`,
		`{"id":7,"error":{"message":"unknown method \"nope\""}}`,
	}
	sc := bufio.NewScanner(strings.NewReader(out.String()))
	for i := 0; sc.Scan(); i++ {
		if i < len(want) && sc.Text() != want[i] {
			t.Errorf("line %d: %s\nwant      %s", i, sc.Text(), want[i])
		}
		if i == len(want) && !strings.HasPrefix(sc.Text(), `{"id":0,"error":{"message":"bad request`) {
			t.Errorf("bad line answered %s", sc.Text())
		}
	}
}

func TestChanged(t *testing.T) {
	var out strings.Builder
	NewConn(&out).Changed([]string{"t3:thread/a"})
	var n struct {
		ID     *uint64 `json:"id"`
		Method string
		Params ChangedParams
	}
	json.Unmarshal([]byte(out.String()), &n)
	if n.ID != nil || n.Method != "changed" || n.Params.Owners[0] != "t3:thread/a" {
		t.Fatalf("%s", out.String())
	}
}

// Answers keeps every phase's meaning for the core: unknown is not Known, so
// its effective phase is Active, and only "ended" is Ended.
func TestAnswers(t *testing.T) {
	in := Answers(7, []PhaseAnswer{
		{Owner: "t3:thread/a", Phase: "active", Fresh: true, Why: "open"},
		{Owner: "t3:thread/e", Phase: "ended", Fresh: true, Why: "settled"},
		{Owner: "t3:thread/u", Phase: "unknown", Why: "schema"},
		{Owner: "t3:thread/x", Phase: "weird"},
		{Owner: "no scheme", Phase: "ended"},
	})
	own := func(s string) core.OwnerURI { o, _ := core.ParseOwner(s); return o }
	if in.Batch != 7 || len(in.Got) != 4 {
		t.Fatalf("%+v", in)
	}
	for o, want := range map[string]core.Answer{
		"t3:thread/a": {Phase: core.Active, Known: true, Fresh: true, Batch: 7, Why: "open"},
		"t3:thread/e": {Phase: core.Ended, Known: true, Fresh: true, Batch: 7, Why: "settled"},
		"t3:thread/u": {Batch: 7, Why: "schema"},
		"t3:thread/x": {Batch: 7},
	} {
		got := in.Got[own(o)]
		if got != want {
			t.Errorf("%s: %+v, want %+v", o, got, want)
		}
		if o != "t3:thread/e" && got.Effective() != core.Active {
			t.Errorf("%s: effective %v", o, got.Effective())
		}
	}
}

// What a source sends reads back as Incoming on the daemon's side: a
// response by its id, the hint by its method.
func TestIncomingReadsWhatASourceSends(t *testing.T) {
	var buf bytes.Buffer
	c := NewConn(&buf)
	c.Changed([]string{"t:a"})
	c.Serve(strings.NewReader(`{"id":7,"method":"ancestors","params":{"owner":"t:a"}}`+"\n"), fake{})
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var hint, res Incoming
	if json.Unmarshal([]byte(lines[0]), &hint) != nil || hint.Method != MethodChanged || hint.ID != 0 {
		t.Errorf("the hint read %+v", hint)
	}
	if json.Unmarshal([]byte(lines[1]), &res) != nil || res.Method != "" || res.ID != 7 || string(res.Result) != `[]` || res.Error != nil {
		t.Errorf("the response read %+v", res)
	}
}
