package e2e

import (
	"database/sql"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

// open files an issue and makes it the one the other helpers act on.
func (e *env) open(title, body string) int64 {
	e.t.Helper()
	i := e.gh.AddIssue(repo, title, body, maintainer)
	e.issueNum = i.Number
	if code := e.deliver("issues", map[string]any{"action": "opened", "issue": i,
		"sender": maintainer}); code != http.StatusAccepted {
		e.t.Fatalf("webhook status %d", code)
	}
	return i.Number
}

// on makes an issue the one the other helpers act on.
func (e *env) on(issue int64) *env {
	e.issueNum = issue
	return e
}

func (e *env) cycle() {
	e.t.Helper()
	e.settle()
	e.boot()
	e.settle()
}

// mergeFor merges the pull request of a task, in the real repository too.
func (e *env) mergeFor(task core.Task) {
	e.t.Helper()
	var n int64
	for _, pr := range e.gh.PullRequests(repo) {
		if fmt.Sprint(pr.Number) == task.PullRequest.Number {
			n = pr.Number
		}
	}
	gitIn(e.t, e.bare, "update-ref", "refs/heads/main", task.HeadSHA)
	closed := e.gh.ClosePullRequest(repo, n, true)
	e.deliver("pull_request", map[string]any{"action": "closed", "pull_request": closed,
		"sender": maintainer})
}

func (e *env) states(task core.Task) (out []core.State) {
	e.t.Helper()
	all, err := e.store.ListTransitions(ctx, task.ID)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, tr := range all {
		out = append(out, tr.To)
	}
	return out
}

// The acceptance scenario of dependencies: of two issues, the second starts only once the first
// is merged, from a base that has its change, with a restart between all steps. The check of
// the second one fails without that change.
func TestDependentIssuesRunInOrder(t *testing.T) {
	e := setup(t)
	e.followsPullRequest()
	first := e.open("First", "Add the feature. Use Postgres.")
	second := e.open("Second", "Build on the feature. Use Postgres.")
	e.comment(maintainer, fmt.Sprintf("/goblins depends-on #%d", first))
	e.cycle()

	e.on(first).wantState(core.StateDesignProposed)
	e.on(second).wantState(core.StateWaitingForTask)
	if strings.Contains(e.prompts(), "Build on the feature") {
		t.Fatal("the second issue was planned before the first one was done")
	}
	if !strings.Contains(e.botComments(), fmt.Sprintf("once these are done: #%d", first)) {
		t.Fatalf("the ticket does not say what it waits for:\n%s", e.botComments())
	}

	// Mistakes and strangers change nothing, and mistakes are explained.
	e.comment(outsider, "/goblins depends-on none")
	e.comment(maintainer, "/goblins depends-on #99")
	e.on(first).comment(maintainer, fmt.Sprintf("/goblins depends-on #%d", second))
	e.comment(maintainer, fmt.Sprintf("/goblins depends-on #%d", first))
	e.cycle()
	for _, want := range []string{"already waits for this ticket", "is this ticket"} {
		if !strings.Contains(e.botComments(), want) {
			t.Fatalf("no %q in:\n%s", want, e.botComments())
		}
	}
	if task := e.on(first).wantState(core.StateDesignProposed); len(task.DependsOn) != 0 {
		t.Fatalf("a cycle was accepted: %+v", task.DependsOn)
	}
	waiting := e.on(second).wantState(core.StateWaitingForTask)
	if len(waiting.DependsOn) != 1 || !strings.Contains(e.botComments(), "no task for #99") {
		t.Fatalf("depends on %+v\n%s", waiting.DependsOn, e.botComments())
	}

	e.on(first).comment(maintainer, "/approve-design 1")
	e.cycle()
	done := e.wantState(core.StateAwaitingReview)
	e.on(second).wantState(core.StateWaitingForTask)

	e.mergeFor(done)
	e.cycle()
	e.on(first).wantState(core.StateCompleted)
	e.on(second).wantState(core.StateDesignProposed)
	e.comment(maintainer, "/approve-design 1")
	e.cycle()
	task := e.wantState(core.StateAwaitingReview)
	if task.BaseSHA != done.HeadSHA {
		t.Fatalf("base %s, want the first task's change %s", task.BaseSHA, done.HeadSHA)
	}
	if got := gitIn(t, e.bare, "show", task.HeadSHA+":feature.txt"); got != "fixed" {
		t.Fatalf("feature.txt = %q", got)
	}
}

// A dependency that will not complete stops what follows it, on the ticket, and a maintainer
// decides what then.
func TestCancelledDependencyBlocksTheNext(t *testing.T) {
	e := setup(t)
	first := e.open("First", "Use Postgres.")
	second := e.open("Second", "Then this. Use Postgres.")
	e.comment(maintainer, fmt.Sprintf("/goblins depends-on #%d", first))
	e.cycle()
	e.on(first).comment(maintainer, "/goblins cancel")
	e.cycle()
	e.on(second).wantState(core.StateBlocked)
	if !strings.Contains(e.botComments(), fmt.Sprintf("depends on #%d, which is cancelled", first)) {
		t.Fatalf("not visible on the ticket:\n%s", e.botComments())
	}
	e.comment(maintainer, "/goblins depends-on none")
	e.cycle()
	e.wantState(core.StateDesignProposed)
}

// Two tasks whose designs name the same area are implemented one after the other. One about
// something else is not held up.
func TestOverlappingTasksTakeTurns(t *testing.T) {
	e := setup(t)
	issues := []int64{e.open("One", "Use Postgres. AREA=src/api"),
		e.open("Two", "Use Postgres. AREA=src/api/server.go"),
		e.open("Three", "Use Postgres. AREA=docs")}
	e.cycle()
	for _, n := range issues {
		e.on(n).comment(maintainer, "/approve-design 1")
	}
	e.cycle()
	e.cycle()
	waited := map[int64]bool{}
	for _, n := range issues {
		task := e.on(n).wantState(core.StateCompleted)
		waited[n] = slices.Contains(e.states(task), core.StateWaitingForTask)
	}
	if waited[issues[0]] || !waited[issues[1]] || waited[issues[2]] {
		t.Fatalf("waited = %v", waited)
	}
	one, err := e.store.ListTransitions(ctx, e.on(issues[0]).task().ID)
	if err != nil {
		t.Fatal(err)
	}
	two, err := e.store.ListTransitions(ctx, e.on(issues[1]).task().ID)
	if err != nil {
		t.Fatal(err)
	}
	ended := one[len(one)-1]
	for _, tr := range two {
		if tr.To == core.StateImplementing && tr.EventSeq < ended.EventSeq {
			t.Fatalf("both ran at once: %+v before %+v", tr, ended)
		}
	}
}

// Upgrading in the middle of a task changes nothing for it.
func TestUpgradeInTheMiddleOfATask(t *testing.T) {
	e := setup(t)
	e.toDesign()
	if err := e.store.Close(); err != nil {
		t.Fatal(err)
	}
	e.store = nil
	db, err := sql.Open("sqlite", "file:"+filepath.Join(e.root, "data", "goblins.db"))
	if err != nil {
		t.Fatal(err)
	}
	// The database as the version before had it: that version added none of these.
	for _, q := range []string{`DROP TABLE task_waits`, `DROP TABLE area_claims`,
		`DROP TABLE project_turns`, `DELETE FROM schema_migrations WHERE version = 6`} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	e.boot()
	e.wantState(core.StateDesignProposed)
	e.comment(maintainer, "/approve-design 1")
	e.cycle()
	if task := e.wantState(core.StateCompleted); task.Template != "" || task.PullRequest == nil {
		t.Fatalf("task = %+v", task)
	}
}
