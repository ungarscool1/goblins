package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"

	"github.com/ungarscool1/goblins/internal/core"
)

// commitWork records what a decision wants done: its design, the jobs it cancels and new ones.
func (s *Store) commitWork(ctx context.Context, tx *sql.Tx, c core.StateCommit,
	t core.Task) error {
	if d := c.Design; d != nil {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO designs
			(task_id, revision, hash, body, created_at) VALUES (?, ?, ?, ?, ?)`),
			t.ID, d.Revision, d.Hash, d.Body, nanos(c.Now)); err != nil {
			return err
		}
	}
	for _, k := range c.CancelKinds {
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE jobs
			SET state = ?, lease_owner = '', lease_until = 0, updated_at = ?
			WHERE task_id = ? AND kind = ? AND state IN (?, ?)`),
			string(core.JobCancelled), nanos(c.Now), t.ID, string(k),
			string(core.JobPending), string(core.JobRunning)); err != nil {
			return err
		}
	}
	for _, j := range c.Jobs {
		if j.IdempotencyKey == "" {
			return core.Errorf(core.KindInvalid, "storage.commit",
				"job %s has no idempotency key", j.Kind)
		}
		attempts := j.MaxAttempts
		if attempts <= 0 {
			attempts = 3
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO jobs
			(id, task_id, project, kind, idempotency_key, state, max_attempts, priority,
			limit_key, not_before, payload, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (idempotency_key) DO NOTHING`),
			newID("j-"), t.ID, t.Project, string(j.Kind), j.IdempotencyKey,
			string(core.JobPending), attempts, j.Priority, j.LimitKey, nanos(j.NotBefore),
			string(j.Payload), nanos(c.Now), nanos(c.Now)); err != nil {
			return err
		}
	}
	return nil
}

// ends reports whether a commit finishes its task, or starts a finished one again.
func ends(c core.StateCommit) bool {
	return c.Transition != nil && c.Transition.From.IsTerminal() != c.Transition.To.IsTerminal()
}

// lockGraph makes everything about who waits for whom one critical section across replicas.
// Otherwise a task could start waiting for another at the moment that one ends, and never be
// told. SQLite transactions already exclude each other.
func (s *Store) lockGraph(ctx context.Context, tx *sql.Tx, c core.StateCommit) error {
	if !s.postgres || (c.Waits == nil && c.Claim == nil && !ends(c)) {
		return nil
	}
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(726356)`)
	return err
}

func (s *Store) commitGraph(ctx context.Context, tx *sql.Tx, c core.StateCommit,
	t core.Task) error {
	if c.Waits != nil {
		if err := s.setWaits(ctx, tx, c, t); err != nil {
			return err
		}
	}
	if c.Claim != nil {
		if err := s.claimAreas(ctx, tx, *c.Claim, t.ID); err != nil {
			return err
		}
	}
	if !ends(c) && (c.Claim == nil || len(c.Claim.Areas) > 0) {
		return nil
	}
	if t.State.IsTerminal() {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM area_claims WHERE task_id = ?`),
			t.ID); err != nil {
			return err
		}
	}
	waiting, err := s.tasksIn(ctx, tx, `SELECT t.data, t.version FROM tasks t
		JOIN task_waits w ON w.task_id = t.id WHERE w.waits_for = ? ORDER BY t.id`, t.ID)
	if err != nil {
		return err
	}
	for _, w := range waiting {
		if err := s.tellWaiting(ctx, tx, c, w, fmt.Sprintf("%s:%d", t.ID, t.Version)); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) tellWaiting(ctx context.Context, tx *sql.Tx, c core.StateCommit, w core.Task,
	cause string) error {
	_, _, err := appendEvent(ctx, s, tx, core.Event{Project: w.Project, Source: "engine",
		Type: core.EventDependencyChanged, Subject: w.Subject,
		DedupKey: "waits:" + w.ID + ":" + cause, OccurredAt: c.Now, ReceivedAt: c.Now})
	return err
}

func (s *Store) setWaits(ctx context.Context, tx *sql.Tx, c core.StateCommit, t core.Task) error {
	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM task_waits WHERE task_id = ?`),
		t.ID); err != nil {
		return err
	}
	if len(*c.Waits) == 0 {
		return nil
	}
	for _, id := range *c.Waits {
		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO task_waits (task_id, waits_for)
			VALUES (?, ?)`), t.ID, id); err != nil {
			return err
		}
	}
	graph, err := s.waitGraph(ctx, tx)
	if err != nil {
		return err
	}
	for _, id := range *c.Waits {
		if graph.Reaches(id, t.ID) {
			return core.Errorf(core.KindConflict, "storage.commit",
				"task %s would wait for itself", t.ID)
		}
	}
	// One of them may have ended since the caller looked.
	return s.tellWaiting(ctx, tx, c, t, fmt.Sprintf("%s:%d", t.ID, t.Version))
}

func (s *Store) claimAreas(ctx context.Context, tx *sql.Tx, r core.ClaimRequest,
	taskID string) error {
	if len(r.Areas) == 0 {
		_, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM area_claims WHERE task_id = ?`), taskID)
		return err
	}
	claims, err := s.areaClaims(ctx, tx, r.Repository)
	if err != nil {
		return err
	}
	if r.Exclusive {
		for _, c := range claims {
			if a := core.SharedArea(r.Areas, c.Areas); a != "" && c.TaskID != taskID {
				return core.Errorf(core.KindConflict, "storage.commit",
					"task %s is already changing %s", c.TaskID, a)
			}
		}
	}
	data, err := json.Marshal(r.Areas)
	if err != nil {
		return core.Wrap(core.KindInternal, "storage.commit", err)
	}
	_, err = tx.ExecContext(ctx, s.rebind(`INSERT INTO area_claims (task_id, repository, areas)
		VALUES (?, ?, ?) ON CONFLICT (task_id) DO UPDATE SET repository = excluded.repository,
		areas = excluded.areas`), taskID, r.Repository, string(data))
	return err
}
