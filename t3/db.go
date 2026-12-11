package t3

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// DefaultDB is T3's state database: $T3CODE_HOME/userdata/statev2.sqlite,
// with T3CODE_HOME defaulting to ~/.t3.
func DefaultDB() string {
	home := os.Getenv("T3CODE_HOME")
	if home == "" {
		h, _ := os.UserHomeDir()
		home = filepath.Join(h, ".t3")
	}
	return filepath.Join(home, "userdata", "statev2.sqlite")
}

// The pin: the one schema lease-t3 reads. Each column it reads, with its
// declared type, and the thread projection's own schema version, which T3
// bumps when it changes what the projection means. A database that differs
// in any of these answers unknown for every owner.
const (
	threadsTable     = "orchestration_v2_projection_threads"
	subagentsTable   = "orchestration_v2_projection_subagents"
	runsTable        = "orchestration_v2_projection_runs"
	metadataTable    = "orchestration_v2_projection_metadata"
	projectionName   = "thread-projections"
	projectionSchema = 2
)

var pinnedColumns = map[string]map[string]string{
	threadsTable:   {"thread_id": "TEXT", "title": "TEXT", "deleted_at": "TEXT", "payload_json": "TEXT"},
	subagentsTable: {"thread_id": "TEXT", "status": "TEXT", "payload_json": "TEXT"},
	runsTable:      {"thread_id": "TEXT", "status": "TEXT"},
	metadataTable:  {"projection_name": "TEXT", "schema_version": "INTEGER"},
}

// Reader reads T3's state database read-only. It keeps no cache: every call
// reads the durable record in its own read transaction, so every answer is
// fresh.
type Reader struct {
	db   *sql.DB
	Path string
}

// Open opens the database read-only. A missing file is an error, which the
// caller answers as unknown.
func Open(path string) (*Reader, error) {
	if _, err := os.Stat(path); err != nil {
		return nil, err
	}
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Reader{db: db, Path: path}, nil
}

func (r *Reader) Close() error { return r.db.Close() }

// Result is one owner's answer.
type Result struct {
	Owner  string
	Phase  Phase
	Why    string
	Absent bool // the record was read and holds no such thread, or the owner is not a t3:thread/ form
}

// Phases answers a batch of owners in one read transaction.
func (r *Reader) Phases(ctx context.Context, owners []string) []Result {
	out := make([]Result, len(owners))
	parsed := make([]Owner, len(owners))
	var threads, agents []string
	for i, s := range owners {
		out[i] = Result{Owner: s, Phase: Unknown}
		o, err := ParseOwner(s)
		if err != nil {
			out[i].Why, out[i].Absent = err.Error(), true
			continue
		}
		parsed[i] = o
		threads = append(threads, o.Thread)
		if o.Agent != "" {
			agents = append(agents, o.Agent)
		}
	}
	if len(threads) == 0 {
		return out
	}
	recs, helpers, err := r.read(ctx, threads, agents)
	for i, o := range parsed {
		if o.Thread == "" {
			continue
		}
		if err != nil {
			out[i].Why = err.Error()
			continue
		}
		out[i].Phase, out[i].Why = Classify(o, recs[o.Thread], helpers[[2]string{o.Thread, o.Agent}])
		out[i].Absent = !recs[o.Thread].Found
	}
	return out
}

func (r *Reader) read(ctx context.Context, threads, agents []string) (map[string]Thread, map[[2]string]Helper, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, unreachable(err)
	}
	defer tx.Rollback()
	if err := checkPin(ctx, tx); err != nil {
		return nil, nil, err
	}
	recs, err := readThreads(ctx, tx, threads)
	if err != nil {
		return nil, nil, err
	}
	if err := readRuns(ctx, tx, threads, recs); err != nil {
		return nil, nil, err
	}
	helpers := map[[2]string]Helper{}
	if len(agents) > 0 {
		helpers, err = readHelpers(ctx, tx, threads, agents)
	}
	return recs, helpers, err
}

func unreachable(err error) error { return fmt.Errorf("T3's database unreachable: %v", err) }

// checkPin fails unless the database has the pinned schema.
func checkPin(ctx context.Context, q querier) error {
	for table, want := range pinnedColumns {
		rows, err := q.QueryContext(ctx, "SELECT name, type FROM pragma_table_info(?)", table)
		if err != nil {
			return unreachable(err)
		}
		got := map[string]string{}
		for rows.Next() {
			var name, typ string
			if err := rows.Scan(&name, &typ); err != nil {
				rows.Close()
				return unreachable(err)
			}
			got[name] = strings.ToUpper(typ)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return unreachable(err)
		}
		for col, typ := range want {
			if got[col] != typ {
				return fmt.Errorf("unpinned schema: %s.%s is %q, pinned %s", table, col, got[col], typ)
			}
		}
	}
	var v int64
	err := q.QueryRowContext(ctx, "SELECT schema_version FROM "+metadataTable+" WHERE projection_name = ?", projectionName).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("unpinned schema: no %s version", projectionName)
	}
	if err != nil {
		return unreachable(err)
	}
	if v != projectionSchema {
		return fmt.Errorf("unpinned schema: %s version %d, pinned %d", projectionName, v, projectionSchema)
	}
	return nil
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func readThreads(ctx context.Context, q querier, ids []string) (map[string]Thread, error) {
	rows, err := q.QueryContext(ctx, `SELECT thread_id, title, deleted_at IS NOT NULL,
		json_type(payload_json, '$.settledOverride'), json_extract(payload_json, '$.settledOverride')
		FROM `+threadsTable+` WHERE thread_id IN (`+marks(len(ids))+`)`, anys(ids)...)
	if err != nil {
		return nil, unreachable(err)
	}
	defer rows.Close()
	recs := map[string]Thread{}
	for rows.Next() {
		var id, title string
		var deleted bool
		var kind, settled sql.NullString
		if err := rows.Scan(&id, &title, &deleted, &kind, &settled); err != nil {
			return nil, unreachable(err)
		}
		recs[id] = ThreadRecord(title, deleted, kind, settled)
	}
	return recs, rows.Err()
}

// ThreadRecord builds a thread's record from its row: kind is
// json_type(payload_json, '$.settledOverride') and settled its value.
func ThreadRecord(title string, deleted bool, kind, settled sql.NullString) Thread {
	t := Thread{Found: true, Title: title, Deleted: deleted}
	switch kind.String {
	case "null":
	case "text":
		t.Settled = &settled.String
	default: // the key is missing or not a string: outside the pin
		s := "<" + kind.String + ">"
		t.Settled = &s
	}
	return t
}

// readRuns sets each thread's deciding run status. Only runs outside the
// pinned ended statuses are read, through T3's (thread_id, status) index. A
// NULL status is read too, as one outside the pin: SQL's NOT IN drops it.
func readRuns(ctx context.Context, q querier, ids []string, recs map[string]Thread) error {
	var ended []string
	for st, inFlight := range runInFlight {
		if !inFlight {
			ended = append(ended, st)
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT thread_id, status FROM `+runsTable+`
		WHERE thread_id IN (`+marks(len(ids))+`) AND (status IS NULL OR status NOT IN (`+marks(len(ended))+`))`,
		append(anys(ids), anys(ended)...)...)
	if err != nil {
		return unreachable(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var status sql.NullString
		if err := rows.Scan(&id, &status); err != nil {
			return unreachable(err)
		}
		if !status.Valid {
			status.String = "<null>"
		}
		if t, ok := recs[id]; ok {
			t.Run = FoldRun(t.Run, status.String)
			recs[id] = t
		}
	}
	return rows.Err()
}

func readHelpers(ctx context.Context, q querier, threads, agents []string) (map[[2]string]Helper, error) {
	rows, err := q.QueryContext(ctx, `SELECT thread_id, json_extract(payload_json, '$.nativeTaskRef.nativeId'), status
		FROM `+subagentsTable+` WHERE thread_id IN (`+marks(len(threads))+`)
		AND json_extract(payload_json, '$.nativeTaskRef.nativeId') IN (`+marks(len(agents))+`)`,
		append(anys(threads), anys(agents)...)...)
	if err != nil {
		return nil, unreachable(err)
	}
	defer rows.Close()
	hs := map[[2]string]Helper{}
	for rows.Next() {
		var thread, agent, status string
		if err := rows.Scan(&thread, &agent, &status); err != nil {
			return nil, unreachable(err)
		}
		k := [2]string{thread, agent}
		hs[k] = Helper{Found: true, Status: mergeStatus(hs[k], status)}
	}
	return hs, rows.Err()
}

// mergeStatus folds two rows of one helper: running wins, then a status
// outside the pin, then any ended one.
func mergeStatus(h Helper, status string) string {
	rank := func(s string) int {
		switch p, ok := helperStatus[s]; {
		case !ok:
			return 1
		case p == Active:
			return 2
		}
		return 0
	}
	if h.Found && rank(h.Status) >= rank(status) {
		return h.Status
	}
	return status
}

// Ancestors names an owner's ancestors, parent first, root last: a helper's
// thread, then each thread's lineage parent.
func (r *Reader) Ancestors(ctx context.Context, owner string) ([]string, error) {
	o, err := ParseOwner(owner)
	if err != nil {
		return nil, err
	}
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, unreachable(err)
	}
	defer tx.Rollback()
	if err := checkPin(ctx, tx); err != nil {
		return nil, err
	}
	var out []string
	if o.Agent != "" {
		out = append(out, ThreadOwner(o.Thread))
	}
	seen := map[string]bool{o.Thread: true}
	for id := o.Thread; len(seen) <= 64; {
		var parent sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT json_extract(payload_json, '$.lineage.parentThreadId') FROM `+threadsTable+` WHERE thread_id = ?`, id).Scan(&parent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, unreachable(err)
		}
		if err != nil || !parent.Valid || parent.String == "" || seen[parent.String] {
			break
		}
		id = parent.String
		seen[id] = true
		out = append(out, ThreadOwner(id))
	}
	return out, nil
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func anys(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
