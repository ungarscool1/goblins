package core

import (
	"strings"
	"time"
)

// CommandVerb is something a person can ask for on a pull request somebody else wrote.
type CommandVerb string

const (
	// CommandReview reads the pull request's head and publishes a review. It changes nothing.
	CommandReview CommandVerb = "review"
	// CommandFix corrects accepted review findings and pushes to the pull request's branch.
	CommandFix CommandVerb = "fix"
)

// PullRequestCommand is one accepted request, with who asked for it and where. It authorizes
// work on one pull request at one head, and nothing else.
type PullRequestCommand struct {
	Verb      CommandVerb `json:"verb"`
	Actor     Actor       `json:"actor"`
	CommentID string      `json:"comment_id"`
	At        time.Time   `json:"at"`
	// HeadSHA is the head the work is pinned to, once the pull request was looked at. A
	// correction is only ever pushed on top of it.
	HeadSHA string `json:"head_sha,omitempty"`
	// Queued means it was accepted while other work on the pull request was under way.
	Queued bool `json:"queued,omitempty"`
}

// Foreign reports whether the task is about a pull request somebody else wrote. It has no
// design and no approval, so only an accepted command allows changing anything.
func (t *Task) Foreign() bool { return t.Kind == TaskReviewOnly }

// SameRepo reports whether the head is a branch of the repository the pull request targets.
// An unknown head, such as one in a deleted fork, is not.
func (p PullRequest) SameRepo() bool {
	return p.HeadRepo != "" && strings.EqualFold(p.HeadRepo, p.Repo.Slug)
}
