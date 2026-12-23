package workflow

import (
	"context"
	"slices"
	"strconv"

	"github.com/ungarscool1/goblins/internal/core"
)

// aboutOthers looks up what a decision may need to know about other tasks.
func (e *Engine) aboutOthers(ctx context.Context, t *core.Task, ev core.Event, p Policy,
	f *Facts) error {
	if t == nil || t.Foreign() || t.State.IsTerminal() && t.State != core.StateFailed {
		return nil
	}
	f.Others = map[string]core.State{}
	// Only for someone whose command counts, so that nobody else can probe for tasks.
	if refs := dependencyRefs(ev); refs != nil && f.ActorPermission >= p.MinApprovePermission {
		if err := e.resolve(ctx, t, refs, p, f); err != nil {
			return err
		}
	}
	for _, d := range t.DependsOn {
		other, err := e.Store.GetTask(ctx, d.TaskID)
		if err != nil {
			return err
		}
		f.Others[d.TaskID] = other.State
	}
	if len(t.Areas) == 0 || p.Repository == "" {
		return nil
	}
	return e.overlaps(ctx, t, p, f)
}

func (e *Engine) overlaps(ctx context.Context, t *core.Task, p Policy, f *Facts) error {
	claims, err := e.Store.AreaClaims(ctx, p.Repository)
	if err != nil {
		return err
	}
	for _, c := range claims {
		if c.TaskID == t.ID {
			f.HoldsClaim = true
			continue
		}
		area := core.SharedArea(t.Areas, c.Areas)
		if area == "" {
			continue
		}
		other, err := e.Store.GetTask(ctx, c.TaskID)
		if err != nil {
			return err
		}
		o := Overlap{TaskID: c.TaskID, Area: area}
		if other.Project == t.Project {
			o.Ref = refName(other.Subject.ExternalID)
		}
		f.Overlaps = append(f.Overlaps, o)
	}
	return nil
}

func refName(id string) string {
	if _, err := strconv.Atoi(id); err == nil {
		return "#" + id
	}
	return id
}

func (e *Engine) resolve(ctx context.Context, t *core.Task, refs []string, p Policy,
	f *Facts) error {
	graph, err := e.Store.WaitGraph(ctx)
	if err != nil {
		return err
	}
	for _, ref := range refs {
		n, state, err := e.named(ctx, t, ref, p)
		if err != nil {
			return err
		}
		switch {
		case n.Refused != "":
		case n.TaskID == t.ID:
			n.Refused = n.Ref + " is this ticket."
		case graph.Reaches(n.TaskID, t.ID):
			n.Refused = n.Ref + " already waits for this ticket, directly or through others, so " +
				"neither would ever start."
		case state == core.StateFailed || state == core.StateCancelled:
			n.Refused = n.Ref + " is " + string(state) + "."
		default:
			f.Others[n.TaskID] = state
		}
		f.Named = append(f.Named, n)
	}
	return nil
}

// named finds the task of a ticket. A project the operator did not list gets one answer,
// whether it exists or not.
func (e *Engine) named(ctx context.Context, t *core.Task, ref string,
	p Policy) (NamedTask, core.State, error) {
	parts := ticketRef.FindStringSubmatch(ref)
	if parts == nil {
		return NamedTask{Refused: "One of them does not name a ticket. Use its number or key, " +
			"after `project:` if it is in another project."}, "", nil
	}
	project, id := parts[1], parts[2]
	n, subject := NamedTask{Ref: refName(id)}, t.Subject
	if project != "" && project != t.Project {
		n.Ref = project + ":" + id
		other, ok := e.Policies(project)
		if !ok || !slices.Contains(p.DependsOnProjects, project) {
			n.Refused = n.Ref + " is not in a project this one may depend on."
			return n, "", nil
		}
		t = &core.Task{Project: project}
		subject = other.Tickets
	}
	subject.Kind, subject.ExternalID = core.SubjectIssue, id
	found, err := e.Store.FindTask(ctx, t.Project, subject)
	if core.IsKind(err, core.KindNotFound) {
		n.Refused = "Goblins has no task for " + n.Ref + ". Start work on it first."
		return n, "", nil
	}
	n.TaskID = found.ID
	return n, found.State, err
}
