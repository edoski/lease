// Command shadowcheck judges L9's shadow window (docs/design.md §14): it
// reads lease-t3's shadow answers from <root>/shadow.jsonl and T3's own
// record, both read-only, and prints
//
//  1. every ended answer given while its owner was open (must be none), and
//  2. every settled or deleted thread's leases, each with the ended answer
//     that named it after the close, or why none has yet.
//
// The truth is T3's event log (each thread event's snapshot of settledAt and
// deletedAt, each helper's status updates) and, where T3 pruned the log, the
// projection row's settledAt, unsettledAt, deleted_at and completed_at:
// fields lease-t3's classifier does not read, so a classifier bug cannot
// hide here. An answer within 5 s of a transition, or one the record cannot
// place, is listed as not judged.
//
//	go run ./scripts/shadowcheck [--log PATH] [--db PATH] [--since RFC3339]
//
// It prints PASSED, FAILED (exit 1) or INCONCLUSIVE (exit 2: no settled
// thread's lease was asked about after its settle, so the window proves
// nothing about deletes). Rerun it any time; it writes nothing.
package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/edoski/lease/config"
	"github.com/edoski/lease/t3"
)

// answer is one shadow.jsonl line: one owner's answer in one batch, with the
// leases it owned and, as held:<id>, held (docs/cli.md, For L9).
type answer struct {
	At     time.Time `json:"at"`
	Batch  uint64    `json:"batch"`
	Owner  string    `json:"owner"`
	Phase  string    `json:"phase"`
	Why    string    `json:"why"`
	Leases []string  `json:"leases"`
}

func main() {
	root, err := config.Root()
	check(err)
	logPath := flag.String("log", filepath.Join(string(root), "shadow.jsonl"), "lease-t3's shadow answers")
	dbPath := flag.String("db", t3.DefaultDB(), "T3's state database")
	sinceFlag := flag.String("since", "", "judge only answers at or after this time (RFC3339)")
	flag.Parse()
	var since time.Time
	if *sinceFlag != "" {
		since, err = time.Parse(time.RFC3339, *sinceFlag)
		check(err)
	}

	answers, bad := readLog(*logPath, since)
	fmt.Printf("# lease shadow window, %s\n\n", stamp(time.Now()))
	fmt.Printf("Log %s: %d answers", *logPath, len(answers))
	if len(answers) > 0 {
		fmt.Printf(" from %s to %s", stamp(answers[0].At), stamp(answers[len(answers)-1].At))
	}
	if bad > 0 {
		fmt.Printf(", %d unreadable lines skipped", bad)
	}
	fmt.Printf(". T3: %s.\n", *dbPath)

	owners := map[string]t3.Owner{}
	phases := map[string]int{}
	for _, a := range answers {
		phases[a.Phase]++
		if o, err := t3.ParseOwner(a.Owner); err == nil {
			owners[a.Owner] = o
		}
	}
	fmt.Printf("Owners: %d; answers by phase: active %d, ended %d, other %d.\n\n", len(owners), phases["active"], phases["ended"], len(answers)-phases["active"]-phases["ended"])

	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: *dbPath}).EscapedPath()+"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)")
	check(err)
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	checkVersion(ctx, db)
	threads, helpers, titles := readT3(ctx, db, owners)

	failed := endedWhileOpen(answers, owners, threads, helpers, titles)
	f, judged := settledLeases(answers, owners, threads, titles)
	failed = f || failed
	others(answers)
	switch {
	case failed:
		fmt.Println("\nFAILED")
		os.Exit(1)
	case judged == 0:
		fmt.Println("\nINCONCLUSIVE: no settled thread's lease was asked about after its settle")
		os.Exit(2)
	}
	fmt.Println("\nPASSED")
}

func readLog(path string, since time.Time) ([]answer, int) {
	f, err := os.Open(path)
	if os.IsNotExist(err) {
		return nil, 0
	}
	check(err)
	defer f.Close()
	var out []answer
	bad := 0
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for sc.Scan() {
		var a answer
		if json.Unmarshal(sc.Bytes(), &a) != nil || a.Owner == "" {
			bad++
			continue
		}
		if !a.At.Before(since) {
			out = append(out, a)
		}
	}
	check(sc.Err())
	return out, bad
}

// checkVersion stops unless T3's thread projection is at the version
// lease-t3 pins (docs/lease-t3.md), so moved fields never read as open.
func checkVersion(ctx context.Context, db *sql.DB) {
	var v int64
	check(db.QueryRowContext(ctx, `SELECT schema_version FROM orchestration_v2_projection_metadata
		WHERE projection_name = 'thread-projections'`).Scan(&v))
	if v != 2 {
		check(fmt.Errorf("T3's thread-projections is at version %d; this check reads version 2", v))
	}
}

// readT3 reads each named thread's and helper's history from T3's database.
func readT3(ctx context.Context, db *sql.DB, owners map[string]t3.Owner) (map[string]history, map[[2]string]history, map[string]string) {
	threads := map[string]history{}
	helpers := map[[2]string]history{}
	titles := map[string]string{}
	for _, o := range owners {
		if _, seen := threads[o.Thread]; !seen {
			var title, settled, unsettled, deleted sql.NullString
			err := db.QueryRowContext(ctx, `SELECT title, json_extract(payload_json, '$.settledAt'),
				json_extract(payload_json, '$.unsettledAt'), deleted_at
				FROM orchestration_v2_projection_threads WHERE thread_id = ?`, o.Thread).Scan(&title, &settled, &unsettled, &deleted)
			if err != sql.ErrNoRows {
				check(err)
			}
			titles[o.Thread] = title.String
			threads[o.Thread] = history{found: err == nil, settled: parseTime(settled), unsettled: parseTime(unsettled), deleted: parseTime(deleted),
				snaps: snaps(ctx, db, `SELECT occurred_at, json_extract(payload_json, '$.settledAt') IS NULL AND json_extract(payload_json, '$.deletedAt') IS NULL
					FROM orchestration_events WHERE application_event_version = 2 AND aggregate_kind = 'thread' AND stream_id = ?
					AND event_type LIKE 'thread.%' AND json_type(payload_json, '$.settledOverride') IS NOT NULL ORDER BY sequence`, o.Thread)}
		}
		if o.Agent != "" {
			var status, completed sql.NullString
			err := db.QueryRowContext(ctx, `SELECT status, completed_at FROM orchestration_v2_projection_subagents
				WHERE thread_id = ? AND json_extract(payload_json, '$.nativeTaskRef.nativeId') = ?
				ORDER BY status = 'running' DESC, updated_at DESC LIMIT 1`, o.Thread, o.Agent).Scan(&status, &completed)
			if err != sql.ErrNoRows {
				check(err)
			}
			helpers[[2]string{o.Thread, o.Agent}] = history{helper: true, found: err == nil, running: status.String == "running", completed: parseTime(completed),
				snaps: snaps(ctx, db, `SELECT occurred_at, json_extract(payload_json, '$.status') = 'running'
					FROM orchestration_events WHERE application_event_version = 2 AND aggregate_kind = 'thread' AND stream_id = ?
					AND event_type = 'subagent.updated' AND json_extract(payload_json, '$.nativeTaskRef.nativeId') = ? ORDER BY sequence`, o.Thread, o.Agent)}
		}
	}
	return threads, helpers, titles
}

func snaps(ctx context.Context, db *sql.DB, q string, args ...any) []snap {
	rows, err := db.QueryContext(ctx, q, args...)
	check(err)
	defer rows.Close()
	var out []snap
	for rows.Next() {
		var at sql.NullString
		var isOpen bool
		check(rows.Scan(&at, &isOpen))
		out = append(out, snap{at: parseTime(at), open: isOpen})
	}
	check(rows.Err())
	return out
}

func parseTime(s sql.NullString) time.Time {
	if !s.Valid {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s.String)
	if err != nil {
		check(fmt.Errorf("T3 timestamp %q: %v", s.String, err))
	}
	return t
}

// endedWhileOpen lists every ended answer given while T3's record says the
// owner was open: its thread open and, for a helper, the helper running.
func endedWhileOpen(answers []answer, owners map[string]t3.Owner, threads map[string]history, helpers map[[2]string]history, titles map[string]string) bool {
	var wrong, unjudgedList []string
	for _, a := range answers {
		o, ok := owners[a.Owner]
		if a.Phase != "ended" || !ok {
			continue
		}
		v, why := threads[o.Thread].at(a.At)
		if v == open && o.Agent != "" {
			v, why = helpers[[2]string{o.Thread, o.Agent}].at(a.At)
		}
		switch v {
		case open:
			wrong = append(wrong, fmt.Sprintf("%s (%q) at %s: %s", a.Owner, titles[o.Thread], stamp(a.At), a.Why))
		case unjudged:
			unjudgedList = append(unjudgedList, fmt.Sprintf("%s at %s: %s", a.Owner, stamp(a.At), why))
		}
	}
	fmt.Printf("## 1. Ended answers while the owner was open: %d\n\n", len(wrong))
	list(wrong)
	if len(unjudgedList) > 0 {
		fmt.Printf("Not judged: %d\n", len(unjudgedList))
		list(unjudgedList)
	}
	fmt.Println()
	return len(wrong) > 0
}

// settledLeases lists every lease named for an owner whose thread is closed
// now, with the ended answer that named it after the close, or the last
// answer if none did. An active answer more than 5 s after the close fails;
// an unknown one is listed, since the core keeps a lease on unknown.
func settledLeases(answers []answer, owners map[string]t3.Owner, threads map[string]history, titles map[string]string) (failed bool, judged int) {
	type seen struct {
		owner, lease  string
		ended, active *answer // the first such answer after the close
		last          *answer
	}
	byLease := map[[2]string]*seen{}
	var keys [][2]string
	for i := range answers {
		a := &answers[i]
		o, ok := owners[a.Owner]
		if !ok {
			continue
		}
		since := threads[o.Thread].closedSince()
		if since.IsZero() {
			continue
		}
		for _, l := range a.Leases {
			k := [2]string{a.Owner, l}
			s := byLease[k]
			if s == nil {
				s = &seen{owner: a.Owner, lease: l}
				byLease[k] = s
				keys = append(keys, k)
			}
			s.last = a
			if a.At.Before(since.Add(grace)) {
				continue
			}
			switch {
			case a.Phase == "ended" && s.ended == nil:
				s.ended = a
			case a.Phase == "active" && s.active == nil:
				s.active = a
			}
		}
	}
	slices.SortFunc(keys, func(x, y [2]string) int { return slices.Compare(x[:], y[:]) })
	fmt.Printf("## 2. Settled or deleted threads' leases: %d\n\n", len(keys))
	for _, k := range keys {
		s := byLease[k]
		o := owners[s.owner]
		head := fmt.Sprintf("- %s of %s (%q), closed %s: ", s.lease, s.owner, titles[o.Thread], stamp(threads[o.Thread].closedSince()))
		switch {
		case s.active != nil:
			failed = true
			judged++
			fmt.Printf("%s**active after the close** at %s (%s)\n", head, stamp(s.active.At), s.active.Why)
		case s.ended != nil:
			judged++
			fmt.Printf("%sended at %s, batch %d (%s)\n", head, stamp(s.ended.At), s.ended.Batch, s.ended.Why)
		default:
			fmt.Printf("%sno ended answer since the close; last %s at %s (%s)\n", head, s.last.Phase, stamp(s.last.At), s.last.Why)
		}
	}
	fmt.Println()
	return failed, judged
}

// others lists owners answered neither active nor ended: the core keeps
// their leases, so a schema change or a missing row shows here first.
func others(answers []answer) {
	why := map[string]string{}
	for _, a := range answers {
		if a.Phase != "active" && a.Phase != "ended" {
			why[a.Owner] = a.Phase + ", " + a.Why
		}
	}
	fmt.Printf("## 3. Owners answered neither active nor ended: %d\n\n", len(why))
	var out []string
	for o, w := range why {
		out = append(out, o+": "+w)
	}
	slices.Sort(out)
	list(out)
}

func list(ss []string) {
	for _, s := range ss {
		fmt.Println("- " + s)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "shadowcheck:", err)
		os.Exit(3)
	}
}
