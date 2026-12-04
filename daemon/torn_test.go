package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edoski/lease/daemon/view"
	"github.com/edoski/lease/wire"
)

// A journal whose tail a hard reboot left as zeros, the 4 Dec shape: the
// daemon starts, logs the cut, keeps the cut bytes beside the journal, and
// ls --all and doctor show it until the next start, which is clean.
func TestAZeroTailStartsAndShowsTheCut(t *testing.T) {
	r := newRig(t)
	rep := r.ok(r.get("pgish"), "get")
	r.ok(r.verb(wire.OpRm, rep.Lease), "rm")
	r.close()
	path := filepath.Join(string(r.root), "journal")
	before, err := os.ReadFile(path)
	if err != nil || len(before) == 0 {
		t.Fatalf("the journal after a lease's life: %d bytes, %v", len(before), err)
	}
	if err := os.WriteFile(path, append(before, make([]byte, 8)...), 0o600); err != nil {
		t.Fatal(err)
	}

	r.start()
	line := fmt.Sprintf("dropped a torn tail of 8 bytes at byte %d, kept in %s.torn-", len(before), path)
	if !strings.Contains(r.log.String(), "journal: "+line) {
		t.Errorf("the log does not name the cut %q:\n%s", line, r.log.String())
	}
	if ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text; !strings.Contains(ls, "journal: "+line) {
		t.Errorf("ls --all does not show the cut:\n%s", ls)
	}
	var doc view.DoctorReport
	if err := json.Unmarshal(r.ok(r.do(wire.Request{Op: wire.OpDoctor}), "doctor").Body, &doc); err != nil || !strings.HasPrefix(doc.Torn, line) {
		t.Errorf("doctor's torn = %q, %v", doc.Torn, err)
	}
	copies, _ := filepath.Glob(path + ".torn-*")
	if len(copies) != 1 {
		t.Fatalf("copies of the cut: %v", copies)
	}
	if kept, _ := os.ReadFile(copies[0]); string(kept) != string(make([]byte, 8)) {
		t.Errorf("%s holds %q, want the 8 zero bytes", copies[0], kept)
	}
	rep = r.ok(r.get("pgish"), "get after the cut")
	r.ok(r.verb(wire.OpRm, rep.Lease), "rm after the cut")
	r.close()

	r.start()
	if ls := r.ok(r.do(wire.Request{Op: wire.OpLs, All: true}), "ls --all").Text; strings.Contains(ls, "journal:") {
		t.Errorf("a clean start still shows a cut:\n%s", ls)
	}
	r.close()
}
