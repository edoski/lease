package daemon

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edoski/lease/core"
	"github.com/edoski/lease/wire"
)

// histLines reads history.jsonl, by call id; a get's line is under its
// target.
func histLines(t *testing.T, root core.AbsPath) map[string]histLine {
	t.Helper()
	f, err := os.Open(filepath.Join(string(root), "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	out := map[string]histLine{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l histLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("%v: %s", err, sc.Text())
		}
		if _, err := time.Parse(time.RFC3339, l.At); err != nil {
			t.Fatalf("at: %v: %s", err, sc.Text())
		}
		k := string(l.Call)
		if l.Op == "get" {
			k = l.Work
		}
		out[k] = l
	}
	return out
}

// A quiet run that waited behind a plain run, then ran and left a process
// behind, has a line saying so; so does a quiet run refused at its open,
// and a refused get. The lines outlive the journal's live records.
func TestTheHistoryKeepsWaitsAndRefusals(t *testing.T) {
	r := newRig(t)
	l := r.call(wire.Request{Work: "go test"})
	l.reply(5*time.Second, "plain")
	l.run()
	q := r.call(wire.Request{Quiet: true, Work: "bench.sh x"})
	q.waits(300*time.Millisecond, "quiet behind a plain run")
	l.cmd.Exit(0)
	l.end()
	q.reply(5*time.Second, "quiet, once the plain run ended")
	q.run() // left running: its end stops it
	time.Sleep(50 * time.Millisecond)
	q.end()

	owner := r.owner
	r.owner = ""
	n := r.call(wire.Request{Quiet: true, Work: "hook.sh"})
	r.owner = owner
	if rep := <-n.replies; rep.Refusal == nil {
		t.Fatalf("a quiet run with no owner was let in: %+v", rep)
	}
	if rep := r.get("nope"); rep.Refusal == nil {
		t.Fatalf("a get of no recipe was not refused: %+v", rep)
	}

	h := histLines(t, r.root)
	got := h[string(q.id)]
	if got.Op != "run" || got.Owner != owner || got.Work != "bench.sh x" || !got.Quiet || got.Outcome != "ran" || got.Class != "" || got.Leftovers != 1 {
		t.Fatalf("the waited call's line: %+v", got)
	}
	if got.Waited < 0.3 || got.On["quiet"] < 0.3 || len(got.On) != 1 || got.Ran < 0.05 {
		t.Fatalf("the waited call waited %vs on %v, ran %vs; want at least 0.3 s on quiet and 0.05 s run", got.Waited, got.On, got.Ran)
	}
	if p := h[string(l.id)]; p.Quiet || p.Outcome != "ran" || p.Waited > 0.1 || p.On != nil || p.Leftovers != 0 {
		t.Fatalf("the plain call's line: %+v", p)
	}
	no := h[string(n.id)]
	if no.Op != "run" || no.Owner != "" || !no.Quiet || no.Outcome != "refused" || no.Class != core.ClassRefused || !strings.Contains(no.Cause, "owner") || no.Ran != 0 {
		t.Fatalf("the refused call's line: %+v", no)
	}
	if g := h["nope"]; g.Op != "get" || g.Owner != owner || g.Outcome != "refused" || g.Class == "" || g.Cause == "" {
		t.Fatalf("the refused get's line: %+v", g)
	}
}

// The history moves to history.jsonl.1 before a line would take it past
// histMax, and keeps no other: the two stay within twice histMax, and the
// newest lines survive.
func TestTheHistoryRotatesAtItsBound(t *testing.T) {
	was := histMax
	histMax = 1000
	t.Cleanup(func() { histMax = was })
	d := build(Deps{Root: core.AbsPath(t.TempDir())})
	for i := range 100 {
		d.histWrite(histLine{Op: "run", Call: core.CallID(strings.Repeat("x", 40) + string(rune('a'+i%26))), Outcome: "ran"})
	}
	d.histf.f.Close()
	entries, err := os.ReadDir(string(d.root))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
		fi, _ := e.Info()
		if fi.Size() > histMax {
			t.Fatalf("%s is %d bytes, past %d", e.Name(), fi.Size(), histMax)
		}
	}
	if strings.Join(names, " ") != "history.jsonl history.jsonl.1" {
		t.Fatalf("the root holds %v, want history.jsonl and history.jsonl.1", names)
	}
	b, _ := os.ReadFile(d.histPath())
	if !strings.HasSuffix(string(b), `"call":"`+strings.Repeat("x", 40)+string(rune('a'+99%26))+`","quiet":false,"outcome":"ran","waited":0,"ran":0,"leftovers":0}`+"\n") {
		t.Fatalf("the last line is not the newest: %s", b)
	}
}
