package core

import (
	"context"
	"time"
)

// SecurityCapability is a kind of security review an account may, or may not, be able to use.
// They are told apart because having one says nothing about having another.
type SecurityCapability string

const (
	// SecurityStandardReview is a general code review, which any reviewer can already do.
	SecurityStandardReview SecurityCapability = "standard-review"
	// SecurityService is a vendor's dedicated security review.
	SecurityService SecurityCapability = "security-service"
	// SecurityTrustedAccess is a review under a vendor's program for approved defenders.
	SecurityTrustedAccess SecurityCapability = "trusted-access"
)

// CapReviewSecurity marks a provider that implements SecurityReviewer.
const CapReviewSecurity Capability = "review.security"

// EntitlementState says whether an account may use a capability.
type EntitlementState string

const (
	EntitlementAvailable   EntitlementState = "available"
	EntitlementUnavailable EntitlementState = "unavailable"
	// EntitlementUnknown is never treated as available.
	EntitlementUnknown EntitlementState = "unknown"
	// EntitlementNeedsPerson means that a person has to authenticate again first.
	EntitlementNeedsPerson EntitlementState = "needs-person"
)

// Entitlement is what an account may do with one capability.
type Entitlement struct {
	Capability SecurityCapability
	State      EntitlementState
	// Unattended says the capability may run with nobody there. Being available does not imply
	// it: a login or an approval given to a person is not one given to automation.
	Unattended bool
	// Reason says why not, or what a person has to do.
	Reason string
}

// SecurityRequest asks for a defensive audit of one exact commit.
type SecurityRequest struct {
	ReviewRequest
	// Capability is the only one that may be used.
	Capability SecurityCapability
	// Areas are the high-risk areas the change touches.
	Areas []string
	// Rules bound the audit, and have to reach whatever model does it.
	Rules string
}

// SecurityReport is what an audit returned.
type SecurityReport struct {
	// Capability is the one that did the work, which may differ from what was asked.
	Capability SecurityCapability
	// Data is a report in the schema docs/security-review.md describes. It is untrusted, and
	// checked by whoever asked.
	Data  []byte
	Usage AgentUsage
}

// SecurityReviewer audits high-risk changes. Neither method may log in, answer a request to
// authenticate, or use a capability other than the one asked for.
type SecurityReviewer interface {
	Provider
	// Entitlements reports what the account may use now. It starts no review and costs nothing.
	Entitlements(ctx context.Context, runtime ExecutionRuntime) ([]Entitlement, error)
	// Audit reads the code of one commit. It changes nothing and contacts no live system. An
	// error of KindAuthRequired means that a person has to authenticate. A provider that is paid
	// per use should answer a repeated IdempotencyKey with the report it already has.
	Audit(ctx context.Context, req SecurityRequest) (SecurityReport, error)
}

// SecurityFinding is one problem an audit raised, after its report was checked.
type SecurityFinding struct {
	Title      string           `json:"title"`
	Severity   ReviewSeverity   `json:"severity"`
	Confidence ReviewConfidence `json:"confidence"`
	Path       string           `json:"path"`
	Line       int              `json:"line,omitempty"`
	Impact     string           `json:"impact"`
	Evidence   string           `json:"evidence"`
	// Test is a test case that would show the problem, and its fix.
	Test string `json:"test"`
}

// SecurityStatus is how the security review of one commit ended.
type SecurityStatus string

const (
	SecurityCompleted SecurityStatus = "completed"
	// SecurityNotNeeded means the change touches no high-risk area.
	SecurityNotNeeded SecurityStatus = "not-needed"
	// SecuritySkipped means an optional review could not be done.
	SecuritySkipped SecurityStatus = "skipped"
	// SecurityBlocked means a required review could not be done.
	SecurityBlocked SecurityStatus = "blocked"
	// SecurityNeedsPerson means that a person has to authenticate before it can be done.
	SecurityNeedsPerson SecurityStatus = "needs-person"
)

// SecurityRecord is what a task remembers of its security review.
type SecurityRecord struct {
	SHA        string             `json:"sha"`
	Status     SecurityStatus     `json:"status"`
	Provider   string             `json:"provider,omitempty"`
	Capability SecurityCapability `json:"capability,omitempty"`
	Reason     string             `json:"reason,omitempty"`
	Areas      []string           `json:"areas,omitempty"`
	Findings   []SecurityFinding  `json:"findings,omitempty"`
	// Unreadable counts findings that could not be used, or did not fit.
	Unreadable int `json:"unreadable,omitempty"`
	// Partial means that the audit did not cover the whole change.
	Partial bool `json:"partial,omitempty"`
	// SensitiveSHA is the last commit an audit raised something sensitive on. It outlives that
	// commit: a later audit staying silent does not prove that the problem is gone.
	SensitiveSHA string    `json:"sensitive_sha,omitempty"`
	At           time.Time `json:"at,omitzero"`
}

// Stops says that the change goes no further until a person has done something.
func (r *SecurityRecord) Stops() bool {
	return r != nil && (r.Status == SecurityBlocked || r.Status == SecurityNeedsPerson)
}
