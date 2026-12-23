package core

import (
	"context"
	"encoding/json"
	"slices"
	"time"
)

// State is a task's position in the workflow.
type State string

const (
	StateDiscovered     State = "discovered"
	StateInvestigating  State = "investigating"
	StateWaitingForUser State = "waiting-for-user"
	StateDesignProposed State = "design-proposed"
	StateAgentReady     State = "agent-ready"
	StateImplementing   State = "implementing"
	StatePROpen         State = "pr-open"
	StateReviewing      State = "reviewing"
	StateTesting        State = "testing"
	StateAwaitingReview State = "awaiting-review"
	StateCompleted      State = "completed"
	StateBlocked        State = "blocked"
	StateFailed         State = "failed"
	StateCancelled      State = "cancelled"
	StateQuotaPaused    State = "quota-paused"
	// StateWaitingForTask waits for other tasks, and goes on by itself once they are done.
	StateWaitingForTask State = "waiting-for-task"
)

// TaskKind distinguishes full issue workflows from work on other people's pull requests.
type TaskKind string

const (
	TaskIssue TaskKind = "issue"
	// TaskReviewOnly follows a pull request somebody else wrote. It only reads, unless its
	// Command is an accepted CommandFix.
	TaskReviewOnly TaskKind = "review-only"
)

// Approval records who approved which exact design.
type Approval struct {
	Revision  int       `json:"revision"`
	Hash      string    `json:"hash"`
	Approver  Actor     `json:"approver"`
	CommentID string    `json:"comment_id"`
	At        time.Time `json:"at"`
	// Policy, when set, says the design was approved by an approval profile, named with the
	// hash of its rules; Approver is then the person whose label invoked it.
	Policy string `json:"policy,omitempty"`
}

// Authorization records a person allowing something by a signal, such as a label.
type Authorization struct {
	Actor Actor     `json:"actor"`
	Label string    `json:"label"`
	At    time.Time `json:"at"`
}

// Design is one immutable proposed revision.
type Design struct {
	TaskID    string    `json:"task_id"`
	Revision  int       `json:"revision"`
	Hash      string    `json:"hash"`
	Body      string    `json:"body"`
	CreatedAt time.Time `json:"created_at"`
}

// Task is the durable record of one work item. Only the workflow engine
// changes it, and only through StateStore.Commit.
type Task struct {
	ID      string   `json:"id"`
	Project string   `json:"project"`
	Kind    TaskKind `json:"kind"`
	Subject Subject  `json:"subject"`
	State   State    `json:"state"`
	Version int64    `json:"version"`

	// Template names what selects the task's steps. Empty means TemplateDefault.
	Template string `json:"template,omitempty"`
	// DependsOn are the tasks this one starts after. HeldBy are the unfinished ones changing
	// an area it is about to change, while it waits for them.
	DependsOn []Dependency `json:"depends_on,omitempty"`
	HeldBy    []string     `json:"held_by,omitempty"`
	// DependencyFailed says the task is blocked only because one of DependsOn did not complete.
	DependencyFailed bool `json:"dependency_failed,omitempty"`
	// Areas are the files and directories the design says will change. OverlapAllowed is the
	// operator letting this task change them while others do.
	Areas          []string `json:"areas,omitempty"`
	OverlapAllowed bool     `json:"overlap_allowed,omitempty"`
	// ReportCommentKey identifies the comment with an investigation's report, until it is posted.
	ReportCommentKey string `json:"report_comment_key,omitempty"`

	Title            string `json:"title,omitempty"`
	RequirementsHash string `json:"requirements_hash,omitempty"`
	// AcceptedBody is the issue body as last accepted from someone allowed to give input,
	// with Title. Agents read this copy, not the live issue, which people whose input is
	// ignored, such as an author without write access, can still edit.
	AcceptedBody string `json:"accepted_body,omitempty"`

	// DesignCommentKey identifies the comment that published the current revision.
	DesignCommentKey string    `json:"design_comment_key,omitempty"`
	DesignRevision   int       `json:"design_revision,omitempty"`
	DesignHash       string    `json:"design_hash,omitempty"`
	DesignProposedAt time.Time `json:"design_proposed_at,omitzero"`
	Approval         *Approval `json:"approval,omitempty"`
	// Unattended records who allowed this task to run without design approval. Escalated is
	// a commit that left that allowance's scope and waits for a person to approve the design.
	Unattended *Authorization `json:"unattended,omitempty"`
	Escalated  string         `json:"escalated,omitempty"`
	// Deploy is the deployment of a commit to the project's environment that waits for, or
	// has, a person's approval, when the project asks for one.
	Deploy *DeployGate `json:"deploy,omitempty"`
	// TokensUsed is what the task's agent runs reported using, input and output together;
	// TokenBudgetFrom is that count when a person last let it continue.
	TokensUsed      int64 `json:"tokens_used,omitempty"`
	TokenBudgetFrom int64 `json:"token_budget_from,omitempty"`

	Sessions map[AgentRole]string `json:"sessions,omitempty"`

	Branch       string `json:"branch,omitempty"`
	BaseSHA      string `json:"base_sha,omitempty"`
	HeadSHA      string `json:"head_sha,omitempty"`
	ValidatedSHA string `json:"validated_sha,omitempty"`
	// ReviewedKey identifies the commit and review prompt version last reviewed, so that
	// nothing reviews the same thing twice.
	ReviewedKey string `json:"reviewed_key,omitempty"`
	// Findings are the normalized review remarks on the pull request, bounded.
	Findings []ReviewFinding `json:"findings,omitempty"`
	// Gate is the merge policy's latest verdict; GateDigest what was last told to people.
	Gate       *MergeGate `json:"gate,omitempty"`
	GateDigest string     `json:"gate_digest,omitempty"`
	// PendingReport is a report that goes out with the merge policy's next verdict.
	PendingReport string `json:"pending_report,omitempty"`
	// Status is the one comment that says where the task stands, edited in place.
	Status StatusComment `json:"status,omitzero"`
	// LastReview is what the latest automated review of the pull request found.
	LastReview *ReviewNote `json:"last_review,omitempty"`
	// ChecksHandledSHA is the commit whose failed CI was already sent to the implementer.
	ChecksHandledSHA string `json:"checks_handled_sha,omitempty"`
	// CorrectionFeedback is what the review asked of the implementer in the current round.
	CorrectionFeedback string       `json:"correction_feedback,omitempty"`
	PullRequest        *PullRequest `json:"pull_request,omitempty"`
	Workspace          string       `json:"workspace,omitempty"`

	// Command is what a person asked for on somebody else's pull request, while it is under
	// way, and NextCommand what runs after it: there is never a second one at a time.
	Command     *PullRequestCommand `json:"command,omitempty"`
	NextCommand *PullRequestCommand `json:"next_command,omitempty"`
	// SeenCommands are the comments whose commands were accepted, and ReviewedKeys every
	// commit reviewed, as ReviewedKey names them. Both are bounded.
	SeenCommands []string `json:"seen_commands,omitempty"`
	ReviewedKeys []string `json:"reviewed_keys,omitempty"`

	// Loops counts bounded iterations per loop name; the engine enforces limits.
	Loops map[string]int `json:"loops,omitempty"`

	// CurrentJob is the main job in flight. Only its outcome may advance the
	// task, and leaving a pause re-enqueues it under a fresh key.
	CurrentJob *JobDraft `json:"current_job,omitempty"`
	// PendingInput records input that arrived while a planner job was running,
	// so its result is superseded instead of being posted.
	PendingInput bool `json:"pending_input,omitempty"`

	// ManualInput holds replies given through the manual inbox, which trackers never saw,
	// so that the planner can read them. Only the newest are kept.
	ManualInput []Comment `json:"manual_input,omitempty"`
	// ResumeState is the state to return to when leaving a pause or block.
	ResumeState State     `json:"resume_state,omitempty"`
	PausedUntil time.Time `json:"paused_until,omitzero"`
	// ValidatedReport is what the commit in ValidatedSHA passed, without check output.
	ValidatedReport *ValidationReport `json:"validated_report,omitempty"`
	Reason          string            `json:"reason,omitempty"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Transition is an append-only audit record of a state change.
type Transition struct {
	TaskID   string    `json:"task_id"`
	From     State     `json:"from"`
	To       State     `json:"to"`
	Reason   string    `json:"reason"`
	EventSeq int64     `json:"event_seq"`
	At       time.Time `json:"at"`
}

// JobKind names a unit of side-effecting work.
type JobKind string

// JobState is the lifecycle of a job.
type JobState string

const (
	JobPending   JobState = "pending"
	JobRunning   JobState = "running"
	JobSucceeded JobState = "succeeded"
	JobFailed    JobState = "failed"
	JobCancelled JobState = "cancelled"
)

// JobDraft is a job the workflow wants done.
type JobDraft struct {
	Kind           JobKind         `json:"kind"`
	IdempotencyKey string          `json:"idempotency_key"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	Priority       int             `json:"priority,omitempty"`
	MaxAttempts    int             `json:"max_attempts,omitempty"`
	// LimitKey groups jobs sharing a scarce resource such as an agent account.
	LimitKey  string    `json:"limit_key,omitempty"`
	NotBefore time.Time `json:"not_before,omitzero"`
}

// Job is a durable, leased unit of work.
type Job struct {
	JobDraft
	ID         string          `json:"id"`
	TaskID     string          `json:"task_id"`
	Project    string          `json:"project"`
	State      JobState        `json:"state"`
	Attempt    int             `json:"attempt"`
	LeaseOwner string          `json:"lease_owner,omitempty"`
	LeaseUntil time.Time       `json:"lease_until,omitzero"`
	Checkpoint json.RawMessage `json:"checkpoint,omitempty"`
	LastError  string          `json:"last_error,omitempty"`
	CreatedAt  time.Time       `json:"created_at"`
	UpdatedAt  time.Time       `json:"updated_at"`
}

// JobOutcome is reported back to the workflow as an event.
type JobOutcome struct {
	JobID     string          `json:"job_id"`
	Kind      JobKind         `json:"kind"`
	Key       string          `json:"key"`
	OK        bool            `json:"ok"`
	ErrorKind ErrorKind       `json:"error_kind,omitempty"`
	Message   string          `json:"message,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	// RetryAt is when a limit is known to end, if something reported it.
	RetryAt time.Time `json:"retry_at,omitzero"`
	// Usage is what the agents this job ran reported using.
	Usage AgentUsage `json:"usage,omitzero"`
}

// DeployGate is a person's approval to deploy one commit to a project's environment.
type DeployGate struct {
	SHA string `json:"sha"`
	// RequestedAt is when the request was posted, which its CommentKey says until it is.
	RequestedAt time.Time `json:"requested_at,omitzero"`
	CommentKey  string    `json:"comment_key,omitempty"`
	Approver    *Actor    `json:"approver,omitempty"`
	CommentID   string    `json:"comment_id,omitempty"`
	At          time.Time `json:"at,omitzero"`
}

// LimitHold keeps jobs of a limit key from starting, because the account behind it is limited.
type LimitHold struct {
	LimitKey string
	Until    time.Time
	Reason   string
}

// StateCommit is the atomic result of processing one event. It succeeds entirely or
// not at all, which is what gives effects their exactly-once-by-idempotency
// behaviour: an event is marked processed in the same transaction that records
// the transition and enqueues its jobs.
type StateCommit struct {
	EventSeq        int64
	EventOwner      string
	Task            *Task // nil when the event changes nothing
	ExpectedVersion int64 // 0 inserts a new task
	Transition      *Transition
	Design          *Design
	Jobs            []JobDraft
	// CancelKinds cancels pending and running jobs of Task with these kinds.
	CancelKinds []JobKind
	// Waits, when set, replaces the tasks that Task waits for. A cycle yields KindConflict.
	Waits *[]string
	// Claim, when set, records the areas Task is changing. An exclusive one overlapping with
	// another task's yields KindConflict.
	Claim *ClaimRequest
	Now   time.Time
}

// StateCount is how many tasks are in a state.
type StateCount struct {
	State State
	Count int64
}

// JobCount is how many jobs of a kind are in a state.
type JobCount struct {
	Kind  JobKind
	State JobState
	Count int64
}

// StoreStats counts tasks and unfinished jobs.
type StoreStats struct {
	Tasks []StateCount
	Jobs  []JobCount
}

// JobClaim requests the next runnable job under concurrency limits.
//
// Limits apply to heavy jobs, those with a LimitKey. Light jobs such as posting a
// comment are never starved by long agent runs. Zero means unlimited.
type JobClaim struct {
	Owner         string
	LeaseFor      time.Duration
	Now           time.Time
	MaxGlobal     int
	MaxPerProject int
	MaxPerLimit   map[string]int
	// Held limit keys start nothing, whatever the limits allow.
	Held map[string]bool
	// MinPriority restricts the claim to jobs of at least this priority, so that workers
	// reserved for quick, urgent jobs never get stuck with long ones.
	MinPriority int
}

// JobFinish records a job's end together with its outcome event.
type JobFinish struct {
	JobID   string
	Owner   string
	Attempt int
	State   JobState
	Error   string
	Event   *Event
	Now     time.Time
}

// TranscriptEntry is one bounded line of worker output.
type TranscriptEntry struct {
	TaskID string    `json:"task_id"`
	JobID  string    `json:"job_id"`
	Kind   string    `json:"kind"`
	Text   string    `json:"text"`
	At     time.Time `json:"at"`
}

// StateStore persists all durable state. Implementations must make each method
// atomic and safe across concurrent processes.
type StateStore interface {
	// AppendEvent inserts an event unless its DedupKey exists; the second result
	// reports whether it was inserted.
	AppendEvent(ctx context.Context, ev Event) (Event, bool, error)
	// ClaimEvent leases the oldest unprocessed event whose subject has no other
	// leased event, serializing processing per issue or pull request. It returns
	// nil when there is nothing to do.
	ClaimEvent(ctx context.Context, owner string, leaseFor time.Duration, now time.Time) (*Event, error)
	// ReleaseEvent gives up a lease so the event is retried at notBefore.
	ReleaseEvent(ctx context.Context, seq int64, owner string, notBefore time.Time) error
	// Commit applies the result of processing an event. A stale version or lost
	// lease yields KindConflict and changes nothing. When a task finishes, starts again after
	// it had, or gives up its claim, the tasks waiting for it get an EventDependencyChanged.
	Commit(ctx context.Context, c StateCommit) error

	GetTask(ctx context.Context, id string) (Task, error)
	FindTask(ctx context.Context, project string, subject Subject) (Task, error)
	// FindTaskByPullRequest finds the unfinished task that opened a pull request.
	FindTaskByPullRequest(ctx context.Context, project, container, number string) (Task, error)
	ListTasks(ctx context.Context, project string) ([]Task, error)
	// DueTasks lists tasks paused until a time that has passed.
	DueTasks(ctx context.Context, now time.Time) ([]Task, error)
	// WaitGraph returns what every task that may still run waits for.
	WaitGraph(ctx context.Context) (WaitGraph, error)
	// AreaClaims lists the areas of a repository that unfinished tasks are changing.
	AreaClaims(ctx context.Context, repository string) ([]AreaClaim, error)
	ListTransitions(ctx context.Context, taskID string) ([]Transition, error)
	GetDesign(ctx context.Context, taskID string, revision int) (Design, error)

	// ClaimJob leases the next runnable job, including jobs whose lease expired.
	// Jobs that exhausted their attempts are finished as failed with an outcome
	// event rather than being handed out again.
	ClaimJob(ctx context.Context, c JobClaim) (*Job, error)
	// HeartbeatJob extends a lease; it returns KindConflict once the lease is
	// lost, or if the job was cancelled, and the worker must stop.
	HeartbeatJob(ctx context.Context, jobID, owner string, attempt int, until time.Time) error
	SaveCheckpoint(ctx context.Context, jobID, owner string, attempt int, data json.RawMessage) error
	// RetryJob returns a running job to the queue at notBefore.
	RetryJob(ctx context.Context, jobID, owner string, attempt int, notBefore time.Time, lastError string) error
	// RequeueInterruptedJob is RetryJob for an attempt stopped through no fault of the
	// job, such as a shutdown. The attempt number still rises, because it is the fencing
	// token, so the job's budget grows by one to keep this from counting as a failure.
	RequeueInterruptedJob(ctx context.Context, jobID, owner string, attempt int, notBefore time.Time, lastError string) error
	// FinishJob ends a job and atomically appends its outcome event. A stale
	// owner or attempt yields KindConflict: results of a fenced worker are dropped.
	FinishJob(ctx context.Context, f JobFinish) error
	GetJob(ctx context.Context, id string) (Job, error)
	// Stats counts what is in the store, for metrics read at scrape time.
	Stats(ctx context.Context) (StoreStats, error)
	// PruneTranscripts removes transcripts of finished tasks older than a time.
	PruneTranscripts(ctx context.Context, before time.Time) (int64, error)
	// HoldLimit keeps a limit key's jobs from starting until a time. It never shortens a hold.
	HoldLimit(ctx context.Context, h LimitHold) error
	ReleaseLimit(ctx context.Context, key string) error
	ActiveHolds(ctx context.Context, now time.Time) ([]LimitHold, error)
	ListJobs(ctx context.Context, taskID string) ([]Job, error)

	AppendTranscript(ctx context.Context, entries []TranscriptEntry) error
	// ListTranscript returns a task's newest entries, oldest first: one job's when jobID is set.
	ListTranscript(ctx context.Context, taskID, jobID string, limit int) ([]TranscriptEntry, error)

	// ListEvents returns the newest events about one subject, oldest first, as they were
	// received: what a person can be shown of the conversation after a restart.
	ListEvents(ctx context.Context, project string, subject Subject, limit int) ([]Event, error)

	GetCursor(ctx context.Context, name string) (string, error)
	SetCursor(ctx context.Context, name, value string) error

	LeaseStore
	MemoryStore

	Ping(ctx context.Context) error
	Close() error
}

// WaitsFor lists the tasks whose end this one has to be told about.
func (t *Task) WaitsFor() []string {
	out := slices.Clone(t.HeldBy)
	for _, d := range t.DependsOn {
		out = append(out, d.TaskID)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// IsTerminal reports whether the task is finished for good.
func (s State) IsTerminal() bool {
	return s == StateCompleted || s == StateFailed || s == StateCancelled
}

// IsWaiting reports whether the task is idle until a person replies.
func (s State) IsWaiting() bool {
	return s == StateWaitingForUser || s == StateDesignProposed || s == StateAwaitingReview
}

// StatusComment tracks the comment that tells people where a task stands. It is rendered from
// the task alone, so it only changes when something material does.
type StatusComment struct {
	// CommentID is the tracker's ID for it, once posted.
	CommentID string `json:"comment_id,omitempty"`
	// Posted is the digest of what was last posted, and Pending that of an update on its way.
	Posted  string `json:"posted,omitempty"`
	Pending string `json:"pending,omitempty"`
	// Note is the latest thing that happened, such as an approval or a correction round.
	Note string `json:"note,omitempty"`
}

// ReviewNote sums up an automated review.
type ReviewNote struct {
	SHA      string        `json:"sha"`
	Provider string        `json:"provider,omitempty"`
	Verdict  ReviewVerdict `json:"verdict"`
	Findings int           `json:"findings"`
}
