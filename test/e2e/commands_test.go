package e2e

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/github/fakegithub"
)

// takesCommands lets people command Goblins on pull requests somebody else wrote.
func (e *env) takesCommands() {
	e.t.Helper()
	e.cfgYAML = bytes.Replace(e.cfgYAML, []byte("stop_at_report: true"), []byte(
		"pull_request_commands: {handle: goblins-app, review: true, fix: true}"), 1)
	e.useCodex(true)
}

// theirPullRequest pushes a person's branch and opens a pull request from it.
func (e *env) theirPullRequest(headRepo string) (pr fakegithub.PullRequest, clone string) {
	e.t.Helper()
	clone = filepath.Join(e.t.TempDir(), "clone")
	gitIn(e.t, e.root, "clone", "-q", e.bare, clone)
	gitIn(e.t, clone, "checkout", "-q", "-b", "theirs")
	for name, body := range map[string]string{"feature.txt": "draft\n", "theirs.txt": "mine\n"} {
		if err := os.WriteFile(filepath.Join(clone, name), []byte(body), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	gitIn(e.t, clone, "add", "-A")
	gitIn(e.t, clone, "commit", "-qm", "their work")
	gitIn(e.t, clone, "push", "-q", "origin", "theirs")
	return e.gh.OpenPullRequest(repo, maintainer, "Their feature", headRepo, "theirs",
		gitIn(e.t, clone, "rev-parse", "HEAD"), "main"), clone
}

func (e *env) commentOn(pr fakegithub.PullRequest, author fakegithub.User, body string) {
	e.t.Helper()
	c := e.gh.AddComment(repo, pr.Number, author, body)
	payload := map[string]any{"action": "created", "comment": c, "sender": author,
		"issue": map[string]any{"number": pr.Number, "title": pr.Title, "state": "open",
			"user": pr.User, "pull_request": map[string]any{"url": "x"}}}
	for range 2 { // GitHub may deliver anything twice
		if code := e.deliver("issue_comment", payload); code != http.StatusAccepted {
			e.t.Fatalf("webhook status %d", code)
		}
	}
	e.settle()
	e.boot()
	e.settle()
}

func (e *env) onlyTask() core.Task {
	e.t.Helper()
	tasks, err := e.store.ListTasks(ctx, "app")
	if err != nil || len(tasks) != 1 {
		e.t.Fatalf("tasks = %d, %v", len(tasks), err)
	}
	return tasks[0]
}

func (e *env) saidOn(pr fakegithub.PullRequest) string {
	e.issueNum = pr.Number
	return e.botComments()
}

// The acceptance scenario of commands on somebody else's pull request, over the real adapter
// and real Git: a review, then a correction that fails its checks once, passes them, and lands
// as commits on top of the person's own branch.
func TestCommandsReviewAndFixSomebodyElsesPullRequest(t *testing.T) {
	e := setup(t)
	e.takesCommands()
	pr, _ := e.theirPullRequest(repo)
	head := pr.Head.SHA

	e.commentOn(pr, outsider, "@goblins-app fix")
	e.commentOn(pr, maintainer, "You could ask `@goblins-app fix`")
	if tasks, _ := e.store.ListTasks(ctx, "app"); len(tasks) != 0 {
		t.Fatalf("tasks = %+v", tasks)
	}

	e.commentOn(pr, maintainer, "@goblins-app review")
	task := e.onlyTask()
	if task.State != core.StateAwaitingReview || e.codexRuns() != 1 {
		t.Fatalf("state = %s (%s), reviews = %d", task.State, task.Reason, e.codexRuns())
	}
	if gitIn(t, e.bare, "rev-parse", "refs/heads/theirs") != head {
		t.Fatal("a review moved the branch")
	}
	e.commentOn(pr, maintainer, "@goblins-app review")
	if e.codexRuns() != 1 || !strings.Contains(e.saidOn(pr), "already reviewed") {
		t.Fatalf("reviews = %d\n%s", e.codexRuns(), e.saidOn(pr))
	}

	e.commentOn(pr, maintainer, "@goblins-app fix the review findings")
	task = e.onlyTask()
	if task.State != core.StateAwaitingReview {
		t.Fatalf("state = %s (%s)\n%s", task.State, task.Reason, e.saidOn(pr))
	}
	pushed := gitIn(t, e.bare, "rev-parse", "refs/heads/theirs")
	if pushed == head || pushed != task.HeadSHA || pushed != task.ValidatedSHA {
		t.Fatalf("pushed %s, head %s, validated %s", pushed, task.HeadSHA, task.ValidatedSHA)
	}
	gitIn(t, e.bare, "merge-base", "--is-ancestor", head, pushed)
	if got := gitIn(t, e.bare, "show", pushed+":feature.txt"); got != "fixed" {
		t.Fatalf("feature.txt = %q", got)
	}
	if got := gitIn(t, e.bare, "show", pushed+":theirs.txt"); got != "mine" {
		t.Fatalf("theirs.txt = %q", got)
	}
	if got := gitIn(t, e.bare, "branch", "--format=%(refname:short)"); got != "main\ntheirs" {
		t.Fatalf("branches = %q", got)
	}
	if !strings.Contains(e.prompts(), "the feature is not reviewed") {
		t.Fatal("the review's finding did not reach the implementer")
	}
	if replies := e.gh.ThreadReplies(repo, pr.Number, 1); len(replies) != 1 ||
		!strings.Contains(replies[0], pushed) {
		t.Fatalf("replies = %q", replies)
	}
	if !strings.Contains(e.saidOn(pr), "as @maintainer asked") || e.codexRuns() != 2 {
		t.Fatalf("reviews = %d\n%s", e.codexRuns(), e.saidOn(pr))
	}
	if n := len(e.gh.PullRequests(repo)); n != 1 {
		t.Fatalf("pull requests = %d", n)
	}

	closed := e.gh.ClosePullRequest(repo, pr.Number, false)
	e.deliver("pull_request", map[string]any{"action": "closed", "pull_request": closed,
		"sender": maintainer})
	e.settle()
	if task = e.onlyTask(); task.State != core.StateCompleted {
		t.Fatalf("state = %s", task.State)
	}
	if _, err := os.Stat(e.rt.VolumePath("goblins-e2e-" + task.ID + "-impl")); err == nil {
		t.Fatal("workspace volume left behind")
	}
}

func TestFixOnAForkIsExplainedAndPushesNothing(t *testing.T) {
	e := setup(t)
	e.takesCommands()
	pr, _ := e.theirPullRequest("mallory/app")
	e.commentOn(pr, maintainer, "@goblins-app fix")
	if task := e.onlyTask(); task.State != core.StateBlocked {
		t.Fatalf("state = %s (%s)", task.State, task.Reason)
	}
	if !strings.Contains(e.saidOn(pr), "never pushes to forks") || e.agentRuns("") != 0 {
		t.Fatalf("runs = %d\n%s", e.agentRuns(""), e.saidOn(pr))
	}
	if gitIn(t, e.bare, "rev-parse", "refs/heads/theirs") != pr.Head.SHA {
		t.Fatal("the branch moved")
	}
}
