// Command shadowcheck judges L9's shadow window (docs/design.md §14): it
// reads lease-t3's shadow answers from <root>/shadow.jsonl and T3's own
// thread record, both read-only, and prints
//
//  1. every ended answer given while its thread was open (must be none), and
//  2. every settled or deleted thread's leases, each with the ended answer
//     that named it, or why none has yet.
//
// The truth is T3's own timestamps (settledAt, unsettledAt, deleted_at and a
// helper's completed_at), fields lease-t3's classifier does not read, so a
// classifier bug cannot hide here.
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
	"strings"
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
	Fresh  bool      `json:"fresh"`
	Why    string    `json:"why"`
	Leases []string  `json:"leases"`
}

// thread is T3's record of one thread; a zero time is unset.
type thread struct {
	title                       string
	found                       bool
	settled, unsettled, deleted time.Time
}

// closedAt is when the thread closed, or zero if it is open now.
func (t thread) closedAt() time.Time {
	switch {
	case !t.deleted.IsZero():
		return t.deleted
	default:
		return t.settled // cleared by a reopen
	}
}

// openAt reports whether the thread was open at time at. A thread reopened
// after at may have been settled at at; T3 keeps no earlier settle, so that
// case is not judged (ok false).
func (t thread) openAt(at time.Time) (open, ok bool) {
	if c := t.closedAt(); !c.IsZero() && !c.After(at) {
		return false, true
	}
	if t.unsettled.After(at) {
		return false, false
	}
	return true, true
}

// helper is T3's record of one subagent of a thread.
type helper struct {
	status    string
	completed time.Time
	found     bool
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
	fmt.Printf("# lease shadow window, %s\n\n", time.Now().UTC().Format(time.RFC3339))
	fmt.Printf("Log %s: %d answers", *logPath, len(answers))
	if len(answers) > 0 {
		fmt.Printf(" from %s to %s", answers[0].At.Format(time.RFC3339), answers[len(answers)-1].At.Format(time.RFC3339))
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
	fmt.Printf("Owners: %d; answers by phase: active %d, ended %d, unknown %d.\n\n", len(owners), phases["active"], phases["ended"], phases["unknown"])

	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: *dbPath}).EscapedPath()+"?mode=ro&_pragma=query_only(1)")
	check(err)
	db.SetMaxOpenConns(1)
	threads, helpers := readT3(context.Background(), db, owners)

	failed := false
	failed = endedWhileOpen(answers, owners, threads, helpers) || failed
	f, judged := settledLeases(answers, owners, threads)
	failed = f || failed
	unknowns(answers)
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

// readT3 reads each named thread's and helper's record from T3's database.
func readT3(ctx context.Context, db *sql.DB, owners map[string]t3.Owner) (map[string]thread, map[[2]string]helper) {
	threads := map[string]thread{}
	helpers := map[[2]string]helper{}
	for _, o := range owners {
		if _, seen := threads[o.Thread]; !seen {
			var title, settled, unsettled, deleted sql.NullString
			err := db.QueryRowContext(ctx, `SELECT title, json_extract(payload_json, '$.settledAt'),
				json_extract(payload_json, '$.unsettledAt'), deleted_at
				FROM orchestration_v2_projection_threads WHERE thread_id = ?`, o.Thread).Scan(&title, &settled, &unsettled, &deleted)
			if err != nil && err != sql.ErrNoRows {
				check(err)
			}
			threads[o.Thread] = thread{title: title.String, found: err == nil,
				settled: stamp(settled), unsettled: stamp(unsettled), deleted: stamp(deleted)}
		}
		if o.Agent != "" {
			var status, completed sql.NullString
			err := db.QueryRowContext(ctx, `SELECT status, completed_at FROM orchestration_v2_projection_subagents
				WHERE thread_id = ? AND json_extract(payload_json, '$.nativeTaskRef.nativeId') = ?
				ORDER BY updated_at DESC LIMIT 1`, o.Thread, o.Agent).Scan(&status, &completed)
			if err != nil && err != sql.ErrNoRows {
				check(err)
			}
			helpers[[2]string{o.Thread, o.Agent}] = helper{status: status.String, completed: stamp(completed), found: err == nil}
		}
	}
	return threads, helpers
}

func stamp(s sql.NullString) time.Time {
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
// owner was open: its thread open and, for a helper, its row not yet ended.
func endedWhileOpen(answers []answer, owners map[string]t3.Owner, threads map[string]thread, helpers map[[2]string]helper) bool {
	var wrong, unjudged []string
	for _, a := range answers {
		o, ok := owners[a.Owner]
		if a.Phase != "ended" || !ok {
			continue
		}
		th := threads[o.Thread]
		open, judged := th.openAt(a.At)
		if !judged {
			unjudged = append(unjudged, fmt.Sprintf("%s at %s: reopened at %s", a.Owner, a.At.Format(time.RFC3339), th.unsettled.Format(time.RFC3339)))
			continue
		}
		if !open {
			continue
		}
		if o.Agent != "" {
			h := helpers[[2]string{o.Thread, o.Agent}]
			if h.found && h.status != "running" && !h.completed.IsZero() && !h.completed.After(a.At) {
				continue
			}
		}
		wrong = append(wrong, fmt.Sprintf("%s (%q) at %s: %s", a.Owner, th.title, a.At.Format(time.RFC3339), a.Why))
	}
	fmt.Printf("## 1. Ended answers while the owner was open: %d\n\n", len(wrong))
	list(wrong)
	if len(unjudged) > 0 {
		fmt.Printf("Not judged, the thread reopened after the answer (T3 keeps no earlier settle): %d\n", len(unjudged))
		list(unjudged)
	}
	fmt.Println()
	return len(wrong) > 0
}

// settledLeases lists every lease named for an owner whose thread is closed
// now, with the ended answer that named it after the close, or the last
// answer if none did. An answer other than ended after the close fails.
func settledLeases(answers []answer, owners map[string]t3.Owner, threads map[string]thread) (failed bool, judged int) {
	type seen struct {
		owner    string
		ended    *answer // first ended answer after the close naming it
		last     *answer // last answer naming it
		notEnded *answer // an answer after the close other than ended
	}
	byLease := map[string]*seen{}
	var keys []string
	for i := range answers {
		a := &answers[i]
		o, ok := owners[a.Owner]
		if !ok {
			continue
		}
		closed := threads[o.Thread].closedAt()
		if closed.IsZero() {
			continue
		}
		for _, l := range a.Leases {
			k := a.Owner + " " + l
			s := byLease[k]
			if s == nil {
				s = &seen{owner: a.Owner}
				byLease[k] = s
				keys = append(keys, k)
			}
			s.last = a
			if a.At.Before(closed) {
				continue
			}
			if a.Phase == "ended" && s.ended == nil {
				s.ended = a
			} else if a.Phase != "ended" && s.notEnded == nil {
				s.notEnded = a
			}
		}
	}
	slices.Sort(keys)
	fmt.Printf("## 2. Settled or deleted threads' leases: %d\n\n", len(keys))
	for _, k := range keys {
		s := byLease[k]
		o := owners[s.owner]
		th := threads[o.Thread]
		lease := strings.TrimPrefix(k, s.owner+" ")
		head := fmt.Sprintf("- %s of %s (%q), closed %s: ", lease, s.owner, th.title, th.closedAt().Format(time.RFC3339))
		switch {
		case s.notEnded != nil:
			failed = true
			judged++
			fmt.Printf("%s**%s after the close** at %s (%s)\n", head, s.notEnded.Phase, s.notEnded.At.Format(time.RFC3339), s.notEnded.Why)
		case s.ended != nil:
			judged++
			fmt.Printf("%sended at %s, batch %d (%s)\n", head, s.ended.At.Format(time.RFC3339), s.ended.Batch, s.ended.Why)
		default:
			fmt.Printf("%snot asked since the close; last %s at %s\n", head, s.last.Phase, s.last.At.Format(time.RFC3339))
		}
	}
	fmt.Println()
	return failed, judged
}

// unknowns lists owners answered unknown: the core keeps their leases, so a
// schema change or a missing row shows here first.
func unknowns(answers []answer) {
	why := map[string]string{}
	for _, a := range answers {
		if a.Phase != "active" && a.Phase != "ended" {
			why[a.Owner] = a.Why
		}
	}
	fmt.Printf("## 3. Owners answered unknown: %d\n\n", len(why))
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
