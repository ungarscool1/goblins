package workflow

import (
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// Policy holds per-project workflow rules.
type Policy struct {
	// ApproveCommand is the comment command approving a design revision.
	ApproveCommand string
	// MinApprovePermission is the least access needed to approve or to operate.
	MinApprovePermission core.Permission
	// MinInputPermission is the least access for comments to reach the planner.
	MinInputPermission core.Permission
	// IntakeLabel, when set, makes an item enter the workflow only when a permitted
	// actor applies this label. Otherwise a permitted author opening one suffices.
	IntakeLabel string
	// ReviewPullRequests starts review-only tasks for pull requests by humans.
	ReviewPullRequests bool
	// Commands says what people may ask for on pull requests somebody else wrote.
	Commands PullRequestCommands
	// Approval says when a design may be implemented without a person approving it.
	Approval ApprovalProfile
	// Templates are the known templates by name, and Template the one for new tickets. The
	// first of TemplateLabels that a ticket has when work starts takes its place.
	Templates      map[string]core.Template
	Template       string
	TemplateLabels []TemplateLabel
	// Repository names what tasks change, so that tasks changing the same areas of it wait
	// for each other, unless AllowOverlap.
	Repository   string
	AllowOverlap bool
	// Tickets is where this project's tickets are, to find the ones a command names, and
	// DependsOnProjects the other projects whose tasks its own may wait for.
	Tickets           core.Subject
	DependsOnProjects []string
	// DesignStyle lays out design comments. It never changes what is approved.
	DesignStyle DesignStyle
	// BotLogins are identities that must never count as human approval.
	BotLogins []string

	MaxPlanLoops      int
	MaxImplementLoops int
	// MaxReviewFixLoops bounds how often a review can send the implementer back.
	MaxReviewFixLoops int
	// ReviewMinSeverity is the least severity of a finding worth a correction round. Those
	// below it, and those the reviewer has low confidence in, are published suggestions.
	ReviewMinSeverity core.ReviewSeverity
	QuotaPause        time.Duration
	AuthPause         time.Duration
	RateLimitPause    time.Duration
	// MaxLimitPause caps how long one pause grows to, and MaxLimitPauses how many in a row a
	// task takes before asking a person. A reported reset time is used as it is.
	MaxLimitPause  time.Duration
	MaxLimitPauses int
	// MaxChangedFiles blocks a change touching more files than this. Zero means no limit.
	MaxChangedFiles int
	// MaxTaskTokens stops a task for a person once its agents reported using this many
	// tokens, input and output together. Zero means no limit.
	MaxTaskTokens int64
	// StopAtReport ends a task at its report, leaving a pull request to people entirely.
	StopAtReport bool
	// TrustedReviewBots are automated reviewers whose remarks count as review input.
	TrustedReviewBots []string
	Merge             MergePolicy
	// SkipReviewTriage sends every remark straight to the implementer, without judging it.
	SkipReviewTriage bool
	// MaxDebateRounds bounds questions and objections per finding; MaxTriageRounds the
	// rounds of judging per task.
	MaxDebateRounds int
	MaxTriageRounds int
	// ReplyTimeout is how long an unanswered question stays quiet before a person is told.
	ReplyTimeout time.Duration
	// AgentLimitKeys groups agent jobs per account, for concurrency limits.
	PlannerLimitKey     string
	ImplementerLimitKey string
	ReviewerLimitKey    string
	// APIBilledKeys are the limit keys of agents that use an API key, not a login.
	APIBilledKeys map[string]bool
}

// DefaultPolicy returns conservative defaults.
func DefaultPolicy() Policy {
	return Policy{
		ApproveCommand:       "/approve-design",
		MinApprovePermission: core.PermissionWrite,
		MinInputPermission:   core.PermissionWrite,
		MaxPlanLoops:         8,
		MaxImplementLoops:    3,
		MaxReviewFixLoops:    3,
		ReviewMinSeverity:    core.ReviewMedium,
		Merge:                DefaultMergePolicy(),
		MaxDebateRounds:      2,
		MaxTriageRounds:      12,
		ReplyTimeout:         7 * 24 * time.Hour,
		QuotaPause:           30 * time.Minute,
		AuthPause:            time.Hour,
		RateLimitPause:       5 * time.Minute,
		MaxLimitPause:        6 * time.Hour,
		MaxLimitPauses:       8,
	}
}
