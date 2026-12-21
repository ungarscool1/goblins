package protocol

import "time"

// Capabilities a provider can offer, and an operator allow.
const (
	CapCommentWrite = "tracker.comment.write"
	CapCommentEdit  = "tracker.comment.edit"
	CapLabels       = "tracker.labels"
	CapTransitions  = "tracker.transitions"
	// CapPermissions lets the provider say who may approve designs.
	CapPermissions = "tracker.permissions"
	// CapCollapsible means comments can hold a collapsed section (HTML details).
	CapCollapsible = "tracker.markup.collapsible"

	CapWebhook = "events.webhook"
	CapPoll    = "events.poll"
)

// Actor types. Only a human can approve anything.
const (
	ActorHuman   = "human"
	ActorBot     = "bot"
	ActorUnknown = "unknown"
)

// Permissions, from least to most.
const (
	PermissionNone   = "none"
	PermissionRead   = "read"
	PermissionTriage = "triage"
	PermissionWrite  = "write"
	PermissionAdmin  = "admin"
)

// Event types.
const (
	EventIssueOpened    = "issue.opened"
	EventIssueEdited    = "issue.edited"
	EventIssueLabeled   = "issue.labeled"
	EventIssueClosed    = "issue.closed"
	EventCommentCreated = "comment.created"
	EventCommentEdited  = "comment.edited"
)

// Notification is the parameter of notification.notify. Delivering one IdempotencyKey twice must
// tell people once.
type Notification struct {
	IdempotencyKey string `json:"idempotency_key"`
	Project        string `json:"project,omitempty"`
	// Subject names the ticket or pull request it is about, for people.
	Subject string `json:"subject,omitempty"`
	// Severity is info, action_required or error.
	Severity string `json:"severity"`
	Title    string `json:"title"`
	Body     string `json:"body"`
}

// Actor is a person or an automation on the tracker.
type Actor struct {
	ID    string `json:"id"`
	Login string `json:"login"`
	Type  string `json:"type"`
}

// IssueRef identifies an issue.
type IssueRef struct {
	Container string `json:"container"`
	ID        string `json:"id"`
}

// Issue is a work item.
type Issue struct {
	Ref       IssueRef  `json:"ref"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Open      bool      `json:"open"`
	Labels    []string  `json:"labels,omitempty"`
	Author    Actor     `json:"author"`
	URL       string    `json:"url,omitempty"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// Comment is one entry of an issue's conversation.
type Comment struct {
	ID        string    `json:"id"`
	Author    Actor     `json:"author"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	// Own is set on comments this integration posted, and no other.
	Own bool `json:"own,omitempty"`
}

// IssueParams is the parameter of tracker.get_issue.
type IssueParams struct {
	Issue IssueRef `json:"issue"`
}

// ListIssuesParams filters tracker.list_issues. A Limit of zero means no limit.
type ListIssuesParams struct {
	Container    string    `json:"container"`
	UpdatedSince time.Time `json:"updated_since,omitzero"`
	OpenOnly     bool      `json:"open_only,omitempty"`
	Limit        int       `json:"limit,omitempty"`
}

// ListCommentsParams filters tracker.list_comments.
type ListCommentsParams struct {
	Issue IssueRef  `json:"issue"`
	Since time.Time `json:"since,omitzero"`
}

// CommentParams is the parameter of tracker.post_comment, and with CommentID of
// tracker.update_comment. Posting one IdempotencyKey twice must leave one comment, and return it.
type CommentParams struct {
	Issue          IssueRef `json:"issue"`
	CommentID      string   `json:"comment_id,omitempty"`
	IdempotencyKey string   `json:"idempotency_key,omitempty"`
	Body           string   `json:"body"`
}

// PermissionParams is the parameter of tracker.actor_permission.
type PermissionParams struct {
	Issue IssueRef `json:"issue"`
	Actor Actor    `json:"actor"`
}

// PermissionResult answers tracker.actor_permission. Anything unknown counts as none.
type PermissionResult struct {
	Permission string `json:"permission"`
}

// LabelsParams is the parameter of tracker.set_labels.
type LabelsParams struct {
	Issue  IssueRef `json:"issue"`
	Add    []string `json:"add,omitempty"`
	Remove []string `json:"remove,omitempty"`
}

// TransitionParams is the parameter of tracker.transition.
type TransitionParams struct {
	Issue  IssueRef `json:"issue"`
	Status string   `json:"status"`
}

// Event is one fact about an issue.
type Event struct {
	Type  string   `json:"type"`
	Issue IssueRef `json:"issue"`
	// DedupKey identifies the fact, not its delivery: a webhook, its redelivery and a poll
	// reporting the same thing carry the same key.
	DedupKey   string    `json:"dedup_key"`
	Actor      Actor     `json:"actor"`
	OccurredAt time.Time `json:"occurred_at"`
	// Details is the issue as it is, for issue events.
	Details *Issue `json:"details,omitempty"`
	// Comment is set for comment events.
	Comment *Comment `json:"comment,omitempty"`
	// Label is set for issue.labeled.
	Label string `json:"label,omitempty"`
}

// PollParams asks for events after Cursor, or after Since when there is none yet.
type PollParams struct {
	Container string    `json:"container"`
	Cursor    string    `json:"cursor,omitempty"`
	Since     time.Time `json:"since,omitzero"`
}

// WebhookParams is a raw delivery. The provider authenticates it before trusting any of it, and
// answers unauthorized when it cannot. Body is base64 in JSON.
type WebhookParams struct {
	Headers map[string][]string `json:"headers"`
	Body    []byte              `json:"body"`
}
