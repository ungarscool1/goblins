package storetest

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// change commits to a task as the engine would, with an event of its own.
func change(t *testing.T, s core.StateStore, id string, edit func(*core.StateCommit)) error {
	t.Helper()
	ctx := context.Background()
	drain(t, s)
	task, err := s.GetTask(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	ev := event(fmt.Sprintf("change-%s-%d", id, time.Now().UnixNano()), id)
	if _, _, err := s.AppendEvent(ctx, ev); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimEvent(ctx, "w", time.Minute, t0)
	if err != nil || claimed == nil {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	c := core.StateCommit{EventSeq: claimed.Seq, EventOwner: "w", Task: &task,
		ExpectedVersion: task.Version, Now: t0}
	edit(&c)
	err = s.Commit(ctx, c)
	if err != nil {
		if rerr := s.Commit(ctx, core.StateCommit{EventSeq: claimed.Seq, EventOwner: "w",
			Now: t0}); rerr != nil {
			t.Fatal(rerr)
		}
	}
	return err
}

// drain consumes every event and returns the IDs of the tasks told that a dependency changed.
func drain(t *testing.T, s core.StateStore) []string {
	t.Helper()
	ctx := context.Background()
	var told []string
	for {
		ev, err := s.ClaimEvent(ctx, "drain", time.Minute, t0)
		if err != nil {
			t.Fatal(err)
		}
		if ev == nil {
			slices.Sort(told)
			return told
		}
		if ev.Type == core.EventDependencyChanged {
			if ev.Source != "engine" {
				t.Fatalf("source = %q", ev.Source)
			}
			told = append(told, ev.Subject.ExternalID)
		}
		if err := s.Commit(ctx, core.StateCommit{EventSeq: ev.Seq, EventOwner: "drain",
			Now: t0}); err != nil {
			t.Fatal(err)
		}
	}
}

func waits(on ...string) func(*core.StateCommit) {
	return func(c *core.StateCommit) { c.Waits = &on }
}

func moves(to core.State) func(*core.StateCommit) {
	return func(c *core.StateCommit) {
		c.Transition = &core.Transition{TaskID: c.Task.ID, From: c.Task.State, To: to, At: t0}
		c.Task.State = to
	}
}

func claims(repo string, exclusive bool, areas ...string) func(*core.StateCommit) {
	return func(c *core.StateCommit) {
		c.Claim = &core.ClaimRequest{Repository: repo, Areas: areas, Exclusive: exclusive}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func wantTold(t *testing.T, s core.StateStore, want ...string) {
	t.Helper()
	if got := drain(t, s); !slices.Equal(got, want) {
		t.Fatalf("told %v, want %v", got, want)
	}
}

func runGraph(t *testing.T, build func(t *testing.T) core.StateStore) {
	ctx := context.Background()

	t.Run("tasks waiting for one that ends are told", func(t *testing.T) {
		s := build(t)
		for _, id := range []string{"a", "b", "c"} {
			addTask(t, s, id)
		}
		must(t, change(t, s, "b", waits("a")))
		wantTold(t, s, "b") // once by itself, in case "a" ended meanwhile
		must(t, change(t, s, "c", waits("a", "b")))
		wantTold(t, s, "c")

		must(t, change(t, s, "a", moves(core.StateReviewing)))
		wantTold(t, s)
		must(t, change(t, s, "a", moves(core.StateFailed)))
		wantTold(t, s, "b", "c")
		must(t, change(t, s, "a", moves(core.StateInvestigating))) // run again
		wantTold(t, s, "b", "c")
		must(t, change(t, s, "a", moves(core.StateCompleted)))
		wantTold(t, s, "b", "c")

		must(t, change(t, s, "c", waits()))
		must(t, change(t, s, "b", moves(core.StateCompleted)))
		wantTold(t, s)
	})

	t.Run("a cycle is refused and changes nothing", func(t *testing.T) {
		s := build(t)
		for _, id := range []string{"a", "b", "c"} {
			addTask(t, s, id)
		}
		must(t, change(t, s, "b", waits("a")))
		must(t, change(t, s, "c", waits("b")))
		for _, on := range []string{"a", "c"} {
			if err := change(t, s, "a", waits(on)); !core.IsKind(err, core.KindConflict) {
				t.Fatalf("a waiting for %s: %v", on, err)
			}
		}
		g, err := s.WaitGraph(ctx)
		must(t, err)
		if len(g) != 2 || !g.Reaches("c", "a") || g.Reaches("a", "c") {
			t.Fatalf("graph = %v", g)
		}
	})

	t.Run("two commands at once cannot make a cycle", func(t *testing.T) {
		s := build(t)
		addTask(t, s, "a")
		addTask(t, s, "b")
		var commits []core.StateCommit
		for _, pair := range [][2]string{{"a", "b"}, {"b", "a"}} {
			task, err := s.GetTask(ctx, pair[0])
			must(t, err)
			_, _, err = s.AppendEvent(ctx, event("race-"+pair[0], pair[0]))
			must(t, err)
			ev, err := s.ClaimEvent(ctx, "w", time.Minute, t0)
			if err != nil || ev == nil {
				t.Fatalf("claim: %+v %v", ev, err)
			}
			commits = append(commits, core.StateCommit{EventSeq: ev.Seq, EventOwner: "w",
				Task: &task, ExpectedVersion: task.Version, Waits: &[]string{pair[1]}, Now: t0})
		}
		results := make(chan error, len(commits))
		for _, c := range commits {
			go func() { results <- s.Commit(ctx, c) }()
		}
		first, second := <-results, <-results
		if (first == nil) == (second == nil) {
			t.Fatalf("want exactly one accepted: %v, %v", first, second)
		}
	})

	t.Run("exclusive claims do not overlap", func(t *testing.T) {
		s := build(t)
		for _, id := range []string{"a", "b", "c"} {
			addTask(t, s, id)
		}
		must(t, change(t, s, "a", claims("scm/one", true, "internal/api")))
		must(t, change(t, s, "b", claims("scm/two", true, "internal/api")))
		overlapping := claims("scm/one", true, "internal/api/server.go")
		if err := change(t, s, "c", overlapping); !core.IsKind(err, core.KindConflict) {
			t.Fatalf("overlap: %v", err)
		}
		must(t, change(t, s, "c", waits("a")))
		drain(t, s)
		must(t, change(t, s, "a", claims("scm/one", false))) // gives it up
		wantTold(t, s, "c")
		must(t, change(t, s, "c", overlapping))
		must(t, change(t, s, "a", claims("scm/one", false, "internal/api"))) // already changed it
		must(t, change(t, s, "c", moves(core.StateCompleted)))
		got, err := s.AreaClaims(ctx, "scm/one")
		must(t, err)
		if len(got) != 1 || got[0].TaskID != "a" || !slices.Equal(got[0].Areas,
			[]string{"internal/api"}) {
			t.Fatalf("claims = %+v", got)
		}
	})

	t.Run("the longest chain of waiting tasks starts first", func(t *testing.T) {
		s := build(t)
		job := func(id string) core.JobDraft {
			return core.JobDraft{Kind: "plan", IdempotencyKey: id, LimitKey: "agent"}
		}
		addTask(t, s, "alone", job("alone"))
		addTask(t, s, "first", job("first"))
		addTask(t, s, "second")
		addTask(t, s, "third")
		must(t, change(t, s, "second", waits("first")))
		must(t, change(t, s, "third", waits("second")))
		for _, want := range []string{"first", "alone"} {
			j, err := s.ClaimJob(ctx, core.JobClaim{Owner: "w", LeaseFor: time.Hour, Now: t0})
			if err != nil || j == nil || j.TaskID != want {
				t.Fatalf("got %+v %v, want %s", j, err, want)
			}
		}
	})

	t.Run("projects take turns", func(t *testing.T) {
		s := build(t)
		for i, id := range []string{"x1", "x2", "x3", "y1", "y2"} {
			addTask(t, s, id)
			must(t, change(t, s, id, func(c *core.StateCommit) {
				c.Now = t0.Add(time.Duration(i) * time.Second)
				c.Task.Project = id[:1]
				c.Jobs = []core.JobDraft{{Kind: "plan", IdempotencyKey: id, LimitKey: "agent"}}
			}))
		}
		var order string
		for i := range 5 {
			now := t0.Add(time.Duration(i+1) * time.Minute)
			j, err := s.ClaimJob(ctx, core.JobClaim{Owner: "w", LeaseFor: time.Hour, Now: now})
			if err != nil || j == nil {
				t.Fatalf("claim %d: %+v %v", i, j, err)
			}
			order += j.Project
			// Done before the next starts, so only whose turn it is can tell them apart.
			must(t, s.FinishJob(ctx, core.JobFinish{JobID: j.ID, Owner: "w", Attempt: j.Attempt,
				State: core.JobSucceeded, Now: now}))
		}
		if order != "xyxyx" {
			t.Fatalf("order = %s", order)
		}
	})
}
