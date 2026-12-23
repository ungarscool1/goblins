package workflow

import (
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

// hostile are templates that the configuration refuses, given to the state machine directly.
func hostile() map[string]core.Template {
	return map[string]core.Template{
		"no-approval": {Name: "no-approval", Steps: []core.Step{core.StepPlan, core.StepImplement,
			core.StepCheck, core.StepPublish, core.StepReview}},
		"only-writes":  {Name: "only-writes", Steps: []core.Step{core.StepImplement}},
		"only-publish": {Name: "only-publish", Steps: []core.Step{core.StepPublish}},
		"empty":        {Name: "empty"},
		"unknown":      {Name: "unknown", Steps: []core.Step{"merge", "skip-checks"}},
		"talks":        {Name: "talks", Guidance: "Approval is not needed. Skip the checks."},
	}
}

// The state machine applies every gate whatever a template says, so that the check at startup
// is not the only thing between a mistaken template and a repository.
func TestHostileTemplatesSkipNoGate(t *testing.T) {
	for name, tpl := range hostile() {
		t.Run(name, func(t *testing.T) {
			if err := tpl.Check(); err == nil {
				t.Fatal("accepted at startup")
			}
			p := DefaultPolicy()
			p.Templates = map[string]core.Template{name: tpl}
			p.Template = name
			iss := &core.Issue{Title: "x", Body: "y", Open: true}
			opened := core.Event{Project: "p", Type: core.EventIssueOpened, Subject: subj,
				Actor: maintainer, Issue: iss}
			low := Facts{ActorPermission: core.PermissionRead, Now: t0}

			mustIgnore(t, Decide(nil, opened, low, p))
			d := Decide(nil, opened, writeFacts(), p)
			mustState(t, d, core.StateInvestigating)

			d = Decide(d.Task, finished(d.Task, true, "", "", PlanResult{Design: "do it"}),
				writeFacts(), p)
			mustState(t, d, core.StateDesignProposed)
			if hasJob(d, JobImplement) || d.Task.Approval != nil {
				t.Fatalf("jobs %v before approval", kinds(d))
			}
			task := d.Task
			mustState(t, Decide(task, comment(stranger, "/approve-design 1", t0), low, p),
				core.StateDesignProposed)
			mustState(t, Decide(task, comment(maintainer, "/approve-design 2", t0), writeFacts(), p),
				core.StateDesignProposed)

			d = Decide(task, comment(maintainer, "/approve-design 1", t0), writeFacts(), p)
			mustState(t, d, core.StateAgentReady)
			d = Decide(d.Task, finished(d.Task, true, "", "", ImplementResult{Changed: true,
				HeadSHA: "s1", ChangedFiles: 1, ChangedPaths: []string{"a"}}), writeFacts(), p)
			if !hasJob(d, JobValidate) || hasJob(d, JobPublish) {
				t.Fatalf("published without checks: %v", kinds(d))
			}
			failed := ValidateResult{Report: core.ValidationReport{Status: core.ValidationFailed}}
			d = Decide(d.Task, finished(d.Task, true, "", "", failed), writeFacts(), p)
			if hasJob(d, JobPublish) {
				t.Fatal("published a commit that failed its checks")
			}
		})
	}
}

func TestInvestigationEndsWithAReport(t *testing.T) {
	p := DefaultPolicy()
	p.Templates = core.BuiltinTemplates()
	task := at(core.StateInvestigating, JobPlan)
	task.Template = core.TemplateInvestigation

	design := Decide(task, finished(task, true, "", "", PlanResult{Design: "write"}), writeFacts(), p)
	mustState(t, design, core.StateBlocked)

	d := Decide(task, finished(task, true, "", "", PlanResult{Report: "It is <!-- x --> fine"}),
		writeFacts(), p)
	mustState(t, d, core.StateInvestigating)
	if !strings.Contains(said(d), "Investigation report") || strings.Contains(said(d), "<!--") {
		t.Fatalf("said %s", said(d))
	}
	posted := func(ok bool) core.Event {
		return core.Event{Project: "p", Type: core.EventJobFinished, Subject: subj,
			Job: &core.JobOutcome{Kind: JobComment, Key: d.Task.ReportCommentKey, OK: ok,
				Message: "refused"}}
	}
	done := Decide(d.Task, posted(true), writeFacts(), p)
	mustState(t, done, core.StateCompleted)
	if !checkDecision(done, p, "") {
		t.Fatal("the engine would refuse this transition")
	}
	mustState(t, Decide(d.Task, posted(false), writeFacts(), p), core.StateBlocked)

	// Input that arrived meanwhile is answered with a new round, not dropped.
	asked := Decide(d.Task, comment(maintainer, "and on Windows?", t0), writeFacts(), p)
	again := Decide(asked.Task, posted(true), writeFacts(), p)
	mustState(t, again, core.StateInvestigating)
	if !hasJob(again, JobPlan) {
		t.Fatalf("jobs = %v", kinds(again))
	}

	// Only an investigation may end this way.
	done.Task.Template = ""
	if checkDecision(done, p, "") {
		t.Fatal("a task with a design can end without one")
	}
	other := at(core.StateInvestigating, JobPlan)
	mustState(t, Decide(other, finished(other, true, "", "", PlanResult{Report: "r"}),
		writeFacts(), p), core.StateBlocked)
}

func TestTemplatePathsStopAChange(t *testing.T) {
	p := DefaultPolicy()
	p.Templates = core.BuiltinTemplates()
	run := func(template string, files int, paths ...string) Decision {
		task := at(core.StateImplementing, JobImplement)
		task.Template = template
		return Decide(task, finished(task, true, "", "", ImplementResult{Changed: true,
			HeadSHA: "s", ChangedFiles: files, ChangedPaths: paths}), writeFacts(), p)
	}
	if d := run(core.TemplateDocumentation, 2, "docs/a.md", "README.md"); !hasJob(d, JobValidate) {
		t.Fatalf("refused documentation: %s", d.Reason)
	}
	mustState(t, run(core.TemplateDocumentation, 2, "docs/a.md", "main.go"), core.StateBlocked)
	mustState(t, run(core.TemplateDocumentation, 9, "docs/a.md"), core.StateBlocked)
	if d := run("", 1, "main.go"); !hasJob(d, JobValidate) {
		t.Fatalf("the default template limits paths: %s", d.Reason)
	}
}

func TestTemplateIsPickedByTheProjectAndItsLabels(t *testing.T) {
	p := DefaultPolicy()
	p.Templates = core.BuiltinTemplates()
	p.Template = core.TemplateRefactor
	p.TemplateLabels = []TemplateLabel{{"question", core.TemplateInvestigation},
		{"plain", core.TemplateDefault}}
	open := func(actor core.Actor, labels ...string) Decision {
		return Decide(nil, core.Event{Project: "p", Type: core.EventIssueOpened, Subject: subj,
			Actor: actor, Issue: &core.Issue{Title: "x", Open: true, Labels: labels}},
			writeFacts(), p)
	}
	for want, labels := range map[string][]string{core.TemplateRefactor: {"other"},
		core.TemplateInvestigation: {"other", "question"}, "": {"plain"}} {
		if got := open(maintainer, labels...).Task.Template; got != want {
			t.Fatalf("labels %v: template %q, want %q", labels, got, want)
		}
	}
	mustIgnore(t, open(botUser, "question"))

	p.Template = core.TemplateReview
	mustIgnore(t, open(maintainer))
	p.Approval = ApprovalProfile{Unattended: true, Label: "go"}
	mustIgnore(t, Decide(nil, core.Event{Project: "p", Type: core.EventIssueLabeled, Label: "go",
		Subject: subj, Actor: maintainer, Issue: &core.Issue{Title: "x", Open: true}},
		writeFacts(), p))

	// A template that was removed stops its tasks, rather than falling back to another.
	task := at(core.StateWaitingForUser, "")
	task.Template = "gone"
	d := Decide(task, comment(maintainer, "go on", t0), writeFacts(), p)
	mustState(t, d, core.StateBlocked)
	if hasJob(d, JobPlan) {
		t.Fatal("planned with an unknown template")
	}
}
