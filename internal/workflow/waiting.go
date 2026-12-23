package workflow

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// This file has tasks wait for each other: for those a person said come first, and for those
// changing the same files. A task waits before it starts a job, never in the middle of one, and
// one that has claimed areas never waits, so two tasks cannot wait for each other.

const maxDependencies = 20

// NamedTask is a ticket someone named in a command, as looked up by the engine.
type NamedTask struct {
	Ref    string
	TaskID string
	// Refused says why the task cannot wait for it.
	Refused string
}

// Overlap is an unfinished task that is changing an area this one is about to change.
type Overlap struct {
	TaskID string
	// Ref is empty when it belongs to another project, whose tickets are not this one's to know.
	Ref  string
	Area string
}

var ticketRef = regexp.MustCompile(
	`^(?:([a-z0-9][a-z0-9_-]*):)?#?([A-Za-z0-9][A-Za-z0-9._-]*)$`)

// obstacle is why a job cannot start yet. One that is dead will not go away by waiting.
type obstacle struct {
	reason string
	dead   bool
	heldBy []string
}

func (m *machine) obstacle(kind core.JobKind) obstacle {
	var open []string
	for _, d := range m.t.DependsOn {
		switch s := m.f.Others[d.TaskID]; s {
		case core.StateCompleted:
		case core.StateFailed, core.StateCancelled:
			return obstacle{dead: true, reason: fmt.Sprintf("it depends on %s, which is %s",
				d.Ref, s)}
		default:
			open = append(open, d.Ref)
		}
	}
	if len(open) > 0 {
		return obstacle{reason: "it depends on " + strings.Join(open, ", ")}
	}
	if kind != JobImplement || m.t.OverlapAllowed || m.p.AllowOverlap || m.f.HoldsClaim {
		return obstacle{}
	}
	var out obstacle
	var why []string
	for _, o := range m.f.Overlaps {
		out.heldBy = append(out.heldBy, o.TaskID)
		who := o.Ref
		if who == "" {
			who = "a task of another project"
		}
		why = append(why, fmt.Sprintf("%s is changing `%s` too", who, safePath(o.Area)))
	}
	out.reason = strings.Join(why, ", ")
	return out
}

// waitForTasks keeps planning and implementing from starting before their time, whatever path
// led to them, and lets a task that waited go on.
func (m *machine) waitForTasks() {
	if m.t.State == core.StateWaitingForTask ||
		(m.t.State == core.StateBlocked && m.t.DependencyFailed) {
		m.lookAtTasks()
	}
	m.holdNewJob()
	if m.t.State != core.StateWaitingForTask {
		m.t.HeldBy = nil
	}
	if m.t.State != core.StateBlocked {
		m.t.DependencyFailed = false
	}
	m.dropClaim()
}

func (m *machine) lookAtTasks() {
	kind := JobPlan
	if cur := m.t.CurrentJob; cur != nil {
		kind = cur.Kind
	}
	o := m.obstacle(kind)
	switch {
	case o.reason == "":
		m.resume("what it waited for is done")
	case o.dead != m.t.DependencyFailed:
		m.hold(o)
	case !o.dead && (o.reason != m.t.Reason || !slices.Equal(o.heldBy, m.t.HeldBy)):
		m.hold(o)
	}
}

func (m *machine) holdNewJob() {
	cur := m.t.CurrentJob
	if cur == nil || m.t.Foreign() || (cur.Kind != JobPlan && cur.Kind != JobImplement) {
		return
	}
	i := slices.IndexFunc(m.jobs, func(d core.JobDraft) bool {
		return d.IdempotencyKey == cur.IdempotencyKey
	})
	if i < 0 {
		return
	}
	tpl, ok := m.p.FindTemplate(m.t.Template)
	o := m.obstacle(cur.Kind)
	if ok && o.reason == "" && (cur.Kind == JobPlan || !tpl.Investigates()) {
		if cur.Kind == JobImplement && !m.f.HoldsClaim {
			m.claimAreas(m.t.Areas, !m.t.OverlapAllowed && !m.p.AllowOverlap)
		}
		return
	}
	m.jobs = slices.Delete(m.jobs, i, i+1)
	switch {
	case !ok:
		m.template()
	case o.reason != "":
		m.hold(o)
	default:
		m.block("its template `" + safePath(tpl.Name) + "` only investigates")
	}
}

func (m *machine) hold(o obstacle) {
	m.t.HeldBy = o.heldBy
	if !o.dead {
		m.interrupt(core.StateWaitingForTask, o.reason, time.Time{})
		return
	}
	m.blockWithDetail(o.reason, "This goes on by itself if that task is run again and completes. "+
		"To go on without it, a maintainer can comment `/goblins depends-on none`, or name other "+
		"tickets.")
	m.t.DependencyFailed = true
}

func (m *machine) claimAreas(areas []string, exclusive bool) {
	if m.p.Repository == "" || len(areas) == 0 {
		return
	}
	m.claim = &core.ClaimRequest{Repository: m.p.Repository, Areas: areas, Exclusive: exclusive}
}

// dropClaim gives up a task's areas when it goes back to planning, as it may then have to wait
// for another one. A change that exists, in a pull request or waiting for approval, keeps them.
func (m *machine) dropClaim() {
	if m.f.HoldsClaim && m.planning() && m.t.PullRequest == nil && m.t.Escalated == "" {
		m.claim = &core.ClaimRequest{Repository: m.p.Repository}
		m.changed = true
	}
}

// reclaim takes back the areas a failed task gave up, for the changes it already made. One
// about to change more has to wait its turn instead.
func (m *machine) reclaim() {
	if cur := m.t.CurrentJob; m.t.HeadSHA != "" && cur != nil && cur.Kind != JobPlan &&
		cur.Kind != JobImplement {
		m.claimAreas(m.t.Areas, false)
	}
}

// onInputWhileWaiting keeps a reply the tracker will never list. The planner reads the others
// when it starts.
func (m *machine) onInputWhileWaiting(c *core.Comment) {
	if m.t.ResumeState != core.StateInvestigating || m.ev.Source != SourceOperator {
		m.ignore("this waits for another task: planning reads the conversation when it starts")
		return
	}
	m.recordManualInput(c)
	m.changed = true
	m.reason = "input kept for planning"
}

// changedAreas adds what a commit really changed to what the design said it would.
func (m *machine) changedAreas(res ImplementResult) {
	if !res.Changed || m.t.Foreign() {
		return
	}
	paths := res.ChangedPaths
	if res.ChangedFiles > len(paths) {
		paths = []string{core.WholeRepository}
	}
	m.t.Areas = core.CleanAreas(slices.Concat(m.t.Areas, paths))
	m.claimAreas(m.t.Areas, false)
}

// dependencyRefs returns the tickets a depends-on command names.
func dependencyRefs(ev core.Event) []string {
	if ev.Type != core.EventCommentCreated || ev.Comment == nil {
		return nil
	}
	words := strings.Fields(firstLine(ev.Comment.Body))
	if len(words) < 3 || words[0] != "/goblins" || words[1] != "depends-on" ||
		len(words) > maxDependencies+2 || (len(words) == 3 && words[2] == "none") {
		return nil
	}
	return words[2:]
}

// canStillWait reports whether nothing was built yet: a workspace already made from the base
// would lack what the other task adds.
func (m *machine) canStillWait() bool {
	if m.t.PullRequest != nil || m.t.HeadSHA != "" {
		return false
	}
	return m.t.State == core.StateWaitingForTask || m.t.DependencyFailed || m.planning()
}

// planning reports whether the task is, or was before a pause, short of an approved design.
func (m *machine) planning() bool {
	s := m.t.State
	if paused(s) {
		s = m.t.ResumeState
	}
	return s == core.StateInvestigating || s == core.StateWaitingForUser ||
		s == core.StateDesignProposed
}

// onDependsOn replaces what the task waits for. It takes effect as a whole or not at all.
func (m *machine) onDependsOn(args []string, c *core.Comment) {
	if m.t.Foreign() || !m.canStillWait() {
		m.reject(c, "Ignored: work on this has already started, so it cannot wait for others now.")
		return
	}
	if len(args) == 0 {
		m.reject(c, "Ignored: name the tickets to wait for, as in `/goblins depends-on #12`, or "+
			"`none`.")
		return
	}
	if len(args) > maxDependencies {
		m.reject(c, fmt.Sprintf("Ignored: a task can depend on %d others at most.",
			maxDependencies))
		return
	}
	var refused, refs []string
	var deps []core.Dependency
	for _, n := range m.f.Named {
		if n.Refused != "" {
			refused = append(refused, "- "+n.Refused)
			continue
		}
		if !slices.Contains(refs, n.Ref) {
			refs = append(refs, n.Ref)
			deps = append(deps, core.Dependency{TaskID: n.TaskID, Ref: n.Ref, By: c.Author.Login,
				At: m.f.Now})
		}
	}
	if len(refused) > 0 {
		m.reject(c, "Nothing changed, as this cannot depend on all of these:\n\n"+
			strings.Join(refused, "\n"))
		return
	}
	if len(deps) == 0 && !slices.Equal(args, []string{"none"}) {
		m.reject(c, "Ignored: the tickets to wait for could not be looked up.")
		return
	}
	m.t.DependsOn = deps
	m.reason = "dependencies set by " + c.Author.Login
	if len(deps) == 0 {
		m.comment("This does not depend on another ticket any more.")
	} else {
		m.comment("This starts once these are done: " + strings.Join(refs, ", ") + ".")
	}
	if m.t.State == core.StateInvestigating && m.t.CurrentJob != nil {
		if o := m.obstacle(JobPlan); o.reason != "" {
			m.cancel, m.t.PendingInput = slices.Clone(mainKinds), false
			m.hold(o)
		}
	}
}

// resumeWaiting answers someone resuming a task that waits. Only the operator of the
// installation may let two tasks change the same area.
func (m *machine) resumeWaiting(c *core.Comment) {
	if len(m.t.HeldBy) > 0 && m.ev.Source == SourceOperator {
		m.t.OverlapAllowed = true
		m.changed = true
		m.reason = "overlap allowed by " + c.Author.Login
		return
	}
	how := "To go on without it, use `/goblins depends-on none`."
	if len(m.t.HeldBy) > 0 {
		how = "The operator of this installation can let it go on now, by resuming it from there."
	}
	m.reject(c, "This waits because "+m.t.Reason+", and goes on by itself after that. "+how)
}
