package pipeline_test

import (
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/fake"
)

func TestInvestigationReportsAndWritesNothing(t *testing.T) {
	w := setup(t)
	w.policy.Templates = core.BuiltinTemplates()
	w.policy.Template, w.project.Templates = core.TemplateInvestigation, w.policy.Templates
	w.agent.Script(fake.AgentStep{Output: questionsJSON("Which version?")}, fake.AgentStep{
		Output: "```goblins-plan\n" + `{"report":{"summary":"It leaks","findings":"f",` +
			`"evidence":"main.go:3","recommendations":"close it"}}` + "\n```"})
	w.open()
	w.want(core.StateWaitingForUser)
	w.say(maintainer, "version 2")
	w.restart()
	w.sched.Step(bg)
	task := w.want(core.StateCompleted)
	if !strings.Contains(w.posted(), "It leaks") || strings.Contains(w.posted(), "/approve-design") {
		t.Fatalf("posted:\n%s", w.posted())
	}
	req := w.agent.Requests[0]
	if !strings.Contains(req.SystemPrompt, "investigation stage") || req.Policy.WriteFiles ||
		!req.Workspace.ReadOnly {
		t.Fatalf("request = %+v", req)
	}
	if len(w.impl.Requests) != 0 || task.HeadSHA != "" || task.PullRequest != nil {
		t.Fatalf("an investigation changed something: %+v", task)
	}
}

func TestTemplateGuidanceReachesAgentsAsTheOperatorsWords(t *testing.T) {
	w := setup(t)
	w.policy.Templates = map[string]core.Template{"careful": {Name: "careful",
		Steps:    core.BuiltinTemplates()[core.TemplateDefault].Steps,
		Guidance: "Touch as little as you can."}}
	w.policy.Template, w.project.Templates = "careful", w.policy.Templates
	w.agent.Script(fake.AgentStep{Output: designJSON("x")})
	w.impl.Script(fake.AgentStep{Output: "done"})
	w.open()
	w.say(maintainer, "/approve-design 1")
	for _, a := range []*fake.Agent{w.agent, w.impl} {
		if len(a.Requests) == 0 || !strings.Contains(a.Requests[0].Prompt,
			"Instructions from the operator for this kind of work:\nTouch as little") {
			t.Fatalf("requests = %+v", a.Requests)
		}
	}
}
