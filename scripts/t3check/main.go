// Command t3check runs unit L7's check against T3's real state database,
// read-only (docs/design.md §14, docs/lease-t3.md):
//
//  1. Replay: every thread snapshot in T3's event log goes through lease-t3's
//     classifier in order, with the thread's runs as its run events leave
//     them, beside the thread's lifecycle (created, settled, unsettled,
//     deleted). An Ended answer while the lifecycle says open, or while the
//     thread works, is a failure. Then every thread in the live projection
//     is read through the real batch path and compared with the lifecycle
//     the replay ended on.
//
//  2. Altered schema: the pinned tables, with real rows, are copied into a
//     scratch database; each alteration must answer unknown for every owner.
//
//  3. Read time: owner batches of real owners, timed on the live database.
//
//     go run ./scripts/t3check [--db PATH] [--runs 300]
//
// It exits 1 if the replay finds an Ended answer for an open thread or an
// altered schema answers anything but unknown.
package main

import (
	"context"
	"database/sql"
	"flag"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/edoski/lease/internal/check"
	"github.com/edoski/lease/t3"
)

func main() {
	dbPath := flag.String("db", t3.DefaultDB(), "T3's state database")
	runs := flag.Int("runs", 300, "timed batches per size")
	flag.Parse()
	ctx := context.Background()

	raw, err := sql.Open("sqlite", "file:"+(&url.URL{Path: *dbPath}).EscapedPath()+"?mode=ro&_pragma=query_only(1)")
	check.Must(err)
	raw.SetMaxOpenConns(1)
	r, err := t3.Open(*dbPath)
	check.Must(err)

	failed := false
	fmt.Printf("# lease-t3 check on %s\n\n", *dbPath)
	fmt.Printf("T3 database %s, WAL %s; %s/%s, %d cores; %s\n\n", size(*dbPath), size(*dbPath+"-wal"), runtime.GOOS, runtime.GOARCH, runtime.NumCPU(), time.Now().UTC().Format(time.RFC3339))

	rep := replay(ctx, raw)
	failed = rep.print() || failed
	failed = live(ctx, raw, r) || failed
	failed = altered(ctx, *dbPath, raw) || failed
	timing(ctx, raw, r, *runs)
	if failed {
		fmt.Println("\nFAILED")
		os.Exit(1)
	}
	fmt.Println("\nPASSED")
}

// ---------- 1. replay ----------

// The truth for each snapshot is T3's own settle and delete timestamps
// (settledAt, deletedAt), fields the classifier does not read; the event log
// alone cannot be the truth, since T3 prunes it (settles of November have no
// thread.settled event left).
type replayed struct {
	events, snapshots, threads int
	maxSeq                     int64
	endedOpen                  []string // Ended for a snapshot whose timestamps say open
	lifecycleWrong             []string // a settle, reopen or delete event whose own snapshot reads otherwise
	activeClosed               int      // Active for a snapshot whose timestamps say closed: a lease kept, never lost
	closedRunning              int      // a settle or delete event with a run in flight: active until the run ends
	stopRequests               int      // stop requests on a thread that read ended: no run, so no work
	byType                     map[string]int
	work                       map[string]int // work events in a thread while it read ended
	workEx                     []string
	helperEvents               int
	helperResumed              []string
	helperWorked               []string // work in a helper's own thread while the helper read ended
}

// lifecycleWant is the phase each lifecycle event's own snapshot must read.
var lifecycleWant = map[string]t3.Phase{"thread.settled": t3.Ended, "thread.unsettled": t3.Active, "thread.deleted": t3.Ended}

// work is an event of a thread doing something: a run, a turn, a message.
// A stop request (a turn item of type run_interrupt_request) is none: T3
// records one even against a run that already ended, and runs nothing.
var work = map[string]bool{"run.created": true, "run.updated": true, "run-attempt.created": true, "run-attempt.updated": true,
	"message.updated": true, "turn-item.updated": true, "provider-turn.updated": true}

// late is an event of a thread that read ended, so with no run in flight,
// which is no work:
//   - in a helper's own thread (thread:subagent:…) that a subagent row
//     names, which no owner names: a helper's owner is its parent's thread
//     and its agent id, judged by the helper's row, which the helper row
//     below checks. A helper thread no row names stays counted here;
//   - a checkpoint, and an update of a run already ended that leaves it
//     ended: T3 captures a run's checkpoint after the run completes and
//     logs it after the settle the completion caused.
func late(helpers map[string]helperState, thread, typ, item string, hadRun bool, prev, status string) bool {
	ended := func(s string) bool { return s != "" && t3.FoldRun("", s) == "" }
	_, helper := helpers[thread]
	switch {
	case strings.HasPrefix(thread, "thread:subagent:") && helper:
		return true
	case typ == "turn-item.updated" && item == "checkpoint":
		return true
	case typ == "run.updated" && hadRun && ended(prev) && ended(status):
		return true
	}
	return false
}

func replay(ctx context.Context, db *sql.DB) *replayed {
	rows, err := db.QueryContext(ctx, `SELECT sequence, stream_id, event_type,
		CASE WHEN event_type LIKE 'thread.%' THEN json_extract(payload_json, '$.title') END,
		CASE WHEN event_type LIKE 'thread.%' THEN json_extract(payload_json, '$.deletedAt') IS NOT NULL END,
		CASE WHEN event_type LIKE 'thread.%' THEN json_type(payload_json, '$.settledOverride') END,
		CASE WHEN event_type LIKE 'thread.%' THEN json_extract(payload_json, '$.settledOverride') END,
		CASE WHEN event_type LIKE 'thread.%' THEN json_extract(payload_json, '$.settledAt') IS NULL AND json_extract(payload_json, '$.deletedAt') IS NULL END,
		CASE WHEN event_type = 'subagent.updated' THEN json_extract(payload_json, '$.nativeTaskRef.nativeId') END,
		CASE WHEN event_type IN ('subagent.updated','provider-turn.updated') THEN json_extract(payload_json, '$.status') END,
		CASE WHEN event_type IN ('subagent.updated','provider-turn.updated') THEN json_extract(payload_json, '$.startedAt') END,
		CASE WHEN event_type IN ('subagent.updated','provider-turn.updated') THEN json_extract(payload_json, '$.completedAt') END,
		CASE WHEN event_type = 'subagent.updated' THEN json_extract(payload_json, '$.childThreadId') END,
		CASE WHEN event_type = 'turn-item.updated' THEN json_extract(payload_json, '$.type') END,
		occurred_at,
		CASE WHEN event_type = 'turn-item.updated' THEN json_extract(payload_json, '$.id') LIKE 'migration:%' END,
		CASE WHEN event_type IN ('run.created', 'run.updated') THEN json_extract(payload_json, '$.id') END,
		CASE WHEN event_type IN ('run.created', 'run.updated') THEN json_extract(payload_json, '$.status') END,
		CASE event_type WHEN 'message.updated' THEN json_extract(payload_json, '$.id') WHEN 'turn-item.updated' THEN json_extract(payload_json, '$.messageId') END
		FROM orchestration_events WHERE application_event_version = 2 AND aggregate_kind = 'thread' ORDER BY sequence`)
	check.Must(err)
	defer rows.Close()
	rep := &replayed{byType: map[string]int{}, work: map[string]int{}}
	recs := map[string]t3.Thread{}         // each thread's last snapshot
	runs := map[string]map[string]string{} // each thread's runs and their last status
	phase := func(id string) t3.Phase {
		rec, ok := recs[id]
		if !ok {
			return t3.Unknown
		}
		rec.Run = deciding(runs[id])
		p, _ := t3.Classify(t3.Owner{Thread: id}, rec, t3.Helper{})
		return p
	}
	seen := map[string]bool{}
	lastRun := map[[2]string]string{} // every run's last status, those seen only through updates included
	helpers := map[[2]string]string{}
	byChild := map[string]helperState{}
	for rows.Next() {
		var seq int64
		var id, typ string
		var start, finish sql.NullString
		var title, kind, settled, agent, status, child, itemType, runID, runStatus, message sql.NullString
		var at string
		var deleted, open, migrated sql.NullBool
		check.Must(rows.Scan(&seq, &id, &typ, &title, &deleted, &kind, &settled, &open, &agent, &status, &start, &finish, &child, &itemType, &at, &migrated, &runID, &runStatus, &message))
		rep.events++
		rep.maxSeq = seq
		if !seen[id] {
			seen[id] = true
			rep.threads++
		}
		before := phase(id) // what lease-t3 read when this event landed
		prevRun, hadRun := lastRun[[2]string{id, runID.String}]
		if runID.Valid {
			lastRun[[2]string{id, runID.String}] = runStatus.String
		}
		// A run counts from its run.created on. Imported history carries a
		// lone `running` update per run and no end, so a run seen only
		// through updates is left out: the replay then reads ended more
		// often, never less.
		if runID.Valid && typ == "run.created" {
			if runs[id] == nil {
				runs[id] = map[string]string{}
			}
			runs[id][runID.String] = runStatus.String
		} else if _, ok := runs[id][runID.String]; ok && runID.Valid {
			runs[id][runID.String] = runStatus.String
		}
		if strings.HasPrefix(typ, "thread.") && kind.Valid {
			rep.snapshots++
			rep.byType[typ]++
			rec := t3.ThreadRecord(title.String, deleted.Bool, kind, settled)
			recs[id] = rec
			own, why := t3.Classify(t3.Owner{Thread: id}, rec, t3.Helper{}) // the snapshot alone, runs aside
			p := phase(id)
			line := fmt.Sprintf("seq %d %s %s: %s", seq, typ, id, why)
			switch {
			case p == t3.Ended && open.Bool:
				rep.endedOpen = append(rep.endedOpen, line)
			case p == t3.Active && !open.Bool:
				rep.activeClosed++
			}
			if want, ok := lifecycleWant[typ]; ok && own != want {
				rep.lifecycleWrong = append(rep.lifecycleWrong, line)
			}
			if want, ok := lifecycleWant[typ]; ok && want == t3.Ended && p == t3.Active {
				rep.closedRunning++
			}
		}
		if typ == "turn-item.updated" && itemType.String == "run_interrupt_request" {
			if before == t3.Ended {
				rep.stopRequests++
			}
		} else if work[typ] && before == t3.Ended && !migrated.Bool && !late(byChild, id, typ, itemType.String, hadRun, prevRun, runStatus.String) {
			rep.work[typ]++
			if len(rep.workEx) < 5 {
				rep.workEx = append(rep.workEx, fmt.Sprintf("seq %d %s %s", seq, typ, id))
			}
		}
		if typ == "subagent.updated" && agent.Valid {
			rep.helperEvents++
			k := [2]string{id, agent.String}
			if prev, ok := helpers[k]; ok && prev != "running" && status.String == "running" {
				rep.helperResumed = append(rep.helperResumed, fmt.Sprintf("seq %d %s agent %s: %s, then running", seq, id, agent.String, prev))
			}
			helpers[k] = status.String
			if child.Valid {
				byChild[child.String] = helperState{status: status.String, at: at, agent: agent.String,
					start: start.String, finish: finish.String}
			}
		}
		// A helper's own thread doing work while the helper reads ended. Its
		// last messages land just after its row ends, and T3 may rewrite its
		// result message, task:<agent>:result, later still (6 to 19 s on
		// 4 Dec, nothing else after it), so neither is work: any message
		// within 5 s, or the result message within a minute. A tool call, a
		// run, and any other message after 5 s still are.
		if h, ok := byChild[id]; ok && helperPhase[h.status] == t3.Ended && work[typ] && !migrated.Bool {
			// T3 can record the provider's final turn after closing the helper.
			// Compare the work's timestamps, not the delivery delay.
			if typ == "provider-turn.updated" && status.String == "completed" && h.coversCompletion(start.String, finish.String) {
				continue
			}
			after := seconds(h.at, at)
			result := strings.HasSuffix(message.String, "task%3A"+url.PathEscape(h.agent)+"%3Aresult") && after < 60
			trailing := (typ == "message.updated" || itemType.String == "assistant_message") && (after < 5 || result)
			if !trailing {
				rep.helperWorked = append(rep.helperWorked, fmt.Sprintf("seq %d %s %s in %s, %.0fs after agent %s ended", seq, typ, itemType.String, id, seconds(h.at, at), h.agent))
			}
		}
	}
	check.Must(rows.Err())
	return rep
}

func (rep *replayed) print() bool {
	total := 0
	for _, n := range rep.work {
		total += n
	}
	fmt.Println("## 1. Replay of T3's event log")
	fmt.Printf("- %d events over %d threads up to sequence %d; %d thread snapshots classified in order %v\n", rep.events, rep.threads, rep.maxSeq, rep.snapshots, rep.byType)
	fmt.Printf("- **Ended answers for open threads (settledAt and deletedAt unset): %d**\n", len(rep.endedOpen))
	list(rep.endedOpen)
	fmt.Printf("- **Settle, reopen or delete events whose own snapshot reads otherwise: %d**\n", len(rep.lifecycleWrong))
	list(rep.lifecycleWrong)
	fmt.Printf("- **Work (runs, turns, messages; migrated history excluded) in a thread while it read ended: %d**\n", total)
	list(rep.workEx)
	fmt.Printf("- Active answers for closed snapshots: %d (a lease kept longer, never one lost)\n", rep.activeClosed)
	fmt.Printf("- settles and deletes with a run in flight, read active until it ends: %d\n", rep.closedRunning)
	fmt.Printf("- stop requests (run_interrupt_request) on a thread that read ended, with no run in flight: %d (no work)\n", rep.stopRequests)
	fmt.Printf("- deletes are judged by the delete event's own snapshot; the snapshot's deletedAt is the field both sides read\n")
	fmt.Printf("- helpers: %d subagent updates\n", rep.helperEvents)
	fmt.Printf("  - **work in a helper's own thread while it read ended (excluding trailing messages and already completed turns): %d**\n", len(rep.helperWorked))
	list(rep.helperWorked)
	fmt.Printf("  - an ended helper running again, a resumed subagent (it reads active again, so a shed lease resumes at its next use; no delete): %d\n", len(rep.helperResumed))
	list(rep.helperResumed)
	fmt.Println()
	return len(rep.endedOpen)+len(rep.lifecycleWrong)+total+len(rep.helperWorked) > 0
}

func list(ss []string) {
	for _, e := range first(ss, 10) {
		fmt.Println("  - " + e)
	}
}

// live reads every thread of the projection through the real batch path and
// compares each answer with the row's own settle and delete timestamps.
func live(ctx context.Context, raw *sql.DB, r *t3.Reader) bool {
	rows, err := raw.QueryContext(ctx, `SELECT thread_id, json_extract(payload_json, '$.settledAt') IS NULL AND deleted_at IS NULL
		FROM orchestration_v2_projection_threads`)
	check.Must(err)
	var ids []string
	open := map[string]bool{}
	for rows.Next() {
		var id string
		var o bool
		check.Must(rows.Scan(&id, &o))
		ids = append(ids, id)
		open[id] = o
	}
	check.Must(rows.Err())
	rows.Close()
	counts := map[t3.Phase]int{}
	var endedOpen, activeClosed []string
	for chunk := range slices.Chunk(ids, 500) {
		owners := make([]string, len(chunk))
		for i, id := range chunk {
			owners[i] = t3.ThreadOwner(id)
		}
		for i, res := range r.Phases(ctx, owners) {
			counts[res.Phase]++
			switch {
			case res.Phase == t3.Ended && open[chunk[i]]:
				endedOpen = append(endedOpen, chunk[i]+": "+res.Why)
			case res.Phase == t3.Active && !open[chunk[i]]:
				activeClosed = append(activeClosed, chunk[i]+": "+res.Why)
			}
		}
	}
	fmt.Println("## 2. The live projection through the batch path")
	fmt.Printf("- %d threads: %d active, %d ended, %d unknown\n", len(ids), counts[t3.Active], counts[t3.Ended], counts[t3.Unknown])
	fmt.Printf("- **Ended answers for open threads: %d**\n", len(endedOpen))
	list(endedOpen)
	fmt.Printf("- active answers for closed threads (a run in flight; a lease kept, never lost): %d\n", len(activeClosed))
	list(activeClosed)
	fmt.Println()
	return len(endedOpen) > 0
}

// ---------- 2. altered schema ----------

var alterations = []struct{ name, stmt string }{
	{"deleted_at renamed", "ALTER TABLE orchestration_v2_projection_threads RENAME COLUMN deleted_at TO removed_at"},
	{"payload_json renamed", "ALTER TABLE orchestration_v2_projection_threads RENAME COLUMN payload_json TO payload"},
	{"subagent status dropped", "ALTER TABLE orchestration_v2_projection_subagents DROP COLUMN status"},
	{"threads table renamed", "ALTER TABLE orchestration_v2_projection_threads RENAME TO orchestration_v3_projection_threads"},
	{"projection version 3", "UPDATE orchestration_v2_projection_metadata SET schema_version = 3"},
	{"projection version gone", "DELETE FROM orchestration_v2_projection_metadata"},
	{"run status dropped", "ALTER TABLE orchestration_v2_projection_runs DROP COLUMN status"},
}

func altered(ctx context.Context, live string, raw *sql.DB) bool {
	var owners []string
	for _, q := range []string{
		"SELECT thread_id FROM orchestration_v2_projection_threads WHERE json_extract(payload_json, '$.settledOverride') = 'settled' AND deleted_at IS NULL ORDER BY updated_at DESC LIMIT 100",
		"SELECT thread_id FROM orchestration_v2_projection_threads WHERE json_extract(payload_json, '$.settledOverride') IS NOT 'settled' AND deleted_at IS NULL ORDER BY updated_at DESC LIMIT 100",
		"SELECT thread_id FROM orchestration_v2_projection_threads WHERE deleted_at IS NOT NULL",
	} {
		for _, id := range column(ctx, raw, q) {
			owners = append(owners, t3.ThreadOwner(id))
		}
	}
	for _, h := range column(ctx, raw, `SELECT thread_id || '/agent/' || json_extract(payload_json, '$.nativeTaskRef.nativeId') FROM orchestration_v2_projection_subagents
		WHERE origin = 'provider_native' ORDER BY updated_at DESC LIMIT 100`) {
		owners = append(owners, t3.ThreadOwner(h))
	}
	threads := map[string]bool{}
	for _, o := range owners {
		p, _ := t3.ParseOwner(o)
		threads[p.Thread] = true
	}

	fmt.Println("## 3. Altered schema, on real rows")
	baseline := answers(ctx, live, owners)
	scratch := answersOnCopy(ctx, live, threads, "", owners)
	same := slices.Equal(baseline, scratch)
	ended := 0
	for _, a := range baseline {
		if a == t3.Ended {
			ended++
		}
	}
	fmt.Printf("- %d real owners (%d read ended) copied with their rows; the unaltered copy answers like the live database: %v\n", len(owners), ended, same)
	failed := !same
	for _, a := range alterations {
		got := answersOnCopy(ctx, live, threads, a.stmt, owners)
		bad := 0
		for _, p := range got {
			if p != t3.Unknown {
				bad++
			}
		}
		fmt.Printf("- %s: %d of %d unknown\n", a.name, len(got)-bad, len(got))
		failed = failed || bad > 0
	}
	fmt.Println()
	return failed
}

func answers(ctx context.Context, path string, owners []string) []t3.Phase {
	r, err := t3.Open(path)
	check.Must(err)
	defer r.Close()
	var out []t3.Phase
	for _, res := range r.Phases(ctx, owners) {
		out = append(out, res.Phase)
	}
	return out
}

func answersOnCopy(ctx context.Context, live string, threads map[string]bool, stmt string, owners []string) []t3.Phase {
	path := scratchCopy(ctx, live, threads, stmt)
	defer os.RemoveAll(filepath.Dir(path))
	return answers(ctx, path, owners)
}

// scratchCopy copies the pinned tables' schema and the given threads' rows
// into a new database, then applies stmt. The live database is attached
// read-only.
func scratchCopy(ctx context.Context, live string, threads map[string]bool, stmt string) string {
	dir, err := os.MkdirTemp("", "t3check-")
	check.Must(err)
	path := filepath.Join(dir, "statev2.sqlite")
	db, err := sql.Open("sqlite", path)
	check.Must(err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	conn, err := db.Conn(ctx)
	check.Must(err)
	defer conn.Close()
	exec := func(q string, args ...any) {
		if _, err := conn.ExecContext(ctx, q, args...); err != nil {
			os.RemoveAll(dir) // it holds copies of real thread rows
			check.Fatal("%s: %v", q, err)
		}
	}
	exec("ATTACH DATABASE ? AS live", "file:"+(&url.URL{Path: live}).EscapedPath()+"?mode=ro")
	tables := []string{"orchestration_v2_projection_threads", "orchestration_v2_projection_subagents", "orchestration_v2_projection_runs", "orchestration_v2_projection_metadata"}
	for _, tbl := range tables {
		var ddl string
		if err := conn.QueryRowContext(ctx, "SELECT sql FROM live.sqlite_master WHERE type = 'table' AND name = ?", tbl).Scan(&ddl); err != nil {
			os.RemoveAll(dir)
			check.Fatal("%s: %v", tbl, err)
		}
		exec(ddl)
	}
	ids := make([]any, 0, len(threads))
	for id := range threads {
		ids = append(ids, id)
	}
	in := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	exec("INSERT INTO main.orchestration_v2_projection_threads SELECT * FROM live.orchestration_v2_projection_threads WHERE thread_id IN ("+in+")", ids...)
	exec("INSERT INTO main.orchestration_v2_projection_subagents SELECT * FROM live.orchestration_v2_projection_subagents WHERE thread_id IN ("+in+")", ids...)
	exec("INSERT INTO main.orchestration_v2_projection_runs SELECT * FROM live.orchestration_v2_projection_runs WHERE thread_id IN ("+in+")", ids...)
	exec("INSERT INTO main.orchestration_v2_projection_metadata SELECT * FROM live.orchestration_v2_projection_metadata")
	exec("DETACH DATABASE live")
	if stmt != "" {
		exec(stmt)
	}
	return path
}

// ---------- 3. read time ----------

func timing(ctx context.Context, raw *sql.DB, r *t3.Reader, runs int) {
	threads := column(ctx, raw, "SELECT thread_id FROM orchestration_v2_projection_threads ORDER BY updated_at DESC LIMIT 2000")
	helpers := column(ctx, raw, `SELECT thread_id || '/agent/' || json_extract(payload_json, '$.nativeTaskRef.nativeId') FROM orchestration_v2_projection_subagents
		WHERE origin = 'provider_native' ORDER BY updated_at DESC LIMIT 500`)
	rng := rand.New(rand.NewPCG(1, 2))
	pick := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			if i%4 == 3 {
				out[i] = t3.ThreadOwner(helpers[rng.IntN(len(helpers))])
			} else {
				out[i] = t3.ThreadOwner(threads[rng.IntN(len(threads))])
			}
		}
		return out
	}
	fmt.Println("## 4. Owner batch read time on the live database")
	fmt.Println("One batch: the pin check and the reads, in one read transaction, through the open reader (lease-t3 serve keeps it open). A quarter of each batch are helpers.")
	fmt.Println()
	fmt.Println("| owners | p50 | p99 | max |")
	fmt.Println("|---|---|---|---|")
	for _, n := range []int{1, 10, 50, 200} {
		for range 20 {
			r.Phases(ctx, pick(n))
		}
		ds := make([]time.Duration, runs)
		for i := range ds {
			owners := pick(n)
			t0 := time.Now()
			r.Phases(ctx, owners)
			ds[i] = time.Since(t0)
		}
		slices.Sort(ds)
		fmt.Printf("| %d | %s | %s | %s |\n", n, ms(ds[len(ds)/2]), ms(ds[len(ds)*99/100]), ms(ds[len(ds)-1]))
	}
	t0 := time.Now()
	r2, err := t3.Open(r.Path)
	check.Must(err)
	r2.Phases(ctx, pick(10))
	r2.Close()
	fmt.Printf("\nA first batch of 10 on a freshly opened reader: %s. Load %s.\n", ms(time.Since(t0)), check.LoadAvg())
}

// ---------- helpers ----------

func column(ctx context.Context, db *sql.DB, q string) []string {
	rows, err := db.QueryContext(ctx, q)
	check.Must(err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s sql.NullString
		check.Must(rows.Scan(&s))
		if s.Valid {
			out = append(out, s.String)
		}
	}
	check.Must(rows.Err())
	return out
}

func ms(d time.Duration) string { return fmt.Sprintf("%.2f ms", float64(d.Microseconds())/1000) }

func size(p string) string {
	fi, err := os.Stat(p)
	if err != nil {
		return "absent"
	}
	return fmt.Sprintf("%.1f GB", float64(fi.Size())/1e9)
}

type helperState struct {
	status, at, agent string
	start, finish     string
}

func (h helperState) coversCompletion(start, finish string) bool {
	if h.status != "completed" || start != h.start {
		return false
	}
	from, err1 := time.Parse(time.RFC3339Nano, start)
	to, err2 := time.Parse(time.RFC3339Nano, finish)
	end, err3 := time.Parse(time.RFC3339Nano, h.finish)
	return err1 == nil && err2 == nil && err3 == nil && !to.Before(from) && !to.After(end)
}

// deciding folds a thread's run statuses the way lease-t3 reads its runs.
func deciding(runs map[string]string) string {
	out := ""
	for _, st := range runs {
		out = t3.FoldRun(out, st)
	}
	return out
}

// helperPhase is the classifier's reading of a subagent status.
var helperPhase = func() map[string]t3.Phase {
	m := map[string]t3.Phase{}
	for _, st := range []string{"running", "completed", "failed", "cancelled", "interrupted", "queued"} {
		p, _ := t3.Classify(t3.Owner{Thread: "t", Agent: "a"}, t3.Thread{Found: true}, t3.Helper{Found: true, Status: st})
		m[st] = p
	}
	return m
}()

func seconds(from, to string) float64 {
	a, err1 := time.Parse(time.RFC3339Nano, from)
	b, err2 := time.Parse(time.RFC3339Nano, to)
	if err1 != nil || err2 != nil {
		return 0
	}
	return b.Sub(a).Seconds()
}

func first(ss []string, n int) []string { return ss[:min(n, len(ss))] }
