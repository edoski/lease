package t3

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

// T3's own CREATE statements for the pinned tables (statev2.sqlite,
// T3 Code 0.1.10-nightly.20261113, read 30 Nov 2026; the runs table read
// 2 Dec 2026).
const t3Schema = `
CREATE TABLE orchestration_v2_projection_threads (
      thread_id TEXT PRIMARY KEY,
      project_id TEXT NOT NULL,
      title TEXT NOT NULL,
      default_provider TEXT NOT NULL,
      runtime_mode TEXT NOT NULL,
      interaction_mode TEXT NOT NULL,
      active_provider_thread_id TEXT,
      created_at TEXT NOT NULL,
      updated_at TEXT NOT NULL,
      archived_at TEXT,
      deleted_at TEXT,
      payload_json TEXT NOT NULL
    , provider_instance_id TEXT);
CREATE TABLE orchestration_v2_projection_subagents (
      subagent_id TEXT PRIMARY KEY,
      thread_id TEXT NOT NULL,
      run_id TEXT,
      parent_node_id TEXT NOT NULL,
      provider TEXT NOT NULL,
      provider_thread_id TEXT,
      child_thread_id TEXT,
      origin TEXT NOT NULL,
      status TEXT NOT NULL,
      started_at TEXT,
      completed_at TEXT,
      updated_at TEXT NOT NULL,
      payload_json TEXT NOT NULL
    , driver TEXT, provider_instance_id TEXT, completion_delivery_state TEXT);
CREATE TABLE orchestration_v2_projection_runs (
      run_id TEXT PRIMARY KEY,
      thread_id TEXT NOT NULL,
      ordinal INTEGER NOT NULL,
      provider TEXT NOT NULL,
      provider_thread_id TEXT,
      status TEXT NOT NULL,
      requested_at TEXT NOT NULL,
      completed_at TEXT,
      payload_json TEXT NOT NULL
    , provider_instance_id TEXT);
CREATE TABLE orchestration_v2_projection_metadata (
      projection_name TEXT PRIMARY KEY,
      schema_version INTEGER NOT NULL,
      last_sequence INTEGER NOT NULL,
      updated_at TEXT NOT NULL
    );
INSERT INTO orchestration_v2_projection_metadata VALUES ('thread-projections', 2, 1, '2026-11-30T20:20:45.114Z');
`

type fixture struct {
	t    *testing.T
	path string
	db   *sql.DB
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "statev2.sqlite")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &fixture{t: t, path: path, db: db}
	f.exec("PRAGMA journal_mode=WAL")
	f.exec(t3Schema)
	return f
}

func (f *fixture) exec(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.Exec(q, args...); err != nil {
		f.t.Fatalf("%s: %v", q, err)
	}
}

// thread writes a thread row the way T3 does; settled is the payload's
// settledOverride (nil for JSON null) and parent its lineage parent.
func (f *fixture) thread(id, title string, settled any, deleted bool, parent string) {
	f.t.Helper()
	p := map[string]any{"id": id, "title": title, "settledOverride": settled, "deletedAt": nil,
		"lineage": map[string]any{"parentThreadId": nilIfEmpty(parent)}}
	var del any
	if deleted {
		del = "2026-11-30T20:00:00.000Z"
		p["deletedAt"] = del
	}
	b, _ := json.Marshal(p)
	f.exec(`INSERT OR REPLACE INTO orchestration_v2_projection_threads
		(thread_id, project_id, title, default_provider, runtime_mode, interaction_mode, created_at, updated_at, deleted_at, payload_json)
		VALUES (?, 'p', ?, 'claudeAgent', 'full-access', 'default', 'now', 'now', ?, ?)`, id, title, del, string(b))
}

func (f *fixture) helper(thread, agent, status string) {
	f.t.Helper()
	b, _ := json.Marshal(map[string]any{"nativeTaskRef": map[string]any{"driver": "claudeAgent", "nativeId": agent, "strength": "strong"}, "status": status})
	f.exec(`INSERT OR REPLACE INTO orchestration_v2_projection_subagents
		(subagent_id, thread_id, parent_node_id, provider, origin, status, updated_at, payload_json)
		VALUES (?, ?, 'n', 'claudeAgent', 'provider_native', ?, 'now', ?)`,
		"node:provider:claudeAgent:native-item:task%3A"+agent, thread, status, string(b))
}

// run writes a thread's run row the way T3 does, at the given ordinal.
func (f *fixture) run(thread string, ordinal int, status string) {
	f.t.Helper()
	id := fmt.Sprintf("run:thread:%s:ordinal:%d", thread, ordinal)
	b, _ := json.Marshal(map[string]any{"id": id, "threadId": thread, "ordinal": ordinal, "status": status})
	f.exec(`INSERT OR REPLACE INTO orchestration_v2_projection_runs
		(run_id, thread_id, ordinal, provider, status, requested_at, payload_json)
		VALUES (?, ?, ?, 'claudeAgent', ?, 'now', ?)`, id, thread, ordinal, status, string(b))
}

func nilIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *fixture) reader() *Reader {
	f.t.Helper()
	r, err := Open(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { r.Close() })
	return r
}
