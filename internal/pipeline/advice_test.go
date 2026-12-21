package pipeline_test

import (
	"context"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/pipeline"
	"github.com/ungarscool1/goblins/internal/providers/fake"
)

// adviser is a provider whose findings are only added to a review.
type adviser struct {
	res  core.ReviewResult
	err  error
	reqs []core.ReviewRequest
}

func (a *adviser) Info() core.ProviderInfo {
	return core.ProviderInfo{Kind: core.ProviderReview, Type: "static", Name: "static",
		ContractVersion: core.ContractVersion,
		Capabilities:    []core.Capability{core.CapReviewWorkspace, core.CapReviewAdvisory}}
}

func (a *adviser) Review(_ context.Context, req core.ReviewRequest) (core.ReviewResult, error) {
	a.reqs = append(a.reqs, req)
	return a.res, a.err
}

func advising(confidence core.ReviewConfidence) *adviser {
	return &adviser{res: core.ReviewResult{Verdict: core.VerdictComment, Provider: "static 1",
		Summary: "one hint", Findings: []core.ReviewFinding{{Path: "a.go", Line: 2,
			Severity: core.ReviewHigh, Confidence: confidence, Body: "look here"}}}}
}

func TestAdviceIsAddedToTheReview(t *testing.T) {
	w, reviewer := setupReviewer(t, fake.AgentStep{Output: reviewOutput("comment", finding("low", "high"))})
	a := advising(core.ConfidenceLow)
	w.project.Review = a
	toReview(t, w)
	task := w.want(core.StateCompleted)

	if reviewer.RunCount() != 1 || len(a.reqs) != 1 {
		t.Fatalf("reviewer runs = %d, adviser runs = %d", reviewer.RunCount(), len(a.reqs))
	}
	req := a.reqs[0]
	if req.HeadSHA != headSHA || req.BaseSHA != baseSHA || !req.Workspace.ReadOnly {
		t.Errorf("adviser request = %+v", req)
	}
	reviews := reviewsOf(w)
	if len(reviews) != 1 || len(reviews[0].Comments) != 2 ||
		!strings.Contains(reviews[0].Body, "static 1: one hint") {
		t.Fatalf("reviews = %+v", reviews)
	}
	if n := task.LastReview; n.Provider != "fake" || n.Findings != 2 {
		t.Errorf("review note = %+v", n)
	}
	if w.impl.RunCount() != 1 {
		t.Error("a hint of low confidence started a correction")
	}
}

func TestAFailingAdviserChangesNothing(t *testing.T) {
	w, reviewer := setupReviewer(t, fake.AgentStep{Output: reviewOutput("approve")})
	w.project.Review = &adviser{err: core.Errorf(core.KindInvalid, "static", "malformed report")}
	toReview(t, w)
	w.want(core.StateCompleted)
	if reviewer.RunCount() != 1 || len(reviewsOf(w)) != 0 {
		t.Fatalf("reviewer runs = %d, reviews = %+v", reviewer.RunCount(), reviewsOf(w))
	}
}

func TestAdviceIsNotAReview(t *testing.T) {
	w := setup(t)
	w.project.Review, w.project.AllowSkippedReview = advising(core.ConfidenceLow), false
	if err := w.project.CheckReviewers(); !core.IsKind(err, core.KindInvalid) {
		t.Fatalf("an adviser counts as a reviewer: %v", err)
	}

	w, _ = setupReviewer(t)
	w.project.ReviewFallbacks = nil
	w.project.Review, w.project.AllowSkippedReview = advising(core.ConfidenceLow), true
	if err := w.project.CheckReviewers(); err != nil {
		t.Fatal(err)
	}
	toReview(t, w)
	task := w.want(core.StateCompleted)
	if task.LastReview.Verdict != core.VerdictSkipped {
		t.Errorf("review note = %+v", task.LastReview)
	}
	if r := reviewsOf(w); len(r) != 1 || len(r[0].Comments) != 1 {
		t.Fatalf("the advice was not published: %+v", r)
	}
}

func TestAdviceNextToAReviewerThatPublishesItself(t *testing.T) {
	w, _ := setupReviewer(t)
	w.project.ReviewFallbacks = []core.ReviewProvider{&fake.Review{Name: "native",
		Result: core.ReviewResult{Verdict: core.VerdictComment, Published: true,
			Findings: []core.ReviewFinding{{Path: "a.go", Line: 3, Severity: core.ReviewLow,
				Confidence: core.ConfidenceHigh, Body: "already said"}}}}}
	w.project.Review = advising(core.ConfidenceLow)
	toReview(t, w)
	task := w.want(core.StateCompleted)
	r := reviewsOf(w)
	if len(r) != 1 || len(r[0].Comments) != 1 || !strings.Contains(r[0].Comments[0].Body,
		"look here") {
		t.Fatalf("reviews = %+v", r)
	}
	if task.LastReview.Findings != 2 {
		t.Errorf("review note = %+v", task.LastReview)
	}
}

var _ core.ReviewProvider = (*pipeline.AgentReviewer)(nil)
