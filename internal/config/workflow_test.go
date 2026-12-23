package config

import (
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

// withWorkflow adds top-level settings, and settings of the project.
func withWorkflow(top, project string) string {
	cfg := strings.Replace(valid, "projects:\n", top+"\nprojects:\n", 1)
	return strings.Replace(cfg, "    tracker: t1\n", "    tracker: t1\n    "+project+"\n", 1)
}

func TestTemplatesThatSkipAGateAreRefused(t *testing.T) {
	for name, c := range map[string]struct{ top, project, want string }{
		"no approval": {"templates: {fast: {steps: [plan, implement, check, publish, review]}}",
			"", "skips required steps: approve"},
		"no checks": {"templates: {fast: {steps: [plan, approve, implement, publish, review]}}",
			"", "skips required steps: check"},
		"only writes": {"templates: {fast: {steps: [implement, publish]}}", "",
			"skips required steps: plan, approve, check, review"},
		"approval last": {"templates: {fast: {steps: [plan, implement, check, publish, review, " +
			"approve]}}", "", "order of steps is fixed"},
		"twice":        {"templates: {fast: {steps: [plan, plan]}}", "", "there twice"},
		"unknown step": {"templates: {fast: {steps: [plan, merge]}}", "", `unknown step "merge"`},
		"no steps":     {"templates: {fast: {guidance: hurry}}", "", "has no steps"},
		"a switch":     {"templates: {fast: {steps: [plan], skip_approval: true}}", "", "skip_approval"},
		"replaces a built-in": {"templates: {issue-to-draft: {steps: [plan]}}", "",
			"built-in template"},
		"unknown template": {"", "workflow: {template: nope}", `unknown template "nope"`},
		"label to a review": {"", "workflow: {labels: [{label: a, template: " +
			"pull-request-review}]}", "labels are for tickets"},
		"label twice": {"", "workflow: {labels: [{label: a, template: refactor}, " +
			"{label: a, template: investigation}]}", "different from the others"},
		"overlap": {"", "workflow: {overlap: maybe}", "wait or allow"},
		"depends on itself": {"", "workflow: {depends_on_projects: [demo]}",
			"is not another project"},
		"unknown profile": {"", "profile: nope", `unknown profile "nope"`},
		"profile with a tracker": {"profiles: {go: {tracker: t1}}", "profile: go",
			"field tracker not found"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadBytes([]byte(withWorkflow(c.top, c.project)), noEnv, knownFake)
			if !core.IsKind(err, core.KindInvalid) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestOwnTemplatesAreAddedToTheBuiltIn(t *testing.T) {
	cfg, err := LoadBytes([]byte(withWorkflow("templates: {audit: {steps: [plan], guidance: "+
		"' Look at logs. '}}", "workflow: {template: audit, labels: [{label: docs, template: "+
		"documentation}]}")), noEnv, knownFake)
	if err != nil {
		t.Fatal(err)
	}
	got := cfg.WorkflowTemplates()
	if len(got) != 6 || !got["audit"].Investigates() || got["audit"].Guidance != "Look at logs." {
		t.Fatalf("templates = %+v", got)
	}
	for name, tpl := range got {
		if err := tpl.Check(); err != nil || tpl.Name != name {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func TestProjectOverridesItsProfile(t *testing.T) {
	const profile = `profiles:
  shared:
    policy: {intake_label: go, stop_at_report: true, max_task_tokens: 5, bot_logins: [a, b]}
    workflow: {template: refactor, overlap: allow}
    stages:
      implementer: {agent: a1, runtime: r1, model: small, effort: low, timeout: 1h}
`
	cfg, err := LoadBytes([]byte(strings.Replace(withWorkflow(profile, "profile: shared"),
		"allow_skipped_review: true}", "allow_skipped_review: true, stop_at_report: false, "+
			"bot_logins: [c]}", 1)), noEnv, knownFake)
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Projects[0]
	if p.Policy.IntakeLabel != "go" || p.Policy.MaxTaskTokens != 5 ||
		p.Workflow.Template != "refactor" || p.Stages.Implementer.Timeout == 0 {
		t.Fatalf("profile not applied: %+v", p)
	}
	if p.Policy.StopAtReport || p.Stages.Implementer.Model != "big" ||
		len(p.Policy.BotLogins) != 1 || p.ID != "demo" || p.Repository != "acme/demo" {
		t.Fatalf("the project's own settings lost: %+v", p)
	}
	out, err := cfg.Render()
	if err != nil || !strings.Contains(string(out), "intake_label: go") {
		t.Fatalf("rendered without the profile's settings: %v\n%s", err, out)
	}
}
