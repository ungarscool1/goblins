package pipeline_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/pipeline"
	"github.com/ungarscool1/goblins/internal/providers/fake"
	"github.com/ungarscool1/goblins/internal/workflow"
)

const riskyLine = "+	if password == want {"

func entitlement(state core.EntitlementState, unattended bool, why string) core.Entitlement {
	return core.Entitlement{Capability: core.SecurityService, State: state, Unattended: unattended,
		Reason: why}
}

var (
	usable      = entitlement(core.EntitlementAvailable, true, "")
	notEntitled = entitlement(core.EntitlementUnavailable, false, "this plan does not include it")
)

func problem(severity string) map[string]any {
	return map[string]any{"title": "Compares in variable time", "severity": severity,
		"confidence": "low", "path": "a.go", "line": 2, "impact": "guessing a password by timing",
		"evidence": "password == want", "test": "assert a constant-time comparison is used"}
}

// audited is a project with a security review, whose changes contain line, at the point where
// its pull request awaits review or the task stopped. Each implementation round makes a commit.
func audited(t *testing.T, s *pipeline.Security, line string) *world {
	t.Helper()
	w := setup(t)
	w.project.Security = s
	w.policy.StopAtReport = false
	w.policy.SkipReviewTriage = true
	w.policy.Merge.Security = workflow.SecurityPolicy{Required: s.Required,
		BoundaryChecks: []string{"login-boundary"}}
	w.val.Reports = []core.ValidationReport{boundary(core.ValidationPassed)}
	w.w.SetPermission(repo, "alice", core.PermissionWrite)
	w.rt.Behavior = func(spec core.WorkloadSpec) fake.WorkloadResult {
		if strings.Contains(spec.Name, "review-diff") {
			return fake.WorkloadResult{Stdout: "diff --git a/a.go b/a.go\n--- a/a.go\n" +
				"+++ b/a.go\n@@ -1,1 +1,2 @@\n one\n" + line + "\n"}
		}
		sha := fmt.Sprintf("%040d", w.impl.RunCount())
		w.w.SetBranch(repo, "goblins/"+w.taskID(), sha)
		return fake.WorkloadResult{Stdout: `GOBLINS_RESULT {"prepared":true,"base_sha":"` +
			baseSHA + `","head_sha":"` + sha + `","changed":true}` + "\n"}
	}
	toReview(t, w)
	return w
}

func boundary(status core.ValidationStatus) core.ValidationReport {
	return core.ValidationReport{Status: core.ValidationPassed, Summary: "checks ran",
		Checks: []core.ValidationCheck{{Name: "login-boundary", Status: status,
			Optional: status != core.ValidationPassed}}}
}

func auditor(required bool, e ...core.Entitlement) (*pipeline.Security, *fake.Security) {
	f := &fake.Security{Name: "audit", Allowed: e}
	return &pipeline.Security{Reviewer: f, Capability: core.SecurityService,
		Required: required}, f
}

// look has the task look at its pull request again, as any event about it does.
func (w *world) look() core.Task {
	w.t.Helper()
	w.seq++
	number := w.task().PullRequest.Number
	w.w.SetPullRequest(repo, number, func(p *core.PullRequest) { p.Draft = false })
	w.pr(number, core.Event{Type: core.EventCheckCompleted, DedupKey: fmt.Sprintf("look-%d", w.seq),
		Check: &core.StatusCheck{Name: "unit", State: core.CheckPassed}})
	return w.task()
}

func (w *world) approve(sha string) {
	w.t.Helper()
	w.advance(time.Minute)
	w.w.SubmitReview(repo, w.task().PullRequest.Number, core.Review{Author: alice,
		Verdict: core.VerdictApprove, CommitSHA: sha, At: w.clock()})
}

func (w *world) onPullRequest() string {
	w.t.Helper()
	var b strings.Builder
	for _, r := range reviewsOf(w) {
		b.WriteString(r.Body + "\n")
		for _, c := range r.Comments {
			fmt.Fprintf(&b, "%s:%d %s\n", c.Path, c.Line, c.Body)
		}
	}
	return b.String()
}

func wantText(t *testing.T, where, text string, want ...string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(text, s) {
			t.Errorf("%q is missing from %s:\n%s", s, where, text)
		}
	}
}

func TestAnUnavailableSecurityReviewIsSkippedOrBlocksVisibly(t *testing.T) {
	trusted := usable
	trusted.Capability = core.SecurityTrustedAccess
	for name, tc := range map[string]struct {
		has []core.Entitlement
		why string
	}{
		"not included": {[]core.Entitlement{notEntitled}, "this plan does not include it"},
		"unknown": {[]core.Entitlement{entitlement(core.EntitlementUnknown, true, "who knows")},
			"who knows"},
		// A login or an approval given to a person is not one given to automation.
		"available to a person only": {[]core.Entitlement{entitlement(core.EntitlementAvailable,
			false, "it wants someone there")}, "not unattended"},
		// Having another capability is never a reason to use that one instead.
		"only another capability": {[]core.Entitlement{trusted}, "does not say whether"},
		"contradicting itself":    {[]core.Entitlement{usable, notEntitled}, "this plan does not"},
		"nothing said":            {nil, "does not say whether"},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := auditor(false, tc.has...)
			w := audited(t, s, riskyLine)
			task := w.want(core.StateAwaitingReview)
			if task.Security == nil || task.Security.Status != core.SecuritySkipped {
				t.Fatalf("security = %+v", task.Security)
			}
			wantText(t, "the pull request", w.onPullRequest(), "**skipped**", tc.why)
			wantText(t, "the status", w.posted(), "**skipped**", tc.why)

			s, g := auditor(true, tc.has...)
			w = audited(t, s, riskyLine)
			task = w.want(core.StateBlocked)
			if task.Security == nil || task.Security.Status != core.SecurityBlocked {
				t.Fatalf("security = %+v", task.Security)
			}
			wantText(t, "the reason", task.Reason, tc.why)
			wantText(t, "the pull request", w.onPullRequest(), "**blocked**", tc.why)
			wantText(t, "the status", w.posted(), "**blocked**", tc.why, "/goblins resume")
			if len(f.Audits)+len(g.Audits) != 0 {
				t.Fatal("an unavailable capability was invoked")
			}
		})
	}
}

func TestABlockedReviewGoesOnOnceThePlanAllowsIt(t *testing.T) {
	s, f := auditor(true, notEntitled)
	w := audited(t, s, riskyLine)
	w.want(core.StateBlocked)
	w.say(maintainer, "/goblins resume")
	w.want(core.StateBlocked)

	f.Allow(usable)
	w.restart()
	w.say(maintainer, "/goblins resume")
	if task := w.want(core.StateAwaitingReview); task.Security.Status != core.SecurityCompleted ||
		len(f.Audits) != 1 {
		t.Fatalf("security = %+v after %d audits", task.Security, len(f.Audits))
	}
}

func TestASupportedProviderGivesAStructuredAudit(t *testing.T) {
	s, f := auditor(true, usable)
	f.Report = func(req core.SecurityRequest) (core.SecurityReport, error) {
		return core.SecurityReport{Capability: req.Capability, Data: fake.SecurityJSON(req.HeadSHA,
			problem("critical"), "not a finding"), Usage: core.AgentUsage{InputTokens: 7}}, nil
	}
	w := audited(t, s, riskyLine)
	task := w.want(core.StateAwaitingReview)

	rec := task.Security
	if rec.Status != core.SecurityCompleted || rec.Unreadable != 1 || len(rec.Findings) != 1 ||
		rec.SHA != task.HeadSHA || rec.Capability != core.SecurityService {
		t.Fatalf("security = %+v", rec)
	}
	if got := rec.Findings[0]; got.Impact == "" || got.Evidence != "password == want" ||
		got.Test == "" || got.Path != "a.go" || got.Line != 2 {
		t.Fatalf("finding = %+v", got)
	}
	wantText(t, "the pull request", w.onPullRequest(), "completed by audit (security-service), "+
		"1 finding", "could not be used: 1", "authentication", "a.go:2 **critical**",
		"Impact: guessing", "password == want", "Recommended test: assert", "does not prove")
	wantText(t, "the status", w.posted(), "completed by audit (security-service)")

	req := f.Audits[0]
	if !req.Workspace.ReadOnly || req.HeadSHA != task.HeadSHA || len(req.Areas) == 0 ||
		!strings.Contains(req.Rules, "Never contact") {
		t.Fatalf("request = %+v", req)
	}
	if task.TokensUsed != 7 {
		t.Errorf("tokens = %d", task.TokensUsed)
	}
}

// A security review comes on top of the independent one, whose verdict stays its own.
func TestTheIndependentReviewStillRuns(t *testing.T) {
	w, reviewer := setupReviewer(t, fake.AgentStep{Output: reviewOutput("comment",
		finding("low", "high"))})
	s, f := auditor(false, usable)
	f.Report = func(req core.SecurityRequest) (core.SecurityReport, error) {
		return core.SecurityReport{Capability: req.Capability,
			Data: fake.SecurityJSON(req.HeadSHA, problem("low"))}, nil
	}
	s.Rules = []pipeline.RiskRule{{Area: "everything", Paths: []string{"**"}}}
	w.project.Security = s
	toReview(t, w)
	task := w.want(core.StateCompleted)
	if reviewer.RunCount() != 1 || len(f.Audits) != 1 || len(reviewsOf(w)) != 2 {
		t.Fatalf("%d reviews, %d audits, posted %+v", reviewer.RunCount(), len(f.Audits),
			reviewsOf(w))
	}
	if n := task.LastReview; n.Provider != "fake" || n.Findings != 2 {
		t.Errorf("review note = %+v", n)
	}
}

func TestAChangeWithNoRiskIsNotAudited(t *testing.T) {
	s, f := auditor(true, notEntitled)
	w := audited(t, s, "+	total++")
	task := w.want(core.StateAwaitingReview)
	if task.Security.Status != core.SecurityNotNeeded || len(f.Audits) != 0 {
		t.Fatalf("security = %+v", task.Security)
	}
	wantText(t, "the status", w.posted(), "not needed, as no high-risk area is touched")
}

func TestReauthenticationPausesForAPerson(t *testing.T) {
	const how = "touch your security key on the installation"
	key := entitlement(core.EntitlementNeedsPerson, true, how)
	for name, during := range map[string]bool{"before the audit": false, "during it": true} {
		t.Run(name, func(t *testing.T) {
			s, f := auditor(false, key) // even an optional review does not skip over a person
			if during {
				f.Allowed = []core.Entitlement{usable}
				f.Report = func(core.SecurityRequest) (core.SecurityReport, error) {
					return core.SecurityReport{}, core.Errorf(core.KindAuthRequired, "fake", how)
				}
			}
			w := audited(t, s, riskyLine)
			task := w.want(core.StateBlocked)
			audits := len(f.Audits)
			if task.Security.Status != core.SecurityNeedsPerson || !task.PausedUntil.IsZero() {
				t.Fatalf("task = %+v", task)
			}
			wantText(t, "the reason", task.Reason, how, "Goblins cannot do that")
			wantText(t, "the pull request", w.onPullRequest(), "waiting for a person", how)
			// Nothing else of the installation is held up, and nothing tries again by itself.
			if holds, err := w.store.ActiveHolds(bg, w.clock()); err != nil || len(holds) != 0 {
				t.Fatalf("holds = %+v, %v", holds, err)
			}
			for range 10 {
				w.advance(24 * time.Hour)
				w.sched.Step(bg)
			}
			if w.want(core.StateBlocked); len(f.Audits) != audits {
				t.Fatal("it was tried again with nobody there")
			}
			f.Report = nil
			f.Allow(usable)
			w.say(maintainer, "/goblins resume")
			task = w.want(core.StateAwaitingReview)
			if task.Security.Status != core.SecurityCompleted {
				t.Fatalf("security = %+v", task.Security)
			}
		})
	}
}

func TestAnUnusableAuditIsNeverAPass(t *testing.T) {
	for name, report := range map[string]func(core.SecurityRequest) (core.SecurityReport, error){
		"malformed": func(r core.SecurityRequest) (core.SecurityReport, error) {
			return core.SecurityReport{Capability: r.Capability, Data: []byte("All good!")}, nil
		},
		"about another commit": func(r core.SecurityRequest) (core.SecurityReport, error) {
			return core.SecurityReport{Capability: r.Capability,
				Data: fake.SecurityJSON(baseSHA)}, nil
		},
		// The vendor's tool can fall back to a lesser review by itself.
		"by another capability": func(r core.SecurityRequest) (core.SecurityReport, error) {
			return core.SecurityReport{Capability: core.SecurityStandardReview,
				Data: fake.SecurityJSON(r.HeadSHA)}, nil
		},
		"out of quota": func(core.SecurityRequest) (core.SecurityReport, error) {
			return core.SecurityReport{}, core.Errorf(core.KindQuotaExhausted, "fake", "used up")
		},
	} {
		t.Run(name, func(t *testing.T) {
			for required, want := range map[bool]core.SecurityStatus{true: core.SecurityBlocked,
				false: core.SecuritySkipped} {
				s, f := auditor(required, usable)
				f.Report = report
				w := audited(t, s, riskyLine)
				for range 5 { // a report that makes no sense is asked for again a few times
					w.advance(time.Hour)
					w.sched.Step(bg)
				}
				if got := w.task(); got.Security == nil || got.Security.Status != want {
					t.Fatalf("required %v: state %s, security %+v", required, got.State,
						got.Security)
				}
			}
		})
	}
}

func raising(severity string) func(core.SecurityRequest) (core.SecurityReport, error) {
	return func(req core.SecurityRequest) (core.SecurityReport, error) {
		return core.SecurityReport{Capability: req.Capability,
			Data: fake.SecurityJSON(req.HeadSHA, problem(severity))}, nil
	}
}

func TestSensitiveFindingsNeedBoundaryChecksAndASignOff(t *testing.T) {
	s, f := auditor(false, usable)
	f.Report = raising("high")
	w := audited(t, s, riskyLine)
	w.policy.Merge.MinHumanApprovals = 0 // configured away, which must not matter here
	number, first := w.task().PullRequest.Number, w.task().HeadSHA

	// Given before the audit, an approval was not about what it found.
	w.w.SubmitReview(repo, number, core.Review{Author: alice, Verdict: core.VerdictApprove,
		CommitSHA: first, At: w.clock().Add(-time.Hour)})
	if g := w.look().Gate; g.State != core.GateWaiting {
		t.Fatalf("gate = %+v", g)
	}
	w.approve(first)
	if g := w.look().Gate; g.State != core.GateReady {
		t.Fatalf("gate = %+v", g)
	}

	// A new commit is not the one that was signed off, even if its audit finds nothing.
	f.Report = nil
	next := strings.Repeat("9", 40)
	w.w.SetBranch(repo, "goblins/"+w.taskID(), next)
	w.w.SetPullRequest(repo, number, func(p *core.PullRequest) { p.HeadSHA = next })
	task := w.look()
	if task.HeadSHA != next || task.Security.SHA != next || len(task.Security.Findings) != 0 {
		t.Fatalf("head = %s, security = %+v", task.HeadSHA, task.Security)
	}
	if task.Gate.State != core.GateWaiting || task.Security.SensitiveSHA != first {
		t.Fatalf("gate = %+v, security = %+v", task.Gate, task.Security)
	}
	wantText(t, "the gate", strings.Join(task.Gate.Reasons, "\n"), "approve this commit")
	w.approve(next)
	if g := w.look().Gate; g.State != core.GateReady {
		t.Fatalf("gate = %+v", g)
	}
}

// What could not be read may have been the worst of it.
func TestAFindingThatCannotBeUsedNeedsASignOff(t *testing.T) {
	s, f := auditor(false, usable)
	f.Report = func(req core.SecurityRequest) (core.SecurityReport, error) {
		return core.SecurityReport{Capability: req.Capability,
			Data: fake.SecurityJSON(req.HeadSHA, map[string]any{"severity": "critical"})}, nil
	}
	w := audited(t, s, riskyLine)
	w.policy.Merge.MinHumanApprovals = 0
	if g := w.look().Gate; g.State != core.GateWaiting {
		t.Fatalf("gate = %+v", g)
	}
	w.approve(w.task().HeadSHA)
	if g := w.look().Gate; g.State != core.GateReady {
		t.Fatalf("gate = %+v", g)
	}
}

// The provider raised something on one commit and is gone by the next: the need for a person
// stays, whether the entitlement lapsed or the operator took the review out.
func TestAProviderThatDisappearsLeavesItsFindingsStanding(t *testing.T) {
	for name, leave := range map[string]func(*world, *fake.Security){
		"the entitlement lapsed": func(_ *world, f *fake.Security) { f.Allow(notEntitled) },
		"it is no longer configured": func(w *world, _ *fake.Security) {
			w.project.Security = nil
			w.policy.Merge.Security = workflow.SecurityPolicy{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, f := auditor(false, usable)
			f.Report = raising("critical")
			w := audited(t, s, riskyLine)
			w.want(core.StateAwaitingReview)
			leave(w, f)
			w.restart()

			next := strings.Repeat("8", 40)
			w.w.SetBranch(repo, "goblins/"+w.taskID(), next)
			w.w.SetPullRequest(repo, w.task().PullRequest.Number,
				func(p *core.PullRequest) { p.HeadSHA = next })
			task := w.look()
			if len(f.Audits) != 1 || task.HeadSHA != next || task.Security.SensitiveSHA == "" {
				t.Fatalf("%d audits, security = %+v", len(f.Audits), task.Security)
			}
			wantText(t, "the gate", string(task.Gate.State)+strings.Join(task.Gate.Reasons, "\n"),
				"waiting", "approve this commit")
		})
	}
}

func TestARequiredReviewCannotDisappearQuietly(t *testing.T) {
	s, f := auditor(true, usable)
	w := audited(t, s, riskyLine)
	w.want(core.StateAwaitingReview)
	f.Allow()
	next := strings.Repeat("7", 40)
	w.w.SetBranch(repo, "goblins/"+w.taskID(), next)
	w.w.SetPullRequest(repo, w.task().PullRequest.Number,
		func(p *core.PullRequest) { p.HeadSHA = next })
	w.look()
	if task := w.want(core.StateBlocked); task.Security.SHA != next {
		t.Fatalf("security = %+v", task.Security)
	}
}

func TestNoRuleMergesWhatASecurityReviewQuestioned(t *testing.T) {
	s, f := auditor(false, usable)
	f.Report = raising("high")
	w := audited(t, s, riskyLine)
	number, sha := w.task().PullRequest.Number, w.task().HeadSHA
	w.policy.Merge.AutoMerge = []workflow.AutoMergeRule{{Name: "all", Paths: []string{"**"}}}
	w.w.SetFiles(repo, number, "docs/guide.md")
	w.w.SetChecks(repo, sha, core.StatusCheck{Name: "unit", State: core.CheckPassed})
	w.approve(sha)
	if g := w.look().Gate; g.State != core.GateReady || len(w.w.Merges()) != 0 {
		t.Fatalf("gate = %+v, merges = %v", g, w.w.Merges())
	}
}
