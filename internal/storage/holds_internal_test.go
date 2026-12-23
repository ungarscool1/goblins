package storage

import (
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

func TestClaimOrderIsFairAcrossProjects(t *testing.T) {
	jobs := []core.Job{
		{ID: "busy-1", Project: "busy", LimitKey: "acct"},
		{ID: "busy-2", Project: "busy", LimitKey: "acct"},
		{ID: "quiet", Project: "quiet", LimitKey: "acct"},
		{ID: "urgent", Project: "busy", LimitKey: "acct", Priority: 10},
		{ID: "held", Project: "quiet", LimitKey: "gone"},
		{ID: "low", Project: "quiet", Priority: -1},
	}
	running := runningCounts{byProject: map[string]int{"busy": 2}, byLimit: map[string]int{}}
	got := claimOrder(jobs, queueState{running: running}, core.JobClaim{Held: map[string]bool{"gone": true}})
	want := []string{"urgent", "quiet", "busy-1", "busy-2"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, j := range got {
		if j.ID != want[i] {
			t.Fatalf("position %d: got %s, want %s", i, j.ID, want[i])
		}
	}
}

// Priority comes first, then a fair share, then whose turn it is, then the critical path.
func TestClaimOrderTiesBreakInOrder(t *testing.T) {
	job := func(id, project string) core.Job {
		return core.Job{ID: id, TaskID: id, Project: project, LimitKey: "acct"}
	}
	jobs := []core.Job{job("recent", "recent"), job("leaf", "idle"), job("root", "idle"),
		job("loaded", "loaded")}
	q := queueState{running: runningCounts{byProject: map[string]int{"loaded": 1},
		byLimit: map[string]int{}}, turns: map[string]int64{"recent": 20, "idle": 10},
		behind: map[string]int{"root": 2, "loaded": 9}}
	got := claimOrder(jobs, q, core.JobClaim{})
	for i, want := range []string{"root", "leaf", "recent", "loaded"} {
		if got[i].ID != want {
			t.Fatalf("position %d: got %s, want %s", i, got[i].ID, want)
		}
	}
}
