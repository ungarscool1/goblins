package core

import (
	"slices"
	"strings"
)

// Step is one stage a workflow template can select. The set and its order are fixed (ADR 0014).
type Step string

const (
	StepPlan      Step = "plan"
	StepApprove   Step = "approve"
	StepImplement Step = "implement"
	StepCheck     Step = "check"
	StepPublish   Step = "publish"
	StepReview    Step = "review"
)

var allSteps = []Step{StepPlan, StepApprove, StepImplement, StepCheck, StepPublish, StepReview}

// Names of the built-in templates.
const (
	TemplateDefault       = "issue-to-draft"
	TemplateReview        = "pull-request-review"
	TemplateInvestigation = "investigation"
	TemplateRefactor      = "refactor"
	TemplateDocumentation = "documentation"
)

const maxGuidance = 4000

// Template selects the steps of a task. It can only narrow what a task does: the engine applies
// approvals, checks, budgets and permissions without asking it.
type Template struct {
	Name  string
	Steps []Step
	// Guidance is the operator's words to the agents that plan and implement.
	Guidance string
	// AllowedPaths, when set, are the only paths a change may touch.
	AllowedPaths []string
}

// Investigates says that a task ends with a report of what its planner found. Anything unclear
// is not an investigation, and so goes through every gate.
func (t Template) Investigates() bool {
	return slices.Equal(t.Steps, []Step{StepPlan})
}

// ReviewsOnly says that a template is for pull requests, not for tickets.
func (t Template) ReviewsOnly() bool {
	return slices.Equal(t.Steps, []Step{StepReview})
}

// Check refuses a template that selects no known path, or that would write without a gate.
func (t Template) Check() error {
	const op = "template"
	if len(t.Steps) == 0 {
		return Errorf(KindInvalid, op, "template %s has no steps", t.Name)
	}
	for i, s := range t.Steps {
		if !slices.Contains(allSteps, s) {
			return Errorf(KindInvalid, op, "template %s: unknown step %q", t.Name, s)
		}
		if slices.Contains(t.Steps[:i], s) {
			return Errorf(KindInvalid, op, "template %s: step %s is there twice", t.Name, s)
		}
	}
	if len(t.Guidance) > maxGuidance {
		return Errorf(KindInvalid, op, "template %s: guidance is over %d bytes", t.Name, maxGuidance)
	}
	if t.Investigates() || t.ReviewsOnly() {
		if len(t.AllowedPaths) > 0 || (t.ReviewsOnly() && t.Guidance != "") {
			return Errorf(KindInvalid, op, "template %s: allowed_paths need the implement step, "+
				"and guidance the plan step", t.Name)
		}
		return nil
	}
	var missing []string
	for _, s := range allSteps {
		if !slices.Contains(t.Steps, s) {
			missing = append(missing, string(s))
		}
	}
	if len(missing) > 0 {
		return Errorf(KindInvalid, op, "template %s skips required steps: %s. A template is "+
			"every step, plan alone or review alone", t.Name, strings.Join(missing, ", "))
	}
	if !slices.Equal(t.Steps, allSteps) {
		return Errorf(KindInvalid, op, "template %s: the order of steps is fixed", t.Name)
	}
	return nil
}

// BuiltinTemplates returns the templates every installation has, by name.
func BuiltinTemplates() map[string]Template {
	out := map[string]Template{}
	for _, t := range []Template{
		{Name: TemplateDefault, Steps: allSteps},
		{Name: TemplateReview, Steps: []Step{StepReview}},
		{Name: TemplateInvestigation, Steps: []Step{StepPlan}},
		{Name: TemplateRefactor, Steps: allSteps, Guidance: "This is a refactoring. What users " +
			"and callers observe must stay the same: propose and make no change of behavior, " +
			"and say how existing tests show that. If a test has to change, explain why."},
		{Name: TemplateDocumentation, Steps: allSteps, Guidance: "This is documentation work. " +
			"Change documentation files only, and check what they say against the code.",
			AllowedPaths: []string{"docs/**", "**/*.md", "**/*.mdx", "**/*.rst", "**/*.adoc"}},
	} {
		t.Steps = slices.Clone(t.Steps)
		out[t.Name] = t
	}
	return out
}
