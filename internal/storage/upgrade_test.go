package storage

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// A task as the version before the task graph stored it, in the middle of its implementation.
const oldTask = `{"id":"t-old","project":"p","kind":"issue","subject":{"kind":"issue",` +
	`"provider":"forge","container":"o/r","external_id":"7"},"state":"implementing","version":4,` +
	`"title":"Add it","design_revision":1,"design_hash":"abc","approval":{"revision":1,` +
	`"hash":"abc","approver":{"id":"1","login":"ada","type":"human"},"comment_id":"9",` +
	`"at":"2026-01-01T00:00:00Z"},"current_job":{"kind":"implement","idempotency_key":"k1"}}`

// A database from before the task graph keeps its running tasks exactly as they were.
func TestUpgradeKeepsRunningTasks(t *testing.T) {
	ctx := context.Background()
	file := filepath.Join(t.TempDir(), "goblins.db")
	s, err := OpenSQLite(ctx, file)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`DROP TABLE task_waits`, `DROP TABLE area_claims`, `DROP TABLE project_turns`,
		`DELETE FROM schema_migrations WHERE version = 6`,
	} {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	var old core.Task
	if err := json.Unmarshal([]byte(oldTask), &old); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0).UTC()
	seq := appendForTest(t, s, "7")
	// Nothing in this commit uses the new tables, so it writes what the old version did.
	if err := s.Commit(ctx, core.StateCommit{EventSeq: seq, EventOwner: "o", Task: &old, Now: now,
		Jobs: []core.JobDraft{*old.CurrentJob}}); err != nil {
		t.Fatal(err)
	}
	stored := func() (out string) {
		t.Helper()
		if err := s.db.QueryRowContext(ctx, `SELECT data FROM tasks`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	before := stored()
	_ = s.Close()

	if s, err = OpenSQLite(ctx, file); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if after := stored(); after != before {
		t.Fatalf("task changed:\n%s\n%s", before, after)
	}
	task, err := s.GetTask(ctx, "t-old")
	if err != nil {
		t.Fatal(err)
	}
	if len(task.WaitsFor()) > 0 || task.Template != "" || task.State != core.StateImplementing {
		t.Fatalf("task = %+v", task)
	}
	j, err := s.ClaimJob(ctx, core.JobClaim{Owner: "w", LeaseFor: time.Minute, Now: now})
	if err != nil || j == nil || j.IdempotencyKey != "k1" {
		t.Fatalf("its job is not claimable: %+v %v", j, err)
	}
}
