package storage

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/ungarscool1/goblins/internal/core"
)

// WaitGraph implements core.StateStore.
func (s *Store) WaitGraph(ctx context.Context) (core.WaitGraph, error) {
	g, err := s.waitGraph(ctx, s.db)
	return g, classify("storage.wait_graph", err)
}

// waitGraph leaves out completed and cancelled tasks, which wait for nothing any more. A failed
// one may be run again.
func (s *Store) waitGraph(ctx context.Context, q querier) (core.WaitGraph, error) {
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT w.task_id, w.waits_for FROM task_waits w
		JOIN tasks t ON t.id = w.task_id WHERE t.state NOT IN (?, ?)`),
		string(core.StateCompleted), string(core.StateCancelled))
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	g := core.WaitGraph{}
	for rows.Next() {
		var id, on string
		if err := rows.Scan(&id, &on); err != nil {
			return nil, err
		}
		g[id] = append(g[id], on)
	}
	return g, rows.Err()
}

// AreaClaims implements core.StateStore.
func (s *Store) AreaClaims(ctx context.Context, repository string) ([]core.AreaClaim, error) {
	claims, err := s.areaClaims(ctx, s.db, repository)
	return claims, classify("storage.area_claims", err)
}

func (s *Store) areaClaims(ctx context.Context, q querier,
	repository string) ([]core.AreaClaim, error) {
	rows, err := q.QueryContext(ctx, s.rebind(`SELECT task_id, areas FROM area_claims
		WHERE repository = ? ORDER BY task_id`), repository)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []core.AreaClaim
	for rows.Next() {
		c := core.AreaClaim{Repository: repository}
		var areas string
		if err := rows.Scan(&c.TaskID, &areas); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(areas), &c.Areas); err != nil {
			return nil, core.Wrap(core.KindInternal, "storage.area_claims", err)
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// queueState is what decides whose job starts next.
type queueState struct {
	running runningCounts
	// behind is the length of the chain of tasks waiting for each task, and turns when each
	// project last had an agent start.
	behind map[string]int
	turns  map[string]int64
}

func (s *Store) queueState(ctx context.Context, tx *sql.Tx,
	running runningCounts) (queueState, error) {
	q := queueState{running: running, turns: map[string]int64{}}
	graph, err := s.waitGraph(ctx, tx)
	if err != nil {
		return q, err
	}
	q.behind = graph.Behind()
	rows, err := tx.QueryContext(ctx, `SELECT project, served_at FROM project_turns`)
	if err != nil {
		return q, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var project string
		var at int64
		if err := rows.Scan(&project, &at); err != nil {
			return q, err
		}
		q.turns[project] = at
	}
	return q, rows.Err()
}

func (s *Store) recordTurn(ctx context.Context, tx *sql.Tx, j core.Job, now int64) error {
	if j.LimitKey == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO project_turns (project, served_at)
		VALUES (?, ?) ON CONFLICT (project) DO UPDATE SET served_at = excluded.served_at`),
		j.Project, now)
	return err
}
