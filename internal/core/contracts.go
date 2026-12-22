package core

import (
	"context"
	"io"
	"time"
)

// IssueTracker is a system of record for work items and their conversation.
// PermissionSource says what access someone has. An SCM offers it for the people on its pull
// requests, whose accounts are its own: a tracker on another system knows them by other names.
type PermissionSource interface {
	ActorPermission(ctx context.Context, ref IssueRef, actor Actor) (Permission, error)
}

type IssueTracker interface {
	Provider
	GetIssue(ctx context.Context, ref IssueRef) (Issue, error)
	ListIssues(ctx context.Context, q IssueQuery) ([]Issue, error)
	ListComments(ctx context.Context, ref IssueRef, since time.Time) ([]Comment, error)
	// PostComment is idempotent on draft.IdempotencyKey.
	// Requires CapTrackerCommentWrite.
	PostComment(ctx context.Context, ref IssueRef, draft CommentDraft) (Comment, error)
	// UpdateComment replaces the body of a comment this integration posted, keeping
	// draft.IdempotencyKey findable by PostComment. It refuses, with KindForbidden, a comment
	// anyone else wrote, and returns KindNotFound if the comment is gone.
	// Requires CapTrackerCommentEdit.
	UpdateComment(ctx context.Context, ref IssueRef, id string, draft CommentDraft) (Comment, error)
	// ActorPermission returns the actor's effective access on the issue's
	// container. Requires CapTrackerPermissions. Callers treat an error as no
	// permission: authorization always fails closed.
	ActorPermission(ctx context.Context, ref IssueRef, actor Actor) (Permission, error)
	// SetLabels requires CapTrackerLabels.
	SetLabels(ctx context.Context, ref IssueRef, add, remove []string) error
	// Transition moves the item to a tracker-specific status. Requires
	// CapTrackerTransitions.
	Transition(ctx context.Context, ref IssueRef, status string) error
}

// ContainerScoped is implemented by adapters that serve an allow-list of containers, such as
// repositories or tracker projects. Routing asks it, so a source is only polled for what it
// serves.
type ContainerScoped interface {
	Serves(container string) bool
}

// AgentBoundary is implemented by trackers whose data may only reach some agents: a work
// tracker whose tickets must not go to a personal account. An empty list allows any.
type AgentBoundary interface {
	AllowedAgents() []string
}

// SourceControl hosts repositories. It is separate from IssueTracker because
// one installation may combine any tracker with any SCM.
type SourceControl interface {
	Provider
	// GitAccess returns credentials scoped as narrowly as the SCM allows.
	GitAccess(ctx context.Context, repo RepoRef, write bool) (GitAccess, error)
	ResolveBranch(ctx context.Context, repo RepoRef, branch string) (sha string, err error)
	GetCommit(ctx context.Context, repo RepoRef, sha string) (Commit, error)
	// EnsurePullRequest creates the PR for draft.Head or updates the existing
	// one. It never opens a second PR for one head. Requires CapSCMPullRequests,
	// and CapSCMDraft when draft.Draft is set.
	EnsurePullRequest(ctx context.Context, draft PullRequestDraft) (pr PullRequest, created bool, err error)
	GetPullRequest(ctx context.Context, repo RepoRef, number string) (PullRequest, error)
	// PostPullRequestComment is idempotent on draft.IdempotencyKey.
	PostPullRequestComment(ctx context.Context, repo RepoRef, number string, draft CommentDraft) error
	// PostReview requires CapSCMInlineReview when the draft has inline comments.
	PostReview(ctx context.Context, repo RepoRef, number string, draft ReviewDraft) error
	ReviewThreads(ctx context.Context, repo RepoRef, number string) ([]ReviewThread, error)
	// StatusChecks requires CapSCMStatusChecks.
	StatusChecks(ctx context.Context, repo RepoRef, sha string) ([]StatusCheck, error)
	// ReplyToThread answers in an existing review thread, identified by the ID of the remark
	// that started it. It is idempotent on draft.IdempotencyKey. Requires CapSCMThreadReply.
	ReplyToThread(ctx context.Context, repo RepoRef, number, threadID string,
		draft CommentDraft) error
	// PullRequestComments returns the general conversation of a pull request.
	PullRequestComments(ctx context.Context, repo RepoRef, number string) ([]Comment, error)
	// ListReviews returns every review submitted on a pull request, oldest first.
	ListReviews(ctx context.Context, repo RepoRef, number string) ([]Review, error)
	// ChangedFiles returns the paths a pull request changes.
	ChangedFiles(ctx context.Context, repo RepoRef, number string) ([]string, error)
	// BranchProtection reports what the SCM enforces on a branch. Requires
	// CapSCMBranchProtection.
	BranchProtection(ctx context.Context, repo RepoRef, branch string) (BranchProtection, error)
	// MergePullRequest merges exactly sha, and fails with KindConflict if the head has moved.
	// Requires CapSCMMerge.
	MergePullRequest(ctx context.Context, repo RepoRef, number, sha string) error
}

// EventSource normalizes external signals into canonical events. It reports
// facts only: deciding what they mean belongs to the workflow.
type EventSource interface {
	Provider
	// HandleWebhook authenticates a delivery and normalizes it. Requires
	// CapEventsWebhook. A delivery that is valid but irrelevant yields no events.
	HandleWebhook(ctx context.Context, req WebhookRequest) ([]Event, error)
	// Poll requires CapEventsPoll.
	Poll(ctx context.Context, req PollRequest) (PollResult, error)
}

// AgentRole is the purpose of an agent run. It decides the tool policy.
type AgentRole string

const (
	RolePlanner     AgentRole = "planner"
	RoleImplementer AgentRole = "implementer"
	RoleReviewer    AgentRole = "reviewer"
	// RoleTriager judges review feedback against the design and the code, read-only.
	RoleTriager AgentRole = "triager"
)

// ToolPolicy is the abstract permission set of a run; adapters map it to their
// tool names. There is deliberately no way to grant command execution: an agent
// run holds subscription credentials, so running repository code is left to
// credential-free workloads.
type ToolPolicy struct {
	WriteFiles bool
	Web        bool
}

// AgentRequest launches a new conversation or, with ResumeSessionID, resumes one.
type AgentRequest struct {
	IdempotencyKey string
	// WorkloadName is unique per attempt, so a retry never attaches to the workload
	// of a dead attempt; orphan reconciliation removes that one.
	WorkloadName    string
	Role            AgentRole
	Prompt          string
	SystemPrompt    string
	Model           string
	Effort          string
	ResumeSessionID string
	Policy          ToolPolicy
	Runtime         ExecutionRuntime
	Workspace       Mount
	WorkDir         string
	Timeout         time.Duration
	Labels          map[string]string
	// Tools names allow-listed tools for this run, from the agent's ToolCatalog. Requires
	// CapAgentTools. A repository or a ticket never adds one.
	Tools []string
}

// ToolCatalog is implemented by agents offering tools an operator installed and allow-listed,
// such as MCP servers in the agent's image. Stages pick from it by name.
type ToolCatalog interface {
	Tools() []string
}

// AgentEventKind classifies stream entries.
type AgentEventKind string

const (
	AgentEventSession AgentEventKind = "session"
	AgentEventText    AgentEventKind = "text"
	AgentEventTool    AgentEventKind = "tool"
	AgentEventResult  AgentEventKind = "result"
)

// AgentEvent is one normalized stream entry.
type AgentEvent struct {
	Kind      AgentEventKind `json:"kind"`
	SessionID string         `json:"session_id,omitempty"`
	Text      string         `json:"text,omitempty"`
}

// AgentResult is the outcome of a finished run.
type AgentResult struct {
	SessionID string
	Output    string
	Usage     AgentUsage
	// EstimatedCostUSD is what the CLI thinks a run billed per token cost, from its own price
	// list. It can differ from the bill, so it is only ever shown as an estimate.
	EstimatedCostUSD float64
}

// AgentUsage is what a run reported using. It is zero when the CLI does not say, and is never
// an estimate.
type AgentUsage struct {
	InputTokens  int64 `json:"input_tokens,omitempty"`
	OutputTokens int64 `json:"output_tokens,omitempty"`
	Turns        int   `json:"turns,omitempty"`
}

// Add is both usages together.
func (u AgentUsage) Add(o AgentUsage) AgentUsage {
	return AgentUsage{InputTokens: u.InputTokens + o.InputTokens,
		OutputTokens: u.OutputTokens + o.OutputTokens, Turns: u.Turns + o.Turns}
}

// AuthState is the login state of an agent installation.
type AuthState string

const (
	AuthOK            AuthState = "ok"
	AuthLoginRequired AuthState = "login_required"
	AuthUnknown       AuthState = "unknown"
)

// AuthStatus reports AuthState with a user-actionable detail.
type AuthStatus struct {
	State  AuthState
	Detail string
}

// Model is a model the agent can be asked to use.
type Model struct {
	ID          string
	Description string
	// Efforts lists the efforts the model accepts, when the agent can tell.
	Efforts []string
}

// AgentProvider runs a coding agent conversation.
type AgentProvider interface {
	Provider
	// Run launches or resumes a conversation in req.Runtime and blocks until it
	// ends. Cancelling ctx cancels the run. Events are delivered to sink in
	// order, and the session ID is delivered as soon as it is known so a crashed
	// run can be resumed. Exhausted quota, rate limits and missing login are returned as
	// KindQuotaExhausted, KindRateLimited and KindAuthRequired, with RetryAt set if the CLI
	// said when the limit ends.
	Run(ctx context.Context, req AgentRequest, sink func(AgentEvent)) (AgentResult, error)
	AuthStatus(ctx context.Context, rt ExecutionRuntime) (AuthStatus, error)
	Models(ctx context.Context) ([]Model, error)
}

// Mount attaches a named volume to a workload.
type Mount struct {
	Volume   string
	Target   string
	ReadOnly bool
	// Credentials marks a volume holding a login. Only credentialed workloads may mount it.
	Credentials bool
}

// NetworkPolicy restricts workload connectivity.
type NetworkPolicy string

const (
	NetworkNone   NetworkPolicy = "none"
	NetworkEgress NetworkPolicy = "egress"
	// NetworkModel reaches the model gateway's port and nothing else, DNS included. A runtime
	// that cannot verify that refuses the workload: there is no weaker form (ADR 0010).
	NetworkModel NetworkPolicy = "model"
)

// ModelNetworkChecker is implemented by runtimes that can offer NetworkModel. It says, without
// starting anything, why a workload asking for it would be refused now, if it would, and names
// whatever else could let such a workload out, which the runtime does not refuse. It has nothing
// to say if no model gateway is set up.
type ModelNetworkChecker interface {
	CheckModelNetwork(ctx context.Context) (warnings []string, err error)
}

// Resources bounds a workload. Zero means the runtime's configured default.
type Resources struct {
	CPUs        float64
	MemoryBytes int64
	DiskBytes   int64
	PIDs        int64
}

// SecurityProfile requests features beyond the unprivileged default. Runtimes
// must reject a spec asking for something they do not advertise.
type SecurityProfile struct {
	// ReadOnlyRoot makes the image filesystem read-only; only mounts and a
	// scratch /tmp are writable.
	ReadOnlyRoot bool
	Privileged   bool
	GPU          bool
	KVM          bool
}

// WorkloadSpec describes one isolated process.
type WorkloadSpec struct {
	Name      string // unique; creating an existing name returns that workload
	Image     string
	Command   []string
	WorkDir   string
	Env       map[string]string
	Secrets   map[string]Secret // injected as environment, never logged
	Mounts    []Mount
	Network   NetworkPolicy
	Resources Resources
	Security  SecurityProfile
	Timeout   time.Duration
	Labels    map[string]string
	// Trust says what the workload may hold. The zero value is a sandbox: see WorkloadTrust.
	Trust WorkloadTrust
	// Services run next to the workload and end with it. Requires CapRuntimeServices.
	Services []Service
	// TestSecrets are credentials for test systems only, such as a staging account. Unlike
	// Secrets, a sandbox may hold them, as the code it runs is assumed to read them.
	TestSecrets map[string]Secret
}

// CheckWorkloadSpec rejects a spec needing capabilities rt does not advertise. All
// runtimes share it so they refuse the same way, before starting anything.
func CheckWorkloadSpec(rt ExecutionRuntime, spec WorkloadSpec) error {
	if err := checkTrust(spec); err != nil {
		return err
	}
	if err := checkServices(spec); err != nil {
		return err
	}
	var req []Capability
	if len(spec.Services) > 0 {
		req = append(req, CapRuntimeServices)
	}
	if spec.Security.Privileged {
		req = append(req, CapRuntimePrivileged)
	}
	if spec.Security.GPU {
		req = append(req, CapRuntimeGPU)
	}
	if spec.Security.KVM {
		req = append(req, CapRuntimeKVM)
	}
	if spec.Security.ReadOnlyRoot {
		req = append(req, CapRuntimeReadOnlyRoot)
	}
	if spec.Resources.DiskBytes > 0 {
		req = append(req, CapRuntimeDiskLimits)
	}
	if spec.Resources != (Resources{}) {
		req = append(req, CapRuntimeResourceLimits)
	}
	switch spec.Network {
	case NetworkNone:
		req = append(req, CapRuntimeNetworkNone)
	case NetworkEgress:
		req = append(req, CapRuntimeNetworkEgress)
	case NetworkModel:
		req = append(req, CapRuntimeNetworkModel)
	default:
		return Errorf(KindInvalid, "runtime.create", "workload %s has no network policy", spec.Name)
	}
	if len(spec.Mounts) > 0 {
		req = append(req, CapRuntimeVolumes)
	}
	return Negotiate(rt, req...)
}

// WorkloadPhase is the lifecycle of a workload.
type WorkloadPhase string

const (
	WorkloadPending   WorkloadPhase = "pending"
	WorkloadRunning   WorkloadPhase = "running"
	WorkloadSucceeded WorkloadPhase = "succeeded"
	WorkloadFailed    WorkloadPhase = "failed"
	WorkloadCancelled WorkloadPhase = "cancelled"
	WorkloadTimedOut  WorkloadPhase = "timed_out"
)

// Terminal reports whether the phase is final.
func (p WorkloadPhase) Terminal() bool {
	return p != WorkloadPending && p != WorkloadRunning
}

// WorkloadStatus reports a workload's state.
type WorkloadStatus struct {
	Name     string
	Phase    WorkloadPhase
	ExitCode int
	Labels   map[string]string
}

// ExecutionRuntime runs isolated workloads, wherever they live.
type ExecutionRuntime interface {
	Provider
	// Create starts a workload. It is idempotent on spec.Name. A spec requesting
	// an unadvertised capability fails with KindUnsupported and starts nothing.
	Create(ctx context.Context, spec WorkloadSpec) (WorkloadStatus, error)
	Status(ctx context.Context, name string) (WorkloadStatus, error)
	// Logs copies output to the writers. With follow it blocks until the
	// workload ends or ctx is cancelled. A runtime that cannot tell the streams apart gives
	// both writers the same merged log, so that what a caller looks for in either is there;
	// a caller that joins the two keeps such a log once (runtime.Combined).
	Logs(ctx context.Context, name string, follow bool, stdout, stderr io.Writer) error
	// Cancel stops a workload. Cancelling a finished workload is a no-op.
	Cancel(ctx context.Context, name string) error
	// Cleanup removes a workload and its temporary resources. It is idempotent.
	Cleanup(ctx context.Context, name string) error
	// List returns workloads carrying all the labels, for orphan reconciliation.
	List(ctx context.Context, labels map[string]string) ([]WorkloadStatus, error)
	// EnsureVolume creates a durable volume if needed. RemoveVolume is idempotent.
	EnsureVolume(ctx context.Context, name string, labels map[string]string) error
	RemoveVolume(ctx context.Context, name string) error
}

// VolumeStatus is a durable volume and its labels.
type VolumeStatus struct {
	Name   string
	Labels map[string]string
}

// VolumeLister is implemented by runtimes advertising CapRuntimeVolumeList. It finds the
// volumes a lost task left behind, which nothing else would remove.
type VolumeLister interface {
	ListVolumes(ctx context.Context, labels map[string]string) ([]VolumeStatus, error)
}

// ReviewRequest asks for an independent review of a pull request at one exact commit.
// The workspace fields are set only for providers advertising CapReviewWorkspace: a
// read-only checkout of HeadSHA, the tip of the base branch it was fetched with, and the diff
// against the base as data, which is cut off when it is long.
type ReviewRequest struct {
	IdempotencyKey string
	Repo           RepoRef
	PullRequest    PullRequest
	HeadSHA        string
	BaseSHA        string
	Design         string
	Diff           string
	Runtime        ExecutionRuntime
	Workspace      Mount
	WorkDir        string
	WorkloadName   string
	Labels         map[string]string
}

// ReviewResult reports a review. VerdictSkipped must say why in Summary. It is an opinion:
// nothing about it proves that a change is safe, and the workflow never treats it so.
type ReviewResult struct {
	Verdict  ReviewVerdict   `json:"verdict"`
	Summary  string          `json:"summary"`
	Findings []ReviewFinding `json:"findings,omitempty"`
	// Provider and PromptVersion say what produced this, for provenance.
	Provider      string `json:"provider,omitempty"`
	PromptVersion string `json:"prompt_version,omitempty"`
	// Published means the reviewer has already put it on the pull request itself.
	Published bool `json:"published,omitempty"`
	// Usage is what an agent reported using for it, if an agent did it.
	Usage AgentUsage `json:"usage,omitzero"`
}

// ReviewProvider reviews pull requests independently of the implementer.
type ReviewProvider interface {
	Provider
	Review(ctx context.Context, req ReviewRequest) (ReviewResult, error)
}

// ValidationStatus is the outcome of deterministic checks.
type ValidationStatus string

const (
	ValidationPassed ValidationStatus = "passed"
	ValidationFailed ValidationStatus = "failed"
	// ValidationError means checks could not run; it says nothing about the code.
	ValidationError ValidationStatus = "error"
	// ValidationSkipped means a project chose to run no checks. It is never a pass.
	ValidationSkipped ValidationStatus = "skipped"
)

// ValidationCheck is one executed check.
type ValidationCheck struct {
	Name     string           `json:"name"`
	Status   ValidationStatus `json:"status"`
	Output   string           `json:"output,omitempty"`
	ExitCode int              `json:"exit_code"`
	Stage    string           `json:"stage,omitempty"`
	Image    string           `json:"image,omitempty"`
	// Optional checks are reported, but do not decide the report's status.
	Optional bool `json:"optional,omitempty"`
}

// ValidationRequest asks to run a project's checks on a workspace. Workloads
// started for it must not receive agent or SCM credentials.
type ValidationRequest struct {
	IdempotencyKey string
	WorkloadName   string
	HeadSHA        string
	Workspace      Mount
	WorkDir        string
	Runtime        ExecutionRuntime
	Labels         map[string]string
	// Manifest is the project's checks from the base commit, if it keeps them there. It is
	// never read from the change being checked.
	Manifest []byte
}

// ValidationReport aggregates check results.
type ValidationReport struct {
	Status  ValidationStatus  `json:"status"`
	Summary string            `json:"summary"`
	Checks  []ValidationCheck `json:"checks,omitempty"`
}

// ValidationProvider runs deterministic checks; its verdict gates the workflow.
type ValidationProvider interface {
	Provider
	Validate(ctx context.Context, req ValidationRequest) (ValidationReport, error)
}

// Severity grades a notification.
type Severity string

const (
	SeverityInfo   Severity = "info"
	SeverityAction Severity = "action_required"
	SeverityError  Severity = "error"
)

// Notification tells an operator something outside the ticket conversation.
type Notification struct {
	IdempotencyKey string
	Project        string
	Subject        Subject
	Severity       Severity
	Title          string
	Body           string
}

// NotificationProvider delivers operator notifications. Delivery is idempotent
// on Notification.IdempotencyKey.
type NotificationProvider interface {
	Provider
	Notify(ctx context.Context, n Notification) error
}
