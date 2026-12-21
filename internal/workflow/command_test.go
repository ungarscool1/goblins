package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

var prSubject = core.Subject{Kind: core.SubjectPullRequest, Provider: "s", Container: "c",
	ExternalID: "9"}

func commandPolicy() Policy {
	p := DefaultPolicy()
	p.Commands = PullRequestCommands{Handle: "goblins-app", Review: true, Fix: true}
	return p
}

func TestCommandsAreWholeCommentsToTheHandle(t *testing.T) {
	c := commandPolicy().Commands
	for body, want := range map[string]core.CommandVerb{
		"@goblins-app review":                    core.CommandReview,
		"@Goblins-App Review.":                   core.CommandReview,
		"\n   @goblins-app \t review  \r\n\n":    core.CommandReview,
		"@goblins-app fix":                       core.CommandFix,
		"@goblins-app fix the review findings":   core.CommandFix,
		"@goblins-app fix the review findings!":  core.CommandFix,
		"":                                       "",
		"review":                                 "",
		"@goblins-app":                           "",
		"@goblins-app reviews":                   "",
		"@goblins-app please review":             "",
		"@goblins review":                        "",
		"@goblins-app-two review":                "",
		"> @goblins-app review":                  "",
		"    @goblins-app review":                "",
		"\t@goblins-app review":                  "",
		"`@goblins-app review`":                  "",
		"```\n@goblins-app review\n```":          "",
		"You could ask @goblins-app review":      "",
		"@goblins-app review\n\nbut not a.go":    "",
		"Thanks!\n@goblins-app fix":              "",
		"@goblins-app implement a new feature":   "",
		"@goblins-app fix everything you see":    "",
		"@goblins-app fix\n@goblins-app review":  "",
		"<!-- @goblins-app fix -->":              "",
		"- @goblins-app fix":                     "",
		"@goblins-app\nreview":                   "",
		"@goblins-app\u200b review":              "",
		"[@goblins-app fix](https://x.invalid/)": "",
	} {
		if got := c.Parse(body); got != want {
			t.Errorf("Parse(%q) = %q, want %q", body, got, want)
		}
	}
	if got := (PullRequestCommands{}).Parse("@ review"); got != "" {
		t.Errorf("no handle parsed %q", got)
	}
}

// foreign drives one task about somebody else's pull request. Every decision that changes it
// must be one the engine would commit: a bug there passes tests that only look at decisions.
type foreign struct {
	t     *testing.T
	p     Policy
	perm  core.Permission
	task  *core.Task
	jobs  []core.JobDraft
	last  Decision
	n     int
	now   time.Time
	pulls core.PullRequest
}

func newForeign(t *testing.T) *foreign {
	return &foreign{t: t, p: commandPolicy(), perm: core.PermissionWrite, now: t0,
		pulls: core.PullRequest{Repo: core.RepoRef{Slug: "c"}, Number: "9", Title: "Their change",
			Head: "their-branch", Base: "main", HeadSHA: "head1", HeadRepo: "c", Open: true}}
}

func (w *foreign) send(ev core.Event) Decision {
	w.t.Helper()
	d := Decide(w.task, ev, Facts{ActorPermission: w.perm, Now: w.now}, w.p)
	w.last = d
	if d.Task == nil {
		return d
	}
	resume := d.Task.ResumeState
	if w.task != nil && w.task.ResumeState != "" {
		resume = w.task.ResumeState
	}
	if !CheckTaskTransition(d.Task.Kind, d.From, d.Task.State, resume) {
		w.t.Fatalf("the engine would refuse %s -> %s (%s)", d.From, d.Task.State, d.Reason)
	}
	w.task, w.jobs = d.Task, append(w.jobs, d.Jobs...)
	return d
}

func (w *foreign) event(a core.Actor, body string) core.Event {
	w.n++
	w.now = w.now.Add(time.Minute)
	id := fmt.Sprintf("c%d", w.n)
	return core.Event{Project: "p", Type: core.EventCommentCreated, Subject: prSubject, Actor: a,
		DedupKey: id, Comment: &core.Comment{ID: id, Author: a, Body: body, CreatedAt: w.now}}
}

func (w *foreign) say(body string) Decision {
	w.t.Helper()
	return w.send(w.event(maintainer, body))
}

func (w *foreign) finish(kind core.JobKind, res any) Decision {
	w.t.Helper()
	w.wantJob(kind)
	return w.send(finished(w.task, true, "", "", res))
}

func (w *foreign) breaks(kind core.JobKind, err core.ErrorKind) Decision {
	w.t.Helper()
	w.wantJob(kind)
	return w.send(finished(w.task, false, err, "why", nil))
}

func (w *foreign) wantJob(kind core.JobKind) {
	w.t.Helper()
	if w.task == nil || w.task.CurrentJob == nil || w.task.CurrentJob.Kind != kind {
		w.t.Fatalf("current job = %+v, want %s (%s)", w.task.CurrentJob, kind, w.last.Ignored)
	}
}

func (w *foreign) want(s core.State) {
	w.t.Helper()
	if w.task == nil || w.task.State != s {
		w.t.Fatalf("task = %+v (%s, %s), want %s", w.task, w.last.Reason, w.last.Ignored, s)
	}
}

func (w *foreign) count(kind core.JobKind) int {
	n := 0
	for _, j := range w.jobs {
		if j.Kind == kind {
			n++
		}
	}
	return n
}

func (w *foreign) said(part string) bool {
	return slices.ContainsFunc(w.jobs, func(j core.JobDraft) bool {
		return j.Kind == JobComment && strings.Contains(string(j.Payload), part)
	})
}

func (w *foreign) look(findings ...core.ReviewFinding) Decision {
	w.t.Helper()
	return w.finish(JobReconcile, ReconcileResult{PullRequest: w.pulls, Findings: findings})
}

func (w *foreign) reviewed(sha string) Decision {
	w.t.Helper()
	return w.finish(JobReview, ReviewResult{SHA: sha, Result: core.ReviewResult{
		Verdict: core.VerdictComment, Summary: "ok"}})
}

func remarkOn(id string) core.ReviewFinding {
	return core.ReviewFinding{ID: id, ThreadID: id, Path: "a.go", Line: 3, Body: "this breaks",
		Author: maintainer, Severity: core.ReviewHigh, Confidence: core.ConfidenceHigh,
		Status: core.FindingOpen, LastCommentID: id}
}

// toImplement takes a fix command up to the implementer.
func (w *foreign) toImplement() {
	w.t.Helper()
	w.say("@goblins-app fix")
	w.look(remarkOn("f1"))
	w.finish(JobTriage, TriageResult{Items: []TriageItem{{ID: "f1", Decision: TriageValid,
		Plan: "guard it"}}})
	w.want(core.StateImplementing)
}

// toPublish goes on until the validated commit is about to be pushed.
func (w *foreign) toPublish(sha string) {
	w.t.Helper()
	w.toImplement()
	w.finish(JobImplement, ImplementResult{HeadSHA: sha, Changed: true, ChangedFiles: 1})
	w.finish(JobValidate, ValidateResult{Report: core.ValidationReport{
		Status: core.ValidationPassed}})
	w.wantJob(JobPublish)
}

func (w *foreign) published(sha string) {
	w.t.Helper()
	w.pulls.HeadSHA = sha
	w.finish(JobPublish, PublishResult{PullRequest: w.pulls})
	w.want(core.StatePROpen)
}

func TestReviewCommandReviewsThePinnedHeadOnce(t *testing.T) {
	w := newForeign(t)
	w.say("@goblins-app review")
	w.want(core.StateReviewing)
	if !w.last.IsNew || !w.task.Foreign() || w.task.Subject != prSubject {
		t.Fatalf("task = %+v", w.task)
	}
	w.look()
	if w.task.Command.HeadSHA != "head1" || w.task.HeadSHA != "head1" {
		t.Fatalf("not pinned: %+v", w.task.Command)
	}
	w.reviewed("head1")
	w.want(core.StateAwaitingReview)
	if w.task.Command != nil || w.task.CurrentJob != nil {
		t.Fatalf("still busy: %+v", w.task)
	}

	// Asked again for the same head: said, not done. For a new head, or an old one again.
	w.say("@goblins-app review")
	w.look()
	w.want(core.StateAwaitingReview)
	if w.count(JobReview) != 1 || !w.said("already reviewed") {
		t.Fatalf("reviews = %d, jobs = %+v", w.count(JobReview), w.jobs)
	}
	w.pulls.HeadSHA = "head2"
	w.say("@goblins-app review")
	w.look()
	w.reviewed("head2")
	w.pulls.HeadSHA = "head1"
	w.say("@goblins-app review")
	w.look()
	w.want(core.StateAwaitingReview)
	if w.count(JobReview) != 2 {
		t.Fatalf("reviews = %d, want one per head", w.count(JobReview))
	}
	if w.count(JobImplement)+w.count(JobPublish)+w.count(JobMerge)+w.count(JobTriage) != 0 {
		t.Fatal("a review did more than review")
	}
}

func TestSkippedReviewMayBeAskedForAgain(t *testing.T) {
	w := newForeign(t)
	w.say("@goblins-app review")
	w.look()
	w.finish(JobReview, ReviewResult{SHA: "head1",
		Result: core.ReviewResult{Verdict: core.VerdictSkipped}})
	w.want(core.StateAwaitingReview)
	w.say("@goblins-app review")
	w.look()
	w.wantJob(JobReview)
}

func TestWhoAndWhatCannotCommand(t *testing.T) {
	const body = "@goblins-app fix"
	reject := func(name string, change func(*foreign, *core.Event)) {
		t.Run(name, func(t *testing.T) {
			// On a pull request with no task yet, on an idle one, and on a finished one.
			for _, state := range []core.State{"", core.StateAwaitingReview, core.StateCompleted,
				core.StateBlocked, core.StateReviewing} {
				w := newForeign(t)
				if state != "" {
					tk := cloneTask(core.Task{ID: "t", Project: "p", Kind: core.TaskReviewOnly,
						Subject: prSubject, State: state, PullRequest: &w.pulls})
					w.task = &tk
				}
				ev := w.event(maintainer, body)
				change(w, &ev)
				if d := w.send(ev); d.Task != nil {
					t.Fatalf("in %q: %s, jobs %v", state, d.Reason, kinds(d))
				}
			}
		})
	}
	reject("no access", func(w *foreign, _ *core.Event) { w.perm = core.PermissionNone })
	reject("read access", func(w *foreign, _ *core.Event) { w.perm = core.PermissionRead })
	reject("triage access", func(w *foreign, _ *core.Event) { w.perm = core.PermissionTriage })
	reject("higher floor", func(w *foreign, _ *core.Event) {
		w.p.Commands.FixPermission = core.PermissionAdmin
	})
	reject("a bot", func(_ *foreign, ev *core.Event) {
		ev.Actor, ev.Comment.Author = botUser, botUser
	})
	reject("a bot with a person's account", func(w *foreign, _ *core.Event) {
		w.p.BotLogins = []string{maintainer.Login}
	})
	reject("someone else's words", func(_ *foreign, ev *core.Event) { ev.Actor = stranger })
	reject("the operator channel", func(_ *foreign, ev *core.Event) { ev.Source = SourceOperator })
	reject("the gate is off", func(w *foreign, _ *core.Event) { w.p.Commands.Fix = false })
	reject("everything is off", func(w *foreign, _ *core.Event) {
		w.p.Commands = PullRequestCommands{Handle: "goblins-app"}
	})
	reject("reviewing every pull request", func(w *foreign, _ *core.Event) {
		w.p.ReviewPullRequests, w.p.Commands.Fix = true, false
	})
}

func TestOnlyNewCommentsOnAPullRequestCommand(t *testing.T) {
	for name, change := range map[string]func(*core.Event){
		"an edit":            func(ev *core.Event) { ev.Type = core.EventCommentEdited },
		"a remark on a line": func(ev *core.Event) { ev.Type = core.EventReviewComment },
		"a review":           func(ev *core.Event) { ev.Type = core.EventPRReviewed },
		"an issue":           func(ev *core.Event) { ev.Subject.Kind = core.SubjectIssue },
		"a quote":            func(ev *core.Event) { ev.Comment.Body = "> " + ev.Comment.Body },
		"code":               func(ev *core.Event) { ev.Comment.Body = "```\n" + ev.Comment.Body + "\n```" },
		"a mention":          func(ev *core.Event) { ev.Comment.Body = "maybe " + ev.Comment.Body },
	} {
		t.Run(name, func(t *testing.T) {
			w := newForeign(t)
			ev := w.event(maintainer, "@goblins-app review")
			change(&ev)
			if d := w.send(ev); d.Task != nil {
				t.Fatalf("started: %s", d.Reason)
			}
			w.say("@goblins-app review")
			w.look()
			w.reviewed("head1")
			ev = w.event(maintainer, "@goblins-app review")
			change(&ev)
			if ev.Subject.Kind != core.SubjectPullRequest {
				return // such an event never finds this task
			}
			if d := w.send(ev); d.Task != nil {
				t.Fatalf("on a followed pull request: %s", d.Reason)
			}
		})
	}
}

func TestGoblinsOwnPullRequestTakesNoCommands(t *testing.T) {
	tk := at(core.StateAwaitingReview, "")
	tk.PullRequest = &core.PullRequest{Number: "9", Open: true}
	w := newForeign(t)
	w.task = tk
	if d := w.say("@goblins-app fix"); d.Task != nil {
		t.Fatalf("%s, jobs %v", d.Reason, kinds(d))
	}
}

func TestFixCorrectsValidatesPushesAndReviewsOnce(t *testing.T) {
	w := newForeign(t)
	w.toPublish("fix1")
	if n := w.task.Loops["implement"]; n != 1 {
		t.Fatalf("implementation rounds = %d", n)
	}
	if w.task.Command.HeadSHA != "head1" {
		t.Fatalf("the pinned head changed: %+v", w.task.Command)
	}
	w.published("fix1")
	if !w.said("Pushed `fix1` to `their-branch`, as @maintainer asked. Review findings addressed: 1") {
		t.Fatalf("not reported: %+v", w.jobs)
	}
	if f := w.task.Findings[0]; f.Status != core.FindingFixedPending || f.FixSHA != "fix1" {
		t.Fatalf("finding = %+v", f)
	}
	// What the review of the result says is for people: one command makes one push.
	w.finish(JobReview, ReviewResult{SHA: "fix1", Result: core.ReviewResult{
		Verdict: core.VerdictChangesRequested, Findings: []core.ReviewFinding{remarkOn("f2")}}})
	w.want(core.StateAwaitingReview)
	if w.count(JobPublish) != 1 || w.count(JobImplement) != 1 || w.task.Command != nil {
		t.Fatalf("jobs = %+v", w.jobs)
	}
	if w.task.Approval != nil || w.count(JobMerge) != 0 {
		t.Fatal("a correction approved or merged something")
	}
}

func TestFixIsBlockedWhenTheHeadMoved(t *testing.T) {
	for _, job := range []core.JobKind{JobTriage, JobImplement, JobValidate, JobPublish} {
		t.Run(string(job), func(t *testing.T) {
			w := newForeign(t)
			switch job {
			case JobTriage:
				w.say("@goblins-app fix")
				w.look(remarkOn("f1"))
			case JobImplement:
				w.toImplement()
			case JobValidate:
				w.toImplement()
				w.finish(JobImplement, ImplementResult{HeadSHA: "fix1", Changed: true})
			default:
				w.toPublish("fix1")
			}
			w.breaks(job, core.KindConflict)
			w.want(core.StateBlocked)
			if w.task.CurrentJob != nil {
				t.Fatalf("the push would be tried again: %+v", w.task.CurrentJob)
			}
			// Resuming starts over from the head as it is then, and judges the finding again.
			w.pulls.HeadSHA = "head2"
			w.say("/goblins resume")
			w.want(core.StateReviewing)
			w.look(remarkOn("f1"))
			w.wantJob(JobTriage)
			if w.task.Command.HeadSHA != "head2" {
				t.Fatalf("command = %+v", w.task.Command)
			}
		})
	}
}

func TestRefusedFixBlocksWithTheReasonAndAReviewStillWorks(t *testing.T) {
	w := newForeign(t)
	w.say("@goblins-app fix")
	w.finish(JobReconcile, ReconcileResult{PullRequest: w.pulls, FixRefused: "it is in a fork."})
	w.want(core.StateBlocked)
	if !w.said("it is in a fork.") || w.count(JobTriage)+w.count(JobImplement) != 0 {
		t.Fatalf("jobs = %+v", w.jobs)
	}
	w.say("@goblins-app review")
	w.want(core.StateReviewing)
	w.look()
	w.reviewed("head1")
	w.want(core.StateAwaitingReview)
}

func TestSecondCommandWaitsAndNeverRunsAlongside(t *testing.T) {
	t.Run("a fix during a review", func(t *testing.T) {
		w := newForeign(t)
		w.say("@goblins-app review")
		w.look()
		key := w.task.CurrentJob.IdempotencyKey
		w.say("@goblins-app review")
		if d := w.say("@goblins-app fix"); len(d.Jobs)+len(d.CancelKinds) != 0 {
			t.Fatalf("jobs %v, cancelled %v", kinds(d), d.CancelKinds)
		}
		w.say("@goblins-app review")
		if w.task.CurrentJob.IdempotencyKey != key || w.task.Command.Verb != core.CommandReview {
			t.Fatalf("the review was disturbed: %+v", w.task.CurrentJob)
		}
		w.reviewed("head1")
		w.wantJob(JobReconcile)
		if w.task.Command.Verb != core.CommandFix || w.task.NextCommand != nil {
			t.Fatalf("next = %+v, %+v", w.task.Command, w.task.NextCommand)
		}
	})
	t.Run("a review during a fix", func(t *testing.T) {
		w := newForeign(t)
		w.toPublish("fix1")
		w.say("@goblins-app review")
		w.wantJob(JobPublish)
		w.published("fix1")
		w.reviewed("fix1")
		w.look() // the queued review: the correction's own review answered it
		w.want(core.StateAwaitingReview)
		if w.count(JobReview) != 1 || w.said("already reviewed") {
			t.Fatalf("reviews = %d", w.count(JobReview))
		}
	})
	t.Run("a queued command after a refusal", func(t *testing.T) {
		w := newForeign(t)
		w.say("@goblins-app fix")
		w.say("@goblins-app review")
		w.finish(JobReconcile, ReconcileResult{PullRequest: w.pulls, FixRefused: "a fork."})
		w.want(core.StateReviewing)
		w.look()
		w.wantJob(JobReview)
		if !w.said("cannot fix this pull request: a fork.") {
			t.Fatal("the refusal was not explained")
		}
	})
}

func TestReplayedCommandsDoNothing(t *testing.T) {
	w := newForeign(t)
	ev := w.event(maintainer, "@goblins-app review")
	w.send(ev)
	for range 2 { // while it is under way, then once it is done
		if d := w.send(ev); d.Task != nil {
			t.Fatalf("replayed: %s", d.Reason)
		}
		if w.task.State == core.StateReviewing {
			w.look()
			w.reviewed("head1")
		}
	}
	w.send(core.Event{Project: "p", Type: core.EventPRClosed, Subject: prSubject, Actor: maintainer,
		PullRequest: &core.PullRequest{Number: "9"}})
	w.want(core.StateCompleted)
	if d := w.send(ev); d.Task != nil {
		t.Fatalf("replayed after closing: %s", d.Reason)
	}
}

func TestNewCommandTakesUpAStoppedTask(t *testing.T) {
	for name, stop := range map[string]func(*foreign){
		"failed":    func(w *foreign) { w.breaks(JobImplement, core.KindInternal) },
		"blocked":   func(w *foreign) { w.breaks(JobImplement, core.KindForbidden) },
		"cancelled": func(w *foreign) { w.say("/goblins cancel") },
		"closed": func(w *foreign) {
			w.send(core.Event{Project: "p", Type: core.EventPRClosed, Subject: prSubject,
				Actor: maintainer, PullRequest: &core.PullRequest{Number: "9"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newForeign(t)
			w.toImplement()
			stop(w)
			if s := w.task.State; !Terminal(s) && s != core.StateBlocked {
				t.Fatalf("not stopped: %s", s)
			}
			w.task.TokensUsed = 500
			d := w.say("@goblins-app fix")
			w.want(core.StateReviewing)
			w.wantJob(JobReconcile)
			if !slices.Contains(d.CancelKinds, JobCleanup) ||
				!slices.Contains(d.CancelKinds, JobImplement) {
				t.Fatalf("left running: %v", d.CancelKinds)
			}
			if w.task.TokenBudgetFrom != 500 || len(w.task.Sessions) != 0 {
				t.Fatalf("carried over: %+v", w.task)
			}
			w.look(remarkOn("f1"))
			w.wantJob(JobTriage) // accepted before, but never pushed
		})
	}
}

func TestRetryAndResumeOfAStoppedForeignTaskNeverPlan(t *testing.T) {
	w := newForeign(t)
	w.say("@goblins-app review")
	w.breaks(JobReconcile, core.KindInternal)
	w.want(core.StateFailed)
	w.task.ResumeState, w.task.CurrentJob = "", nil
	w.say("/goblins retry")
	w.want(core.StateReviewing)
	w.look()
	w.reviewed("head1")
	w.say("/goblins pause")
	w.want(core.StateBlocked)
	w.say("/goblins resume")
	w.look()
	w.want(core.StateAwaitingReview)
	if w.count(JobPlan) != 0 {
		t.Fatal("somebody else's pull request was planned")
	}
}

func TestFixWithNothingAcceptedPushesNothing(t *testing.T) {
	t.Run("no findings", func(t *testing.T) {
		w := newForeign(t)
		w.say("@goblins-app fix")
		w.look()
		w.want(core.StateAwaitingReview)
		if !w.said("nothing was pushed") || !w.said("`@goblins-app review` asks for that") {
			t.Fatalf("jobs = %+v", w.jobs)
		}
	})
	for _, decision := range []TriageDecision{TriageDisputed, TriageUnclear, TriageDesignChange} {
		t.Run(string(decision), func(t *testing.T) {
			w := newForeign(t)
			w.say("@goblins-app fix")
			w.look(remarkOn("f1"))
			w.finish(JobTriage, TriageResult{Items: []TriageItem{{ID: "f1", Decision: decision,
				Reply: "why?", Evidence: "a.go:1"}}})
			w.want(core.StateAwaitingReview)
			if w.count(JobReply) != 1 || !w.said("waiting for an answer in their thread: 1") {
				t.Fatalf("jobs = %+v", w.jobs)
			}
			// The answer alone starts nothing: this is not Goblins' pull request.
			w.send(core.Event{Project: "p", Type: core.EventReviewComment, Subject: prSubject,
				Actor: maintainer, Comment: &core.Comment{ID: "x", Author: maintainer, Body: "yes"}})
			if w.count(JobImplement) != 0 || w.task.CurrentJob != nil {
				t.Fatalf("jobs = %+v", w.jobs)
			}
		})
	}
}

func TestFixWithoutTriageTakesFindingsAboveTheFloor(t *testing.T) {
	w := newForeign(t)
	w.p.SkipReviewTriage = true
	w.p.ReviewMinSeverity = core.ReviewHigh
	low := remarkOn("f2")
	low.Severity = core.ReviewLow
	w.say("@goblins-app fix")
	w.look(remarkOn("f1"), low)
	w.want(core.StateImplementing)
	if w.task.Findings[0].Status != core.FindingNeedsFix ||
		w.task.Findings[1].Status != core.FindingOpen {
		t.Fatalf("findings = %+v", w.task.Findings)
	}
}

func TestFailedChecksAreCorrectedWithinBoundsAndNothingIsPushed(t *testing.T) {
	w := newForeign(t)
	w.toImplement()
	red := ValidateResult{Report: core.ValidationReport{Status: core.ValidationFailed,
		Summary: "red"}}
	for i := range w.p.MaxImplementLoops {
		w.finish(JobImplement, ImplementResult{HeadSHA: fmt.Sprintf("fix%d", i), Changed: true})
		w.finish(JobValidate, red)
	}
	w.want(core.StateBlocked)
	if w.count(JobPublish) != 0 {
		t.Fatal("pushed a commit that failed its checks")
	}
}

func TestClosedPullRequestIsLeftAlone(t *testing.T) {
	w := newForeign(t)
	w.pulls.Open = false
	w.say("@goblins-app fix")
	w.look()
	w.want(core.StateCompleted)
	if !w.said("is closed") || w.count(JobTriage) != 0 {
		t.Fatalf("jobs = %+v", w.jobs)
	}
}

// Automatic reviews and commands share a task, but only commands may lead to a push.
func TestAutomaticReviewNeverLeadsToWriting(t *testing.T) {
	w := newForeign(t)
	w.p.ReviewPullRequests = true
	w.send(core.Event{Project: "p", Type: core.EventPROpened, Subject: prSubject, Actor: maintainer,
		PullRequest: &w.pulls})
	w.finish(JobReview, ReviewResult{SHA: "head1", Result: core.ReviewResult{
		Verdict: core.VerdictChangesRequested, Findings: []core.ReviewFinding{remarkOn("f1")}}})
	w.want(core.StateAwaitingReview)
	next := w.pulls
	next.HeadSHA = "head2"
	w.send(core.Event{Project: "p", Type: core.EventPRSynchronized, Subject: prSubject,
		Actor: maintainer, PullRequest: &next})
	w.reviewed("head2")
	if w.count(JobReview) != 2 || w.count(JobImplement)+w.count(JobTriage) != 0 {
		t.Fatalf("jobs = %+v", w.jobs)
	}
}

func TestForeignTransitionsAreForForeignTasksOnly(t *testing.T) {
	for from, tos := range foreignTransitions {
		for _, to := range tos {
			if !CheckTaskTransition(core.TaskReviewOnly, from, to, "") {
				t.Errorf("%s -> %s refused", from, to)
			}
			if CheckTaskTransition(core.TaskIssue, from, to, "") {
				t.Errorf("%s -> %s allowed for a task with a design", from, to)
			}
		}
	}
	for _, to := range []core.State{core.StateImplementing, core.StatePROpen} {
		if CheckTaskTransition(core.TaskReviewOnly, core.StateCompleted, to, "") {
			t.Errorf("completed -> %s allowed", to)
		}
	}
}
