package main

import (
	"database/sql"
	"testing"
)

func TestReplayHelperCompletion(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE TABLE orchestration_events (
		sequence INTEGER PRIMARY KEY, stream_id, event_type, payload_json, occurred_at,
		application_event_version DEFAULT 2, aggregate_kind DEFAULT 'thread')`)
	const start = "2026-12-11T22:02:54.000Z"
	const end = "2026-12-11T22:05:02.608Z"
	exec(`INSERT INTO orchestration_events (stream_id,event_type,payload_json,occurred_at)
		VALUES ('parent','subagent.updated',json_object('nativeTaskRef',json_object('nativeId','a'),
		'childThreadId','child','status','completed','startedAt',?,'completedAt',?),?)`, start, end, end)

	for _, tc := range []struct {
		name, event, status, from, to string
		work                          int
	}{
		{"late receipt", "provider-turn.updated", "completed", start, "2026-12-11T22:05:02.000Z", 0},
		{"still running", "provider-turn.updated", "running", start, "", 1},
		{"late finish", "provider-turn.updated", "completed", start, "2026-12-11T22:05:02.609Z", 1},
		{"different turn", "provider-turn.updated", "completed", "2026-12-11T22:02:55Z", end, 1},
		{"missing finish", "provider-turn.updated", "completed", start, "", 1},
		{"finish before start", "provider-turn.updated", "completed", start, "2026-12-11T22:02:53Z", 1},
		{"tool call", "turn-item.updated", "completed", start, end, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exec(`DELETE FROM orchestration_events WHERE stream_id='child'`)
			exec(`INSERT INTO orchestration_events (stream_id,event_type,payload_json,occurred_at)
				VALUES ('child',?,json_object('status',?,'startedAt',?,'completedAt',?,'type','tool_call'),
				'2026-12-11T22:05:12Z')`, tc.event, tc.status, tc.from, tc.to)
			if got := replay(t.Context(), db).helperWorked; len(got) != tc.work {
				t.Fatalf("want %d work events, got %v", tc.work, got)
			}
		})
	}
}
