package app

import (
	"cmp"
	"strings"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/pipeline"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// applyWorkflow adds what a project's templates and dependencies need to its policy.
func applyWorkflow(p *workflow.Policy, cfg config.Config, pc config.Project) {
	w := pc.Workflow
	p.Templates = cfg.WorkflowTemplates()
	p.Template = cmp.Or(w.Template, core.TemplateDefault)
	for _, l := range w.Labels {
		p.TemplateLabels = append(p.TemplateLabels,
			workflow.TemplateLabel{Label: l.Label, Template: l.Template})
	}
	if t := p.Templates[p.Template]; t.ReviewsOnly() {
		p.ReviewPullRequests = true
	}
	p.Repository = pc.SCM + "/" + pc.Repository
	p.AllowOverlap = w.Overlap == config.OverlapAllow
	p.Tickets = core.Subject{Provider: pc.Tracker,
		Container: cmp.Or(pc.TrackerContainer, pc.Repository)}
	p.DependsOnProjects = w.DependsOnProjects
}

// checkRequired refuses a project whose providers lack a capability it says it needs.
func checkRequired(pc config.Project, pr *pipeline.Project) error {
	for _, c := range pc.Workflow.Requires {
		var from []core.Provider
		switch kind, _, _ := strings.Cut(string(c), "."); kind {
		case "tracker":
			from = append(from, pr.Tracker)
		case "scm":
			from = append(from, pr.SCM)
		case "agent":
			from = append(from, pr.Planner.Agent, pr.Implementer.Agent)
		case "runtime":
			from = append(from, pr.Planner.Runtime, pr.Implementer.Runtime)
		case "review":
			if pr.Review != nil {
				from = append(from, pr.Review)
			}
		}
		if len(from) == 0 {
			return core.Errorf(core.KindInvalid, "app.requires",
				"project %s requires %s, and has no provider that could have it", pc.ID, c)
		}
		for _, p := range from {
			if err := core.Negotiate(p, c); err != nil {
				return core.Errorf(core.KindInvalid, "app.requires", "project %s: %s", pc.ID,
					core.UserMessage(err))
			}
		}
	}
	return nil
}
