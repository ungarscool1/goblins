package workflow

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

// maxSeenCommands and maxReviewedKeys bound what a task remembers of a long-lived pull request.
const (
	maxSeenCommands = 100
	maxReviewedKeys = 100
)

// PullRequestCommands says what people may ask for on a pull request somebody else wrote. The
// zero value allows nothing, and each command has a gate of its own.
type PullRequestCommands struct {
	// Handle is the account commands are addressed to, without the leading @.
	Handle      string
	Review, Fix bool
	// The least access a person needs for each command.
	ReviewPermission, FixPermission core.Permission
}

// Enabled reports whether any command can be used.
func (c PullRequestCommands) Enabled() bool { return c.Review || c.Fix }

// Permission is the least access needed for a command. It is never below write, whatever is
// configured.
func (c PullRequestCommands) Permission(v core.CommandVerb) core.Permission {
	if v == core.CommandFix {
		return max(c.FixPermission, core.PermissionWrite)
	}
	return max(c.ReviewPermission, core.PermissionWrite)
}

func (c PullRequestCommands) allows(v core.CommandVerb) bool {
	return (v == core.CommandReview && c.Review) || (v == core.CommandFix && c.Fix)
}

// commandBody is a whole comment made of one command. Up to three spaces may precede it: four
// make a code block.
var commandBody = regexp.MustCompile(
	`^ {0,3}@([A-Za-z0-9-]+)[ \t]+(?i:(review)|(fix)(?:[ \t]+the[ \t]+review[ \t]+findings)?)[.!]?$`)

// Parse returns the command a comment is, or nothing. The command must be the whole comment:
// that rules out quotes, code blocks and mentions in passing, and no instruction next to it can
// go unnoticed, such as one limiting what to change.
func (c PullRequestCommands) Parse(body string) core.CommandVerb {
	m := commandBody.FindStringSubmatch(strings.TrimRight(strings.TrimLeft(body, "\r\n"), " \t\r\n"))
	switch {
	case m == nil || c.Handle == "" || !strings.EqualFold(m[1], c.Handle):
		return ""
	case m[2] != "":
		return core.CommandReview
	}
	return core.CommandFix
}

// commandIn returns the command an event carries. Only a new comment in a pull request's own
// conversation can carry one: an edit, a review or a remark on a line never does.
func commandIn(ev core.Event, p Policy) core.CommandVerb {
	if ev.Type != core.EventCommentCreated || ev.Comment == nil ||
		ev.Subject.Kind != core.SubjectPullRequest {
		return ""
	}
	return p.Commands.Parse(ev.Comment.Body)
}

// commandRefusal says why a command is not accepted, or nothing. Refusals are only logged, so
// that nobody without access can make Goblins post, let alone work.
func commandRefusal(verb core.CommandVerb, ev core.Event, f Facts, p Policy) string {
	author := ev.Comment.Author
	switch {
	case ev.Source == SourceOperator:
		return "commands on a pull request are given there, where the SCM knows their author"
	case !isHuman(author, p) || !isHuman(ev.Actor, p) || author.Login != ev.Actor.Login:
		return "command by automation"
	case !p.Commands.allows(verb):
		return fmt.Sprintf("the %s command is turned off", verb)
	case f.ActorPermission < p.Commands.Permission(verb):
		return fmt.Sprintf("commenter lacks permission for the %s command", verb)
	}
	return ""
}

func newCommand(verb core.CommandVerb, ev core.Event) *core.PullRequestCommand {
	return &core.PullRequestCommand{Verb: verb, Actor: ev.Comment.Author,
		CommentID: ev.Comment.ID, At: ev.Comment.CreatedAt}
}

// decideCommand starts following a pull request because someone gave a command on it.
func decideCommand(ev core.Event, f Facts, p Policy) Decision {
	verb := commandIn(ev, p)
	if verb == "" {
		return Decision{Ignored: "event does not start work"}
	}
	if why := commandRefusal(verb, ev, f, p); why != "" {
		return Decision{Ignored: why}
	}
	s := ev.Subject
	t := cloneTask(core.Task{ID: TaskID(ev.Project, s), Project: ev.Project,
		Kind: core.TaskReviewOnly, Subject: s, State: core.StateDiscovered, CreatedAt: f.Now,
		// The look that comes first fills in the rest: a comment does not say.
		PullRequest: &core.PullRequest{Repo: core.RepoRef{Slug: s.Container},
			Number: s.ExternalID, Open: true}})
	m := &machine{t: t, from: core.StateDiscovered, ev: ev, f: f, p: p}
	m.begin(newCommand(verb, ev))
	d := m.decision()
	d.IsNew = true
	return d
}

// restartByCommand lets a new command take up a pull request whose task had finished: it was
// closed and opened again, or the work on it failed or was cancelled.
func restartByCommand(task *core.Task, ev core.Event, f Facts, p Policy) (Decision, bool) {
	if !task.Foreign() || commandIn(ev, p) == "" {
		return Decision{}, false
	}
	m := &machine{t: cloneTask(*task), from: task.State, ev: ev, f: f, p: p}
	m.onCommand()
	return m.decision(), true
}

// onCommand handles a command on a pull request that already has a task, and reports whether
// the event carried one.
func (m *machine) onCommand() bool {
	verb := commandIn(m.ev, m.p)
	if verb == "" {
		return false
	}
	if !m.t.Foreign() {
		m.ignore("commands are for other people's pull requests: this one is already followed")
		return true
	}
	if why := commandRefusal(verb, m.ev, m.f, m.p); why != "" {
		m.ignore(why)
		return true
	}
	if slices.Contains(m.t.SeenCommands, m.ev.Comment.ID) {
		m.ignore("this command was already accepted")
		return true
	}
	cmd := newCommand(verb, m.ev)
	switch s := m.t.State; {
	case s == core.StateBlocked && m.f.ActorPermission < m.p.MinApprovePermission:
		// Starting over takes the task out of its block, as `/goblins resume` does.
		m.ignore("the task is blocked, and the commenter may not resume it")
	case s == core.StateBlocked || Terminal(s):
		left := m.t.NextCommand
		// A cleanup still on its way would remove the workspace this is about to use.
		m.cancel = append(slices.Clone(mainKinds), JobCleanup)
		m.begin(cmd)
		if s == core.StateBlocked && left != nil && left.Verb == core.CommandFix &&
			verb == core.CommandReview {
			m.t.NextCommand = left
		}
	case s == core.StateAwaitingReview && m.t.CurrentJob == nil:
		m.begin(cmd)
	default:
		m.queue(cmd)
	}
	return true
}

func (m *machine) sawCommand(id string) {
	m.t.SeenCommands = lastOf(append(slices.Clone(m.t.SeenCommands), id), maxSeenCommands)
}

func lastOf(s []string, n int) []string { return s[max(len(s)-n, 0):] }

// queue keeps a command for when the work under way is done. One is enough: a correction ends
// with a review of its own, so it stands for both, and asking twice for one thing is one thing.
func (m *machine) queue(cmd *core.PullRequestCommand) {
	m.sawCommand(cmd.CommentID)
	m.changed = true
	m.reason = fmt.Sprintf("%s requested by %s, after the work under way", cmd.Verb,
		cmd.Actor.Login)
	cmd.Queued = true
	if next := m.t.NextCommand; next == nil ||
		(next.Verb == core.CommandReview && cmd.Verb == core.CommandFix) {
		m.t.NextCommand = cmd
	}
}

// begin starts a command with a look at the pull request, which pins the commit it is about.
// Nothing carries over from the command before: not its sessions, its rounds or its budget.
func (m *machine) begin(cmd *core.PullRequestCommand) {
	if !slices.Contains(m.t.SeenCommands, cmd.CommentID) {
		m.sawCommand(cmd.CommentID)
	}
	m.t.Command, m.t.NextCommand = cmd, nil
	m.t.Sessions = map[core.AgentRole]string{}
	for _, k := range []string{"plan", "implement", "review_fix", "triage", loopLimitPause} {
		delete(m.t.Loops, k)
	}
	m.t.TokenBudgetFrom = m.t.TokensUsed
	m.t.CorrectionFeedback, m.t.ResumeState, m.t.Reason = "", "", ""
	m.clearPause()
	m.enqueueReconcile()
	m.moveTo(core.StateReviewing, fmt.Sprintf("%s requested by %s in comment %s", cmd.Verb,
		cmd.Actor.Login, cmd.CommentID))
}

// endCommand goes idle, or on to the command that was waiting.
func (m *machine) endCommand(reason string) {
	m.t.CurrentJob, m.t.Command = nil, nil
	m.clearPause()
	if next := m.t.NextCommand; next != nil {
		m.begin(next)
		return
	}
	if m.p.StopAtReport && !m.p.Commands.Enabled() {
		m.moveTo(core.StateCompleted, reason)
		return
	}
	m.moveTo(core.StateAwaitingReview, reason)
}
