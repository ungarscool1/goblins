package workflow

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

var auditedAt = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

// sensitiveInput is a commit with a sensitive finding that has everything it needs to be ready.
func sensitiveInput() GateInput {
	in := gateInput()
	in.Policy.Security = SecurityPolicy{BoundaryChecks: []string{"authz"}}
	in.Task.ValidatedReport = &core.ValidationReport{Status: core.ValidationPassed,
		Checks: []core.ValidationCheck{{Name: "authz", Status: core.ValidationPassed}}}
	in.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecurityCompleted,
		SensitiveSHA: head, At: auditedAt}
	in.Result.Reviews[0].At = auditedAt.Add(time.Minute)
	return in
}

func TestSecurityGate(t *testing.T) {
	const signOff, boundary = "approve this commit", "boundary check authz has not passed"
	for name, tc := range map[string]struct {
		change func(*GateInput)
		reason string // empty when the commit is ready
	}{
		"checked and signed off": {func(*GateInput) {}, ""},
		"no approval":            {func(i *GateInput) { i.Result.Reviews = nil }, signOff},
		"no approval, with none required": {func(i *GateInput) {
			i.Result.Reviews, i.Policy.MinHumanApprovals = nil, 0
		}, signOff},
		"approved before the audit ended": {func(i *GateInput) {
			i.Result.Reviews[0].At = auditedAt.Add(-time.Second)
		}, signOff},
		"approved at an unknown time": {func(i *GateInput) {
			i.Result.Reviews[0].At = time.Time{}
		}, signOff},
		"approved on another commit": {func(i *GateInput) {
			i.Result.Reviews[0].CommitSHA = "old"
		}, signOff},
		"approved by automation": {func(i *GateInput) {
			i.Result.Reviews[0].Author = robot
		}, signOff},
		"approved by the author": {func(i *GateInput) {
			i.Result.PullRequest.Author = alice
		}, signOff},
		"approved without access": {func(i *GateInput) {
			i.Result.Reviews[0].Permission = core.PermissionRead
		}, signOff},
		"an approval that was dismissed": {func(i *GateInput) {
			i.Result.Reviews[0].Dismissed = true
		}, signOff},
		"approved by someone not listed": {func(i *GateInput) {
			i.Policy.Approvers, i.Policy.MinHumanApprovals = []string{"bob"}, 0
		}, signOff},
		"the boundary check failed": {func(i *GateInput) {
			i.Task.ValidatedReport.Checks[0].Status = core.ValidationFailed
		}, boundary},
		"it is optional": {func(i *GateInput) {
			i.Task.ValidatedReport.Checks[0].Optional = true
		}, boundary},
		"it did not run": {func(i *GateInput) { i.Task.ValidatedReport.Checks = nil }, boundary},
		"it ran twice and failed once": {func(i *GateInput) {
			i.Task.ValidatedReport.Checks = append(i.Task.ValidatedReport.Checks,
				core.ValidationCheck{Name: "authz", Status: core.ValidationFailed})
		}, boundary},
		"nothing was validated": {func(i *GateInput) {
			i.Task.ValidatedSHA, i.Task.ValidatedReport = "", nil
		}, boundary},
		"an earlier commit was validated": {func(i *GateInput) {
			i.Task.ValidatedSHA = "old"
		}, boundary},
		"no boundary check is named": {func(i *GateInput) {
			i.Policy.Security.BoundaryChecks = nil
		}, "no boundary check is configured"},
		"raised on an earlier commit": {func(i *GateInput) {
			i.Task.Security.SensitiveSHA, i.Result.Reviews = "old", nil
		}, signOff},
		"nothing sensitive": {func(i *GateInput) {
			i.Task.Security.SensitiveSHA, i.Policy.Security.BoundaryChecks = "", nil
		}, ""},
		"only part of the commit was audited": {func(i *GateInput) {
			i.Task.Security.SensitiveSHA, i.Task.Security.Partial = "", true
			i.Result.Reviews[0].At = auditedAt.Add(-time.Second)
		}, signOff},
		"part of an earlier commit was not audited": {func(i *GateInput) {
			i.Task.Security.SensitiveSHA, i.Task.Security.Partial = "", true
			i.Task.Security.SHA = "old"
			i.Result.Reviews[0].At = time.Time{}
		}, ""},
		"an optional audit was skipped": {func(i *GateInput) {
			i.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecuritySkipped}
		}, ""},
		"a required audit was skipped": {func(i *GateInput) {
			i.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecuritySkipped}
			i.Policy.Security.Required = true
		}, "required security review"},
		"a required audit is of an earlier commit": {func(i *GateInput) {
			i.Task.Security = &core.SecurityRecord{SHA: "old", Status: core.SecurityCompleted}
			i.Policy.Security.Required = true
		}, "required security review"},
		"a required audit never happened": {func(i *GateInput) {
			i.Task.Security, i.Policy.Security.Required = nil, true
		}, "required security review"},
		"a required audit was not needed": {func(i *GateInput) {
			i.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecurityNotNeeded}
			i.Policy.Security.Required = true
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			in := sensitiveInput()
			tc.change(&in)
			g := EvaluateGate(in)
			want := core.GateWaiting
			if tc.reason == "" {
				want = core.GateReady
			}
			if g.State != want || !strings.Contains(strings.Join(g.Reasons, "\n"), tc.reason) {
				t.Fatalf("gate = %+v, want %s because %q", g, want, tc.reason)
			}
		})
	}
}

func TestSecurityKeepsARuleFromMerging(t *testing.T) {
	rule := []AutoMergeRule{{Name: "docs", Paths: []string{"docs/**"}}}
	in := sensitiveInput()
	in.Policy.AutoMerge = rule
	if g := EvaluateGate(in); g.State != core.GateReady {
		t.Fatalf("a signed-off finding was merged by a rule: %+v", g)
	}
	// High-risk lines count even in files that no sensitive path names.
	in.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecurityCompleted,
		Areas: []string{"cryptography"}}
	g := EvaluateGate(in)
	if g.State != core.GateReady || !slices.Contains(g.Categories, "cryptography") {
		t.Fatalf("gate = %+v", g)
	}
	in.Task.Security = &core.SecurityRecord{SHA: head, Status: core.SecurityNotNeeded}
	if g := EvaluateGate(in); g.State != core.GateAutoMerge {
		t.Fatalf("a change without risk no longer merges: %+v", g)
	}
}

func TestSensitiveIsDecidedByTheProject(t *testing.T) {
	finding := func(s core.ReviewSeverity) core.SecurityFinding {
		return core.SecurityFinding{Severity: s, Confidence: core.ConfidenceLow}
	}
	for _, tc := range []struct {
		floor, severity core.ReviewSeverity
		want            bool
	}{
		{"", core.ReviewHigh, true}, {"", core.ReviewMedium, false},
		{core.ReviewLow, core.ReviewLow, true}, {core.ReviewCritical, core.ReviewHigh, false},
	} {
		if got := (SecurityPolicy{MinSeverity: tc.floor}).sensitive(finding(tc.severity)); got !=
			tc.want {
			t.Errorf("floor %q, severity %s: %v", tc.floor, tc.severity, got)
		}
	}
}
