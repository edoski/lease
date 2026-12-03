package t3

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func phases(t *testing.T, r *Reader, owners ...string) map[string]Result {
	t.Helper()
	out := map[string]Result{}
	for _, res := range r.Phases(context.Background(), owners) {
		out[res.Owner] = res
	}
	return out
}

func TestPhasesFromTheRecord(t *testing.T) {
	f := newFixture(t)
	f.thread("mcp:launch:open", "Open", nil, false, "")
	f.thread("mcp:launch:reopened", "Reopened", "active", false, "")
	f.thread("mcp:launch:settled", "Settled", "settled", false, "")
	f.thread("thread:deleted", "Deleted", nil, true, "")
	f.thread("thread:settled-deleted", "Both", "settled", true, "")
	f.helper("mcp:launch:open", "arun", "running")
	for _, s := range []string{"completed", "failed", "cancelled", "interrupted"} {
		f.helper("mcp:launch:open", "a"+s, s)
	}
	f.helper("mcp:launch:settled", "aorphan", "running")
	r := f.reader()

	cases := map[string]Phase{
		"t3:thread/mcp:launch:open":                    Active,
		"t3:thread/mcp:launch:reopened":                Active,
		"t3:thread/mcp:launch:settled":                 Ended,
		"t3:thread/thread:deleted":                     Ended,
		"t3:thread/thread:settled-deleted":             Ended,
		"t3:thread/mcp:launch:open/agent/arun":         Active,
		"t3:thread/mcp:launch:open/agent/acompleted":   Ended,
		"t3:thread/mcp:launch:open/agent/afailed":      Ended,
		"t3:thread/mcp:launch:open/agent/acancelled":   Ended,
		"t3:thread/mcp:launch:open/agent/ainterrupted": Ended,
		"t3:thread/mcp:launch:open/agent/anew":         Active, // not recorded yet
		"t3:thread/mcp:launch:settled/agent/aorphan":   Ended,  // its thread settled
		"t3:thread/mcp:launch:missing":                 Unknown,
		"t3:thread/mcp:launch:missing/agent/arun":      Unknown,
		"t3:thread/mcp:launch:open/agent/":             Unknown,
		"pid:42@1":                                     Unknown,
		"t3:thread/has space":                          Unknown,
	}
	var owners []string
	for o := range cases {
		owners = append(owners, o)
	}
	got := phases(t, r, owners...)
	for o, want := range cases {
		if got[o].Phase != want {
			t.Errorf("%s: %s (%s), want %s", o, got[o].Phase, got[o].Why, want)
		}
	}
	if w := got["t3:thread/mcp:launch:settled"].Why; w != `settled thread "Settled"` {
		t.Errorf("why = %q", w)
	}
}

// A helper with two rows (a resumed subagent) is running while either is.
func TestHelperRowsFold(t *testing.T) {
	f := newFixture(t)
	f.thread("t", "T", nil, false, "")
	f.helper("t", "a1", "completed")
	f.exec(`INSERT INTO orchestration_v2_projection_subagents (subagent_id, thread_id, parent_node_id, provider, origin, status, updated_at, payload_json)
		VALUES ('second', 't', 'n', 'claudeAgent', 'provider_native', 'running', 'now', '{"nativeTaskRef":{"nativeId":"a1"}}')`)
	if p := phases(t, f.reader(), "t3:thread/t/agent/a1")["t3:thread/t/agent/a1"]; p.Phase != Active {
		t.Fatalf("%s (%s), want active", p.Phase, p.Why)
	}
}

// Every way the schema can move away from the pin answers unknown for every
// owner, never ended.
func TestAlteredSchemaIsUnknown(t *testing.T) {
	alter := map[string]string{
		"deleted_at renamed":       "ALTER TABLE orchestration_v2_projection_threads RENAME COLUMN deleted_at TO removed_at",
		"payload dropped":          "ALTER TABLE orchestration_v2_projection_subagents DROP COLUMN payload_json",
		"status dropped":           "ALTER TABLE orchestration_v2_projection_subagents DROP COLUMN status",
		"threads table renamed":    "ALTER TABLE orchestration_v2_projection_threads RENAME TO orchestration_v3_projection_threads",
		"projection version moved": "UPDATE orchestration_v2_projection_metadata SET schema_version = 3",
		"projection version gone":  "DELETE FROM orchestration_v2_projection_metadata",
		"metadata table gone":      "DROP TABLE orchestration_v2_projection_metadata",
		"run status dropped":       "ALTER TABLE orchestration_v2_projection_runs DROP COLUMN status",
		"runs table renamed":       "ALTER TABLE orchestration_v2_projection_runs RENAME TO orchestration_v3_projection_runs",
	}
	for name, stmt := range alter {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.thread("settled", "S", "settled", false, "")
			f.thread("open", "O", nil, false, "")
			f.helper("open", "adone", "completed")
			f.exec(stmt)
			for o, res := range phases(t, f.reader(), "t3:thread/settled", "t3:thread/open", "t3:thread/open/agent/adone") {
				if res.Phase != Unknown || !strings.Contains(res.Why, "schema") && !strings.Contains(res.Why, "unreachable") {
					t.Errorf("%s: %s (%s), want unknown", o, res.Phase, res.Why)
				}
			}
		})
	}
}

// Values outside the pin's domains answer unknown for that owner only.
func TestUnpinnedValuesAreUnknown(t *testing.T) {
	f := newFixture(t)
	f.thread("odd", "Odd", "auto-settled", false, "")
	f.thread("open", "O", nil, false, "")
	f.exec(`INSERT INTO orchestration_v2_projection_threads (thread_id, project_id, title, default_provider, runtime_mode, interaction_mode, created_at, updated_at, payload_json)
		VALUES ('nokey', 'p', 'No key', 'c', 'f', 'd', 'now', 'now', '{"id":"nokey"}')`)
	f.helper("open", "aq", "queued")
	got := phases(t, f.reader(), "t3:thread/odd", "t3:thread/nokey", "t3:thread/open/agent/aq", "t3:thread/open")
	for _, o := range []string{"t3:thread/odd", "t3:thread/nokey", "t3:thread/open/agent/aq"} {
		if got[o].Phase != Unknown {
			t.Errorf("%s: %s (%s), want unknown", o, got[o].Phase, got[o].Why)
		}
	}
	if got["t3:thread/open"].Phase != Active {
		t.Errorf("open thread: %s", got["t3:thread/open"].Phase)
	}
}

func TestMissingDatabase(t *testing.T) {
	s := NewSource(t.TempDir() + "/statev2.sqlite")
	for _, a := range s.Phase(phaseParams("t3:thread/x")) {
		if a.Phase != "unknown" || a.Fresh {
			t.Fatalf("%+v, want unknown and not fresh", a)
		}
	}
}

func TestAncestors(t *testing.T) {
	f := newFixture(t)
	f.thread("root", "R", nil, false, "")
	f.thread("mid", "M", nil, false, "root")
	f.thread("leaf", "L", nil, false, "mid")
	f.thread("loop-a", "A", nil, false, "loop-b")
	f.thread("loop-b", "B", nil, false, "loop-a")
	r := f.reader()
	for owner, want := range map[string][]string{
		"t3:thread/leaf/agent/a1": {"t3:thread/leaf", "t3:thread/mid", "t3:thread/root"},
		"t3:thread/leaf":          {"t3:thread/mid", "t3:thread/root"},
		"t3:thread/root":          nil,
		"t3:thread/loop-a":        {"t3:thread/loop-b"},
	} {
		got, err := r.Ancestors(context.Background(), owner)
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %v %v, want %v", owner, got, err, want)
		}
	}
}

// The reader's connection refuses writes.
func TestReadOnly(t *testing.T) {
	f := newFixture(t)
	f.thread("t", "T", nil, false, "")
	r := f.reader()
	phases(t, r, "t3:thread/t")
	if _, err := r.db.Exec("UPDATE orchestration_v2_projection_threads SET title = 'x'"); err == nil {
		t.Fatal("a write through the reader succeeded")
	}
}

// A thread with a run in flight is active whatever its settled state, should
// T3 ever start a run without reopening the thread first. It reads ended
// again only once nothing runs.
func TestRunningThreadIsActive(t *testing.T) {
	f := newFixture(t)
	for _, st := range []string{"queued", "preparing", "starting", "running", "waiting"} {
		f.thread("settled-"+st, "S", "settled", false, "")
		f.run("settled-"+st, 1, "completed")
		f.run("settled-"+st, 2, st)
	}
	f.thread("deleted-running", "D", nil, true, "")
	f.run("deleted-running", 1, "running")
	f.thread("settled-done", "Done", "settled", false, "")
	for i, st := range []string{"completed", "failed", "cancelled", "interrupted", "rolled_back"} {
		f.run("settled-done", i+1, st)
	}
	f.thread("settled-odd", "Odd", "settled", false, "")
	f.run("settled-odd", 1, "paused")
	f.thread("open-odd", "Open odd", nil, false, "")
	f.run("open-odd", 1, "paused")
	f.thread("settled-mixed", "Mixed", "settled", false, "")
	f.run("settled-mixed", 1, "paused")
	f.run("settled-mixed", 2, "running")
	f.run("settled-mixed", 3, "")
	f.thread("settled-empty", "Empty", "settled", false, "")
	f.run("settled-empty", 1, "")
	f.helper("settled-running", "arun", "running")
	f.helper("settled-running", "adone", "completed")

	want := map[string]Phase{
		"t3:thread/settled-queued":              Active,
		"t3:thread/settled-preparing":           Active,
		"t3:thread/settled-starting":            Active,
		"t3:thread/settled-running":             Active,
		"t3:thread/settled-waiting":             Active,
		"t3:thread/deleted-running":             Active,
		"t3:thread/settled-done":                Ended,
		"t3:thread/settled-odd":                 Unknown,
		"t3:thread/open-odd":                    Unknown,
		"t3:thread/settled-mixed":               Active,
		"t3:thread/settled-empty":               Unknown,
		"t3:thread/settled-running/agent/arun":  Active,
		"t3:thread/settled-running/agent/adone": Ended,
		"t3:thread/settled-done/agent/arun":     Ended,
	}
	var owners []string
	for o := range want {
		owners = append(owners, o)
	}
	got := phases(t, f.reader(), owners...)
	for o, p := range want {
		if got[o].Phase != p {
			t.Errorf("%s: %s (%s), want %s", o, got[o].Phase, got[o].Why, p)
		}
	}
	if w := got["t3:thread/settled-running"].Why; w != `settled thread "S" with a run running` {
		t.Errorf("why = %q", w)
	}
}

// A NULL run status is outside the pin like an empty one, never "no run":
// T3 declares the column NOT NULL today, and the pin does not check that.
func TestNullRunStatusIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.exec(`DROP TABLE orchestration_v2_projection_runs`)
	f.exec(`CREATE TABLE orchestration_v2_projection_runs (run_id TEXT PRIMARY KEY, thread_id TEXT NOT NULL,
		ordinal INTEGER NOT NULL, provider TEXT NOT NULL, status TEXT, requested_at TEXT NOT NULL, payload_json TEXT NOT NULL)`)
	f.thread("settled-null", "S", "settled", false, "")
	f.run("settled-null", 1, "completed")
	f.exec(`INSERT INTO orchestration_v2_projection_runs (run_id, thread_id, ordinal, provider, status, requested_at, payload_json)
		VALUES ('r2', 'settled-null', 2, 'claudeAgent', NULL, 'now', '{}')`)
	got := phases(t, f.reader(), "t3:thread/settled-null")["t3:thread/settled-null"]
	if got.Phase != Unknown {
		t.Fatalf("settled thread with a NULL run status: %s (%s), want unknown", got.Phase, got.Why)
	}
}
