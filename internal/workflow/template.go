package workflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

// This file is where a template matters to the state machine. It can end a task after planning
// and stop a change outside its paths, and nothing here lets it start something.

// TemplateLabel gives tickets that have a label another template than the project's.
type TemplateLabel struct{ Label, Template string }

// FindTemplate returns the template a task names. A task from before templates names none.
func (p Policy) FindTemplate(name string) (core.Template, bool) {
	if name == "" {
		return core.BuiltinTemplates()[core.TemplateDefault], true
	}
	t, ok := p.Templates[name]
	return t, ok
}

// templateFor picks a new ticket's template. Labels need no permission check of their own: no
// template does more than the default one.
func (p Policy) templateFor(ev core.Event) string {
	name := p.Template
	i := slices.IndexFunc(p.TemplateLabels, func(l TemplateLabel) bool {
		return ev.Label == l.Label || slices.Contains(ev.Issue.Labels, l.Label)
	})
	if i >= 0 {
		name = p.TemplateLabels[i].Template
	}
	if name == core.TemplateDefault {
		return ""
	}
	return name
}

func (m *machine) template() (core.Template, bool) {
	t, ok := m.p.FindTemplate(m.t.Template)
	if !ok {
		m.block("its template `" + safePath(m.t.Template) + "` is not configured any more")
	}
	return t, ok
}

// planUsable checks that a planner returned one thing, and one its task's template has a use for.
func (m *machine) planUsable(res PlanResult) bool {
	tpl, ok := m.template()
	if !ok {
		return false
	}
	answers := 0
	for _, given := range []bool{len(res.Questions) > 0, res.Design != "", res.Report != ""} {
		if given {
			answers++
		}
	}
	wanted, unwanted := "a design", res.Report
	if tpl.Investigates() {
		wanted, unwanted = "a report", res.Design
	}
	if answers != 1 || unwanted != "" {
		m.block("the planner returned a result that is neither questions nor " + wanted)
		return false
	}
	return true
}

// postReport puts what an investigation found on the ticket, which ends the task once it is there.
func (m *machine) postReport(report string) {
	m.t.ReportCommentKey = m.comment("## Investigation report\n\n" + inertDesign(report) +
		"\n\n---\nThis task only investigates: nothing was changed, and nothing will be.")
	m.reason = "investigation report ready"
}

// reportPosted handles the outcome of that comment, and reports whether this was it.
func (m *machine) reportPosted(o *core.JobOutcome) bool {
	if m.t.ReportCommentKey == "" || o.Key != m.t.ReportCommentKey {
		return false
	}
	m.t.ReportCommentKey = ""
	m.changed = true
	m.reason = "investigation report posted"
	switch {
	case m.t.State != core.StateInvestigating:
	case !o.OK:
		m.block("the investigation report could not be posted: " + o.Message)
	case m.t.PendingInput:
		m.t.PendingInput = false
		m.replan("input arrived during investigation")
	default:
		m.finish(m.reason)
	}
	return true
}

// outsideTemplate stops a change that touches what its template does not cover. It looks at the
// paths of the commit, never at what a model says it did.
func (m *machine) outsideTemplate(res ImplementResult) bool {
	tpl, ok := m.template()
	if !ok {
		return true
	}
	if len(tpl.AllowedPaths) == 0 {
		return false
	}
	why := scopeViolation(ApprovalProfile{AllowedPaths: tpl.AllowedPaths}, res)
	if why == "" {
		return false
	}
	m.block(fmt.Sprintf("the `%s` template does not allow this change: %s", tpl.Name, why))
	return true
}

func checkDecision(d Decision, p Policy, resume core.State) bool {
	if d.From == core.StateInvestigating && d.Task.State == core.StateCompleted {
		tpl, ok := p.FindTemplate(d.Task.Template)
		return ok && tpl.Investigates()
	}
	return CheckTaskTransition(d.Task.Kind, d.From, d.Task.State, resume)
}

func templateLine(t *core.Task) string {
	if name := cmp.Or(t.Template, core.TemplateDefault); name != core.TemplateDefault {
		return "- Template: " + strings.ReplaceAll(name, "`", "") + "\n"
	}
	return ""
}
