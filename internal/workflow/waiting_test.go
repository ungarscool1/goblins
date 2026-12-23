package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

func dependsOn(ids ...string) (out []core.Dependency) {
	for _, id := range ids {
		out = append(out, core.Dependency{TaskID: id, Ref: "#" + id})
	}
	return out
}

func others(states map[string]core.State) Facts {
	f := writeFacts()
	f.Others = states
	return f
}

func said(d Decision) string {
	var b strings.Builder
	for _, j := range d.Jobs {
		if j.Kind == JobComment {
			b.Write(j.Payload)
		}
	}
	return b.String()
}

var changed = core.Event{Project: "p", Source: "engine", Type: core.EventDependencyChanged,
	Subject: subj}

func TestDependsOnHoldsPlanningUntilTheOtherCompletes(t *testing.T) {
	p := DefaultPolicy()
	task := at(core.StateInvestigating, JobPlan)
	f := others(map[string]core.State{"a": core.StateReviewing})
	f.Named = []NamedTask{{Ref: "#a", TaskID: "a"}}
	d := Decide(task, comment(maintainer, "/goblins depends-on #a", t0), f, p)
	mustState(t, d, core.StateWaitingForTask)
	if hasJob(d, JobPlan) || len(d.CancelKinds) == 0 || !strings.Contains(said(d), "#a") {
		t.Fatalf("jobs %v, cancels %v, said %s", kinds(d), d.CancelKinds, said(d))
	}

	mustIgnore(t, Decide(d.Task, changed, others(map[string]core.State{"a": core.StateTesting}), p))
	// A lookup that says nothing about the other task is no reason to go on.
	mustIgnore(t, Decide(d.Task, changed, writeFacts(), p))

	done := Decide(d.Task, changed, others(map[string]core.State{"a": core.StateCompleted}), p)
	mustState(t, done, core.StateInvestigating)
	if !hasJob(done, JobPlan) {
		t.Fatalf("jobs = %v", kinds(done))
	}
}

func TestFailedDependencyBlocksVisiblyAndRecovers(t *testing.T) {
	p := DefaultPolicy()
	task := at(core.StateWaitingForTask, JobPlan)
	task.ResumeState, task.DependsOn = core.StateInvestigating, dependsOn("a", "b")
	for _, state := range []core.State{core.StateFailed, core.StateCancelled} {
		f := others(map[string]core.State{"a": state, "b": core.StateImplementing})
		d := Decide(task, changed, f, p)
		mustState(t, d, core.StateBlocked)
		if !strings.Contains(said(d), "#a, which is "+string(state)) || !hasJob(d, JobNotify) {
			t.Fatalf("not visible: %v %s", kinds(d), said(d))
		}
		mustIgnore(t, Decide(d.Task, changed, f, p)) // it says so once

		// Resuming does not get around it.
		again := Decide(d.Task, comment(maintainer, "/goblins resume", t0), f, p)
		mustState(t, again, core.StateBlocked)
		if hasJob(again, JobPlan) {
			t.Fatal("resume ran a task whose dependency did not complete")
		}
		// Running the other one again does.
		f.Others["a"] = core.StateInvestigating
		waiting := Decide(d.Task, changed, f, p)
		mustState(t, waiting, core.StateWaitingForTask)
		f.Others["a"], f.Others["b"] = core.StateCompleted, core.StateCompleted
		mustState(t, Decide(waiting.Task, changed, f, p), core.StateInvestigating)

		none := Decide(d.Task, comment(maintainer, "/goblins depends-on none", t0),
			others(map[string]core.State{"a": state}), p)
		mustState(t, none, core.StateInvestigating)
		if len(none.Task.DependsOn) > 0 || !hasJob(none, JobPlan) {
			t.Fatalf("still depends on %v, jobs %v", none.Task.DependsOn, kinds(none))
		}
	}
}

func TestBlockedForAnotherReasonStaysBlocked(t *testing.T) {
	task := at(core.StateBlocked, JobPlan)
	task.ResumeState, task.DependsOn = core.StateInvestigating, dependsOn("a")
	mustIgnore(t, Decide(task, changed, others(map[string]core.State{"a": core.StateCompleted}),
		DefaultPolicy()))
}

func TestDependsOnIsRefused(t *testing.T) {
	p := DefaultPolicy()
	named := []NamedTask{{Ref: "#a", TaskID: "a"}, {Ref: "#x", Refused: "no task for #x"}}
	many := "/goblins depends-on" + strings.Repeat(" #a", maxDependencies+1)
	started := at(core.StateImplementing, JobImplement)
	published := at(core.StateInvestigating, JobPlan)
	published.PullRequest = &core.PullRequest{Number: "3"}
	for name, c := range map[string]struct {
		task  *core.Task
		body  string
		named []NamedTask
		perm  core.Permission
	}{
		"one is refused": {at(core.StateInvestigating, JobPlan), "/goblins depends-on #a #x", named,
			core.PermissionWrite},
		"no permission": {at(core.StateInvestigating, JobPlan), "/goblins depends-on #a", named[:1],
			core.PermissionTriage},
		"started": {started, "/goblins depends-on #a", named[:1], core.PermissionWrite},
		"has a pull request": {published, "/goblins depends-on #a", named[:1],
			core.PermissionWrite},
		"too many": {at(core.StateInvestigating, JobPlan), many, nil, core.PermissionWrite},
		"names nothing": {at(core.StateInvestigating, JobPlan), "/goblins depends-on", nil,
			core.PermissionWrite},
		"not looked up": {at(core.StateInvestigating, JobPlan), "/goblins depends-on #a", nil,
			core.PermissionWrite},
	} {
		c.task.DependsOn = dependsOn("kept")
		f := others(map[string]core.State{"kept": core.StateCompleted, "a": core.StateTesting})
		f.Named, f.ActorPermission = c.named, c.perm
		d := Decide(c.task, comment(maintainer, c.body, t0), f, p)
		if d.Task == nil || said(d) == "" {
			t.Fatalf("%s: nobody was told (%s)", name, d.Ignored)
		}
		if d.Task.State != c.task.State || len(d.Task.DependsOn) != 1 ||
			d.Task.DependsOn[0].TaskID != "kept" {
			t.Fatalf("%s: state %s, depends on %v", name, d.Task.State, d.Task.DependsOn)
		}
	}
}

// approving returns a task waiting for approval whose design names areas, and the approval.
func approving(p Policy) (*core.Task, core.Event) {
	task := at(core.StateDesignProposed, "")
	task.Areas = []string{"internal/api"}
	return task, comment(maintainer, p.ApproveCommand+" 2", t0)
}

func TestOverlapHoldsImplementation(t *testing.T) {
	p := DefaultPolicy()
	p.Repository = "scm/o/r"
	task, approval := approving(p)

	free := Decide(task, approval, writeFacts(), p)
	mustState(t, free, core.StateAgentReady)
	if free.Claim == nil || !free.Claim.Exclusive || free.Claim.Areas[0] != "internal/api" {
		t.Fatalf("claim = %+v", free.Claim)
	}

	busy := writeFacts()
	busy.Overlaps = []Overlap{{TaskID: "a", Ref: "#1", Area: "internal/api"},
		{TaskID: "secret-id", Area: "internal/api"}}
	d := Decide(task, approval, busy, p)
	mustState(t, d, core.StateWaitingForTask)
	if d.Task.Approval == nil || d.Claim != nil || hasJob(d, JobImplement) {
		t.Fatalf("approval %v, claim %v, jobs %v", d.Task.Approval, d.Claim, kinds(d))
	}
	if got := d.Task.WaitsFor(); len(got) != 2 {
		t.Fatalf("waits for %v", got)
	}
	if !strings.Contains(d.Task.Reason, "#1") || strings.Contains(d.Task.Reason, "secret-id") {
		t.Fatalf("reason = %s", d.Task.Reason)
	}

	// A maintainer cannot override it. The operator can, and it stays allowed.
	resume := comment(maintainer, "/goblins resume", t0)
	refused := Decide(d.Task, resume, busy, p)
	mustState(t, refused, core.StateWaitingForTask)
	resume.Source = SourceOperator
	allowed := Decide(d.Task, resume, busy, p)
	mustState(t, allowed, core.StateAgentReady)
	if !hasJob(allowed, JobImplement) || allowed.Claim == nil || allowed.Claim.Exclusive ||
		len(allowed.Task.WaitsFor()) > 0 {
		t.Fatalf("jobs %v, claim %+v", kinds(allowed), allowed.Claim)
	}

	released := Decide(d.Task, changed, writeFacts(), p)
	mustState(t, released, core.StateAgentReady)
	if released.Claim == nil || !released.Claim.Exclusive || !hasJob(released, JobImplement) {
		t.Fatalf("claim %+v, jobs %v", released.Claim, kinds(released))
	}

	p.AllowOverlap = true
	mustState(t, Decide(task, approval, busy, p), core.StateAgentReady)
}

// A task that claimed its areas never waits, or two tasks could wait for each other.
func TestClaimHolderNeverWaits(t *testing.T) {
	p := DefaultPolicy()
	p.Repository = "scm/o/r"
	task := at(core.StateImplementing, JobValidate)
	task.Areas, task.Loops["implement"] = []string{"a"}, 1
	f := writeFacts()
	f.HoldsClaim, f.Overlaps = true, []Overlap{{TaskID: "b", Ref: "#2", Area: "a"}}
	failed := ValidateResult{Report: core.ValidationReport{Status: core.ValidationFailed}}
	d := Decide(task, finished(task, true, "", "", failed), f, p)
	mustState(t, d, core.StateImplementing)
	if !hasJob(d, JobImplement) {
		t.Fatalf("jobs = %v", kinds(d))
	}

	// Its claim grows with what it really changed.
	task = at(core.StateImplementing, JobImplement)
	task.Areas = []string{"a"}
	d = Decide(task, finished(task, true, "", "", ImplementResult{Changed: true, HeadSHA: "s",
		ChangedFiles: 1, ChangedPaths: []string{"Other/file.go"}}), f, p)
	if d.Claim == nil || d.Claim.Exclusive || strings.Join(d.Claim.Areas, " ") !=
		"a other/file.go" {
		t.Fatalf("claim = %+v", d.Claim)
	}
}

func TestReplanningGivesUpTheClaim(t *testing.T) {
	p := DefaultPolicy()
	p.Repository = "scm/o/r"
	task := at(core.StateImplementing, JobImplement)
	task.Areas, task.Approval = []string{"a"}, &core.Approval{Revision: 2, Hash: task.DesignHash}
	f := writeFacts()
	f.HoldsClaim = true
	edited := core.Event{Project: "p", Type: core.EventIssueEdited, Subject: subj, Actor: maintainer,
		Issue: &core.Issue{Title: "new", Open: true}}
	d := Decide(task, edited, f, p)
	mustState(t, d, core.StateInvestigating)
	if d.Claim == nil || len(d.Claim.Areas) != 0 {
		t.Fatalf("claim = %+v", d.Claim)
	}
}

func TestEditWhileWaitingVoidsApproval(t *testing.T) {
	p := DefaultPolicy()
	p.Repository = "scm/o/r"
	task := at(core.StateWaitingForTask, JobImplement)
	task.ResumeState, task.HeldBy, task.Areas = core.StateAgentReady, []string{"a"}, []string{"a"}
	task.Approval = &core.Approval{Revision: 2, Hash: task.DesignHash}
	f := writeFacts()
	f.Overlaps = []Overlap{{TaskID: "a", Ref: "#1", Area: "a"}}
	d := Decide(task, core.Event{Project: "p", Type: core.EventIssueEdited, Subject: subj,
		Actor: maintainer, Issue: &core.Issue{Title: "new", Open: true}}, f, p)
	mustState(t, d, core.StateInvestigating)
	if d.Task.Approval != nil || !hasJob(d, JobPlan) || hasJob(d, JobImplement) {
		t.Fatalf("approval %v, jobs %v", d.Task.Approval, kinds(d))
	}
}

func TestWaitingTaskCanBePausedAndCancelled(t *testing.T) {
	p := DefaultPolicy()
	task := at(core.StateWaitingForTask, JobPlan)
	task.ResumeState, task.DependsOn = core.StateInvestigating, dependsOn("a")
	open := others(map[string]core.State{"a": core.StateTesting})
	paused := Decide(task, comment(maintainer, "/goblins pause", t0), open, p)
	mustState(t, paused, core.StateBlocked)
	done := others(map[string]core.State{"a": core.StateCompleted})
	mustIgnore(t, Decide(paused.Task, changed, done, p)) // a person paused it, not a dependency
	resume := comment(maintainer, "/goblins resume", t0.Add(time.Minute))
	mustState(t, Decide(paused.Task, resume, open, p), core.StateWaitingForTask)
	mustState(t, Decide(paused.Task, resume, done, p), core.StateInvestigating)
	mustState(t, Decide(task, comment(maintainer, "/goblins cancel", t0), open, p),
		core.StateCancelled)
}

func TestRetryStillWaits(t *testing.T) {
	task := at(core.StateFailed, JobPlan)
	task.ResumeState, task.DependsOn = core.StateInvestigating, dependsOn("a")
	d := Decide(task, comment(maintainer, "/goblins retry", t0),
		others(map[string]core.State{"a": core.StateTesting}), DefaultPolicy())
	mustState(t, d, core.StateWaitingForTask)
	if !CheckTransition(core.StateFailed, d.Task.State, task.ResumeState) {
		t.Fatal("the engine would refuse this transition")
	}
}
