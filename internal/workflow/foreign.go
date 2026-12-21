package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// This file is about pull requests somebody else wrote. There is no design and no approval
// here: what may happen comes from the command an authorized person gave, and it ends with that.

// foreignTransitions are allowed on top of the table, for tasks about somebody else's pull
// request only. A person's new command takes such a task up again wherever it stopped, which
// nothing does for a task with a design.
var foreignTransitions = map[core.State][]core.State{
	core.StateBlocked:   {core.StateReviewing},
	core.StateCompleted: {core.StateReviewing},
	core.StateFailed:    {core.StateReviewing},
	core.StateCancelled: {core.StateReviewing},
	core.StatePROpen:    {core.StateAwaitingReview, core.StateCompleted},
}

// CheckTaskTransition is CheckTransition for a kind of task.
func CheckTaskTransition(kind core.TaskKind, from, to, resume core.State) bool {
	return CheckTransition(from, to, resume) ||
		(kind == core.TaskReviewOnly && slices.Contains(foreignTransitions[from], to))
}

// decidePullRequest starts a review of a pull request a person opened, when a project wants
// every one reviewed. That is all it allows: changing it takes a command.
func decidePullRequest(ev core.Event, f Facts, p Policy) Decision {
	if !p.ReviewPullRequests || ev.PullRequest == nil {
		return Decision{Ignored: "review-only workflow not enabled"}
	}
	if f.ActorPermission < p.MinInputPermission {
		return Decision{Ignored: "actor may not start work"}
	}
	t := cloneTask(core.Task{ID: TaskID(ev.Project, ev.Subject), Project: ev.Project,
		Kind: core.TaskReviewOnly, Subject: ev.Subject, State: core.StateDiscovered,
		Title: ev.PullRequest.Title, PullRequest: ev.PullRequest,
		HeadSHA: ev.PullRequest.HeadSHA, CreatedAt: f.Now})
	m := &machine{t: t, from: core.StateDiscovered, ev: ev, f: f, p: p}
	m.enqueueMain(JobReview, ReviewPayload{SHA: ev.PullRequest.HeadSHA},
		cmp.Or(p.ReviewerLimitKey, p.ImplementerLimitKey), 3)
	m.moveTo(core.StateReviewing, "pull request accepted for review")
	d := m.decision()
	d.IsNew = true
	return d
}

func (m *machine) clearPause() { m.t.PausedUntil = time.Time{} }

// looksAgain reports whether resuming means looking at the pull request again: nothing else is
// recorded to go on with.
func (m *machine) looksAgain() bool { return m.t.Foreign() && m.t.CurrentJob == nil }

// tidyForeign has a blocked task with nothing left to run resume with a new look, whatever
// state it was in.
func (m *machine) tidyForeign() {
	if m.looksAgain() && m.t.State == core.StateBlocked {
		m.t.ResumeState = core.StateReviewing
	}
}

// onLook goes on from what the SCM says about the pull request now. It pins the command to the
// head it found.
func (m *machine) onLook(res ReconcileResult) {
	pr := res.PullRequest
	m.t.CurrentJob, m.t.PendingInput = nil, false
	m.t.PullRequest, m.t.Title, m.changed = &pr, cmp.Or(pr.Title, m.t.Title), true
	if !pr.Open {
		if m.t.Command != nil {
			m.comment("This pull request is closed, so Goblins did nothing.")
		}
		m.t.Command, m.t.NextCommand = nil, nil
		m.finish("the pull request is closed")
		return
	}
	if pr.HeadSHA == "" {
		m.block("the head commit of the pull request is unknown")
		return
	}
	m.t.HeadSHA = pr.HeadSHA
	if m.t.Command == nil {
		m.endCommand("nothing was asked for")
		return
	}
	cmd := *m.t.Command
	cmd.HeadSHA = pr.HeadSHA
	m.t.Command = &cmd
	if cmd.Verb == core.CommandFix {
		m.lookForFixes(res)
		return
	}
	m.reviewOnce(cmd)
}

// reviewOnce reviews the pinned head, unless that was already done: no command pays for the
// same review twice.
func (m *machine) reviewOnce(cmd core.PullRequestCommand) {
	if m.reviewed(cmd.HeadSHA) {
		if !cmd.Queued { // otherwise the review it waited for answered it
			m.comment(fmt.Sprintf("Goblins already reviewed `%s`, so it did not review it again. "+
				"A new commit can be reviewed.", short(cmd.HeadSHA)))
		}
		m.endCommand("this commit was already reviewed")
		return
	}
	m.enqueueMain(JobReview, ReviewPayload{SHA: cmd.HeadSHA}, m.reviewLimitKey(), 3)
	m.moveTo(core.StateReviewing, "reviewing "+cmd.HeadSHA)
}

func (m *machine) reviewed(sha string) bool {
	return m.t.ReviewedKey == reviewKey(sha) || slices.Contains(m.t.ReviewedKeys, reviewKey(sha))
}

// onForeignReviewed ends a review, which is where every command ends.
func (m *machine) onForeignReviewed(sha string, verdict core.ReviewVerdict) {
	if verdict == core.VerdictSkipped {
		m.t.ReviewedKey = "" // nobody read it, so asking again is not asking twice
		if m.t.Command != nil {
			m.comment(fmt.Sprintf("No reviewer was available, so `%s` was not reviewed.",
				short(sha)))
		}
		m.endCommand("no reviewer was available")
		return
	}
	m.t.ReviewedKeys = lastOf(append(slices.Clone(m.t.ReviewedKeys), reviewKey(sha)),
		maxReviewedKeys)
	m.endCommand("review published")
}

// lookForFixes judges the open review findings on the pinned head, as #39 does on Goblins' own
// pull requests.
func (m *machine) lookForFixes(res ReconcileResult) {
	if res.FixRefused != "" {
		m.refuse(res.FixRefused)
		return
	}
	// What was accepted but never pushed has to be judged again: the work on it is gone.
	m.t.Findings = slices.Clone(m.t.Findings)
	for i := range m.t.Findings {
		if m.t.Findings[i].Status == core.FindingNeedsFix {
			m.t.Findings[i].Status = core.FindingOpen
		}
	}
	m.t.Findings = mergeFindings(m.t.Findings, res.Findings)
	if m.p.SkipReviewTriage {
		m.fixUnjudged()
		return
	}
	if !m.converse(res) {
		m.nothingToFix()
	}
}

// refuse says why a correction cannot happen. The task blocks, unless something else is waiting
// that may be possible, such as a review.
func (m *machine) refuse(why string) {
	if m.t.NextCommand != nil {
		m.comment("Goblins cannot fix this pull request: " + why)
		m.endCommand("cannot fix this pull request: " + why)
		return
	}
	m.block(why)
}

// fixUnjudged takes every open finding as it is, for a project that skips triage.
func (m *machine) fixUnjudged() {
	var fixes []core.ReviewFinding
	for i := range m.t.Findings {
		f := &m.t.Findings[i]
		if f.Status == core.FindingOpen && f.Body != "" &&
			f.Severity.Rank() >= m.p.ReviewMinSeverity.Rank() {
			m.setStatus(f, core.FindingNeedsFix, "taken as it is, without triage")
			fixes = append(fixes, *f)
		}
	}
	if len(fixes) == 0 {
		m.nothingToFix()
		return
	}
	m.startFix(RenderReviewFeedback(fixes, m.t.HeadSHA), len(fixes))
}

// startFix sends accepted findings to the implementer. One command makes one correction: what
// a review of the result says is for the pull request's author to act on.
func (m *machine) startFix(feedback string, n int) {
	m.t.Loops["implement"] = 1
	m.t.CorrectionFeedback = feedback
	m.enqueueMain(JobImplement, ImplementPayload{ReviewFeedback: feedback},
		m.p.ImplementerLimitKey, 3)
	m.moveTo(core.StateImplementing, fmt.Sprintf("correcting %d findings on %s", n, m.t.HeadSHA))
}

func (m *machine) nothingToFix() {
	msg := fmt.Sprintf("There is no accepted review finding to fix on `%s`, so nothing was pushed.",
		short(m.t.HeadSHA))
	if m.p.Commands.Review && !m.reviewed(m.t.HeadSHA) {
		msg += fmt.Sprintf(" Goblins has not reviewed this commit: `@%s review` asks for that.",
			m.p.Commands.Handle)
	}
	m.comment(msg + m.awaitedAnswers())
	m.endCommand("no accepted finding to fix")
}

// awaitedAnswers says that some findings wait for a person, and how to go on after answering:
// an answer alone never makes Goblins touch somebody else's pull request.
func (m *machine) awaitedAnswers() string {
	n := 0
	for _, f := range m.t.Findings {
		if f.Status == core.FindingAwaitingReviewer || f.Status == core.FindingDisputed {
			n++
		}
	}
	if n == 0 {
		return ""
	}
	return fmt.Sprintf("\n\nFindings waiting for an answer in their thread: %d. Once answered, "+
		"comment `@%s fix` again.", n, m.p.Commands.Handle)
}

// onForeignPublished reports a pushed correction where people asked for it, and has the new
// head reviewed.
func (m *machine) onForeignPublished() {
	n := 0
	for _, f := range m.t.Findings {
		if f.Status == core.FindingNeedsFix {
			n++
		}
	}
	m.confirmFixes()
	who := ""
	if m.t.Command != nil {
		who = ", as @" + m.t.Command.Actor.Login + " asked"
	}
	m.comment(fmt.Sprintf("Pushed `%s` to `%s`%s. Review findings addressed: %d. The project's "+
		"checks passed on that commit, and it gets a review of its own next.%s", m.t.HeadSHA,
		safePath(m.t.PullRequest.Head), who, n, m.awaitedAnswers()))
	m.enqueueMain(JobReview, ReviewPayload{SHA: m.t.HeadSHA}, m.reviewLimitKey(), 3)
}

// beyondPullRequest declines a finding that asks for more than the pull request is about. There
// is no design to revise here, so that work is a person's to start.
func (m *machine) beyondPullRequest(f *core.ReviewFinding, evidence string) {
	m.setStatus(f, core.FindingDisputed, "beyond this pull request: "+evidence)
	m.reply(f, cleanReply("This goes beyond what this pull request changes, so I have left it "+
		"as it is: "+evidence))
}

// afterTriage goes on when no finding needs a correction.
func (m *machine) afterTriage() {
	if m.t.Foreign() {
		m.nothingToFix()
		return
	}
	m.enqueueReconcile()
}
