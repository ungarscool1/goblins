package pipeline

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/scheduler"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// independent and advisers split a project's reviewers by whether they count as a review.
func (pr *Project) independent() []core.ReviewProvider { return pr.reviewersThat(false) }

func (pr *Project) advisers() []core.ReviewProvider { return pr.reviewersThat(true) }

func (pr *Project) reviewersThat(advise bool) []core.ReviewProvider {
	var out []core.ReviewProvider
	for _, r := range pr.reviewers() {
		if r.Info().Has(core.CapReviewAdvisory) == advise {
			out = append(out, r)
		}
	}
	return out
}

// CheckReviewers refuses a project whose only reviewers advise, unless it accepts going without
// an independent review. Configuration alone cannot tell, as it does not know what each can do.
func (pr *Project) CheckReviewers() error {
	if pr.AllowSkippedReview || len(pr.independent()) > 0 || len(pr.advisers()) == 0 {
		return nil
	}
	return core.Errorf(core.KindInvalid, "pipeline.review", "project %s: %s only adds findings to "+
		"another review; list stages.reviewers too, or set policy.allow_skipped_review", pr.ID,
		pr.advisers()[0].Info().Name)
}

// advice asks every adviser about one commit. It is a bonus: one that fails is logged and left
// out, and never holds up or replaces the review.
func (p *Pipeline) advice(ctx context.Context, jc scheduler.JobContext, pr *Project,
	req core.ReviewRequest) core.ReviewResult {
	var out core.ReviewResult
	var names, said []string
	for i, r := range pr.advisers() {
		name := r.Info().Name
		req.IdempotencyKey = fmt.Sprintf("%s/advice/%s/%s", jc.Task.ID, req.HeadSHA, name)
		req.WorkloadName = workloadName(jc, fmt.Sprintf("advice-%d", i))
		res, err := r.Review(ctx, req)
		used(jc, res.Usage)
		if err != nil {
			jc.Log("system", fmt.Sprintf("%s has no advice: %s", name, core.UserMessage(err)))
			continue
		}
		names = append(names, cmp.Or(res.Provider, name))
		if res.Summary != "" {
			said = append(said, cmp.Or(res.Provider, name)+": "+res.Summary)
		}
		out.Findings = append(out.Findings, res.Findings...)
	}
	out.Provider, out.Summary = strings.Join(names, ", "), strings.Join(said, "\n\n")
	return out
}

// withAdvice adds advice to a review, and says what is still to be put on the pull request: all
// of it, or only the advice when the reviewer has published its own part.
func withAdvice(res, advice core.ReviewResult) (all, unpublished core.ReviewResult) {
	all = res
	if len(advice.Findings) == 0 {
		if res.Published {
			return all, core.ReviewResult{Verdict: core.VerdictSkipped}
		}
		return all, all
	}
	all.Findings = append(append([]core.ReviewFinding{}, res.Findings...), advice.Findings...)
	if res.Published {
		advice.Verdict, advice.PromptVersion = core.VerdictComment, workflow.ReviewPromptVersion
		return all, advice
	}
	all.Provider = cmp.Or(res.Provider, advice.Provider)
	all.Summary = strings.TrimSpace(res.Summary + "\n\n" + advice.Summary)
	return all, all
}
