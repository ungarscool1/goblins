package pipeline

import (
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

func TestParsePlanResultFollowsTheTemplate(t *testing.T) {
	builtin := core.BuiltinTemplates()
	writes, reports := builtin[core.TemplateDefault], builtin[core.TemplateInvestigation]
	fence := func(s string) string { return "```goblins-plan\n" + s + "\n```" }
	report := fence(`{"report":{"summary":"s","findings":"f","evidence":"e","recommendations":"r"}}`)
	design := fence(`{"design":{"scope":"s","architecture":"a","alternatives":"b",` +
		`"constraints":"c","implementation_plan":"d","tests":"e","security":"f",` +
		`"out_of_scope":"g","areas":["Internal/API/","internal/api","../out","docs/*.md"]}}`)

	res, err := parsePlanResult(reports, report)
	if err != nil || !strings.HasPrefix(res.Report, "### Summary\n\ns") || res.Design != "" {
		t.Fatalf("report = %+v, %v", res, err)
	}
	res, err = parsePlanResult(writes, design)
	if err != nil || strings.Join(res.Areas, " ") != "docs internal/api" {
		t.Fatalf("areas = %v, %v", res.Areas, err)
	}
	if !strings.Contains(res.Design, "### Areas\n\n- `docs`\n- `internal/api`") {
		t.Fatalf("whoever approves does not see the areas:\n%s", res.Design)
	}
	for name, c := range map[string]struct {
		tpl core.Template
		out string
	}{
		"a design from an investigation": {reports, design},
		"a report instead of a design":   {writes, report},
		"nothing":                        {reports, "done"},
		"an empty section": {reports, fence(`{"report":{"summary":"s","findings":"",` +
			`"evidence":"e","recommendations":"r"}}`)},
		"both": {reports, fence(`{"questions":["q"],"report":{"summary":"s"}}`)},
	} {
		if res, err := parsePlanResult(c.tpl, c.out); err == nil {
			t.Fatalf("%s: accepted %+v", name, res)
		}
	}
	if res, err := parsePlanResult(reports, fence(`{"questions":["Which?"]}`)); err != nil ||
		len(res.Questions) != 1 {
		t.Fatalf("questions = %+v, %v", res, err)
	}
}

func TestAreasThatDoNotFitCoverEverything(t *testing.T) {
	var many []string
	for _, r := range "abcdefghijkl" {
		many = append(many, strings.Repeat(string(r), 300))
	}
	if got := (designDoc{Areas: many}).areas(); len(got) != 1 || got[0] != core.WholeRepository {
		t.Fatalf("areas = %d", len(got))
	}
}
