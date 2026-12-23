package workflow_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// twoProjects has "p" depend on tasks of "lib", which it may, and know nothing of "secret".
func twoProjects(t *testing.T) *harness {
	h := newHarness(t)
	h.engine.Policies = func(project string) (workflow.Policy, bool) {
		p := workflow.DefaultPolicy()
		p.Tickets = core.Subject{Provider: "t", Container: "acme/" + project}
		p.Repository = "scm/shared"
		if project == "p" {
			p.DependsOnProjects = []string{"lib"}
		}
		return p, project == "p" || project == "lib" || project == "secret"
	}
	for _, project := range []string{"lib", "secret"} {
		ev := h.issue("open-" + project)
		ev.Project, ev.Issue.Title = project, "Private title"
		ev.Subject.Container, ev.Subject.ExternalID = "acme/"+project, "7"
		h.deliver(ev)
	}
	h.deliver(h.issue("open-p"))
	return h
}

func (h *harness) of(project string) core.Task {
	h.t.Helper()
	tasks, err := h.store.ListTasks(context.Background(), project)
	if err != nil || len(tasks) != 1 {
		h.t.Fatalf("%s: %d tasks, %v", project, len(tasks), err)
	}
	return tasks[0]
}

func TestDependencyOnAnotherProjectShowsOnlyItsState(t *testing.T) {
	h := twoProjects(t)
	h.deliver(h.comment("c1", alice, "/goblins depends-on lib:7"))
	h.wantState(core.StateWaitingForTask)
	if r := h.task().Reason; r != "it depends on lib:7" {
		t.Fatalf("reason = %q", r)
	}

	other := h.of("lib")
	cancel := h.comment("c2", alice, "/goblins cancel")
	cancel.Project, cancel.Subject = "lib", other.Subject
	h.deliver(cancel)
	h.wantState(core.StateBlocked)
	if r := h.task().Reason; r != "it depends on lib:7, which is cancelled" {
		t.Fatalf("reason = %q", r)
	}
	if said := strings.Join(h.comments(), "\n"); strings.Contains(said, "Private") ||
		strings.Contains(said, other.ID) {
		t.Fatalf("told about the other project:\n%s", said)
	}
}

// Nobody can find out which projects exist, or what is in them, by naming them.
func TestUnlistedProjectsLookLikeUnknownOnes(t *testing.T) {
	answer := func(ref string) string {
		h := twoProjects(t)
		h.deliver(h.comment("c1", alice, "/goblins depends-on "+ref))
		h.wantState(core.StateInvestigating)
		said := h.comments()
		if len(said) != 1 {
			t.Fatalf("%s: said %v", ref, said)
		}
		return strings.ReplaceAll(said[0], ref, "REF")
	}
	exists, taskless, unknown := answer("secret:7"), answer("secret:8"), answer("nowhere:7")
	if exists != unknown || taskless != unknown {
		t.Fatalf("answers differ:\n%s\n%s\n%s", exists, taskless, unknown)
	}

	h := twoProjects(t)
	h.deliver(h.comment("c1", mal, "/goblins depends-on lib:7"))
	h.wantState(core.StateInvestigating)
	if said := strings.Join(h.comments(), ""); strings.Contains(said, "lib") {
		t.Fatalf("a stranger was told about a project: %s", said)
	}
}

// Two projects can share a repository. The one that waits is not told for whom.
func TestOverlapWithAnotherProjectNamesNobody(t *testing.T) {
	h := twoProjects(t)
	planned := []byte(`{"design":"body","areas":["src"]}`)
	for {
		j, err := h.store.ClaimJob(context.Background(), core.JobClaim{Owner: "w",
			LeaseFor: time.Minute, Now: h.now})
		if err != nil {
			t.Fatal(err)
		}
		if j == nil {
			break
		}
		var res []byte
		if j.Kind == workflow.JobPlan {
			res = planned
		}
		h.finish(*j, true, "", "", res)
	}
	h.tick(time.Second)
	for _, project := range []string{"lib", "p"} {
		approve := h.comment("approve-"+project, alice, "/approve-design 1")
		approve.Project, approve.Subject = project, h.of(project).Subject
		h.deliver(approve)
	}
	if s := h.of("lib").State; s != core.StateAgentReady {
		t.Fatalf("lib is %s", s)
	}
	h.wantState(core.StateWaitingForTask)
	if r := h.task().Reason; r != "a task of another project is changing `src` too" {
		t.Fatalf("reason = %q", r)
	}
	h.restart()
	if got := h.task(); len(got.HeldBy) != 1 || got.HeldBy[0] != h.of("lib").ID {
		t.Fatalf("held by %v", got.HeldBy)
	}
}
