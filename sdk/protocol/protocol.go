// Package protocol is the wire format between Goblins and a provider running as a separate
// process: JSON-RPC 2.0, one message per line, on the provider's standard input and output.
//
// docs/external-providers.md describes it for any language. This package is what the Go SDK and
// the orchestrator share. It depends on nothing but the standard library.
package protocol

import (
	"encoding/json"
	"time"
)

// Version is the newest protocol version this package describes. It changes only when a
// conforming provider would break: see docs/adr/0012-out-of-process-providers.md.
const Version = 1

// Versions lists every version Goblins speaks, oldest first.
func Versions() []int { return []int{1} }

// Limits on what is exchanged. A provider reads messages up to MaxRequestBytes, and is killed for
// writing one over MaxMessageBytes.
const (
	MaxRequestBytes = 16 << 20
	MaxMessageBytes = 8 << 20
	// MaxItems and MaxStreamBytes bound one call's list, over all its partial messages.
	MaxItems       = 10_000
	MaxStreamBytes = 32 << 20
)

// Methods the orchestrator calls. MethodCancel is a notification: it has no answer.
const (
	MethodInitialize = "initialize"
	MethodPing       = "ping"
	MethodCancel     = "cancel"

	MethodNotify = "notification.notify"

	MethodGetIssue        = "tracker.get_issue"
	MethodListIssues      = "tracker.list_issues"
	MethodListComments    = "tracker.list_comments"
	MethodPostComment     = "tracker.post_comment"
	MethodUpdateComment   = "tracker.update_comment"
	MethodActorPermission = "tracker.actor_permission"
	MethodSetLabels       = "tracker.set_labels"
	MethodTransition      = "tracker.transition"

	MethodPoll    = "events.poll"
	MethodWebhook = "events.webhook"
)

// MethodPartial is the one notification a provider sends: some items of a list being answered.
const MethodPartial = "partial"

// Kinds of provider that can run out of process.
const (
	KindNotification = "notification"
	KindTracker      = "tracker"
	KindEventSource  = "event_source"
)

// Message is any JSON-RPC message. A request has ID and Method, a notification only Method, and
// a response ID and either Result or Error.
type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      *int64          `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *Error          `json:"error,omitempty"`
}

// JSON-RPC error codes. CodeProvider is for everything a provider reports; Data.Kind says what.
const (
	CodeParse          = -32700
	CodeInvalidRequest = -32600
	CodeMethodNotFound = -32601
	CodeInvalidParams  = -32602
	CodeProvider       = -32000
)

// Error is a JSON-RPC error.
type Error struct {
	Code    int        `json:"code"`
	Message string     `json:"message"`
	Data    *ErrorData `json:"data,omitempty"`
}

// ErrorData classifies an error, so that Goblins knows whether to retry, wait or ask a person.
type ErrorData struct {
	// Kind is one of the Err constants.
	Kind string `json:"kind"`
	// RetryAt is when the cause is known to end.
	RetryAt *time.Time `json:"retry_at,omitempty"`
	// ProtocolVersions names what the provider speaks, when it refuses all that were offered.
	ProtocolVersions []int `json:"protocol_versions,omitempty"`
}

// Error kinds.
const (
	ErrInternal     = "internal"
	ErrInvalid      = "invalid"
	ErrNotFound     = "not_found"
	ErrConflict     = "conflict"
	ErrUnauthorized = "unauthorized"
	ErrForbidden    = "forbidden"
	ErrUnsupported  = "unsupported"
	ErrTransient    = "transient"
	ErrAuthRequired = "auth_required"
	ErrRateLimited  = "rate_limited"
	ErrTimeout      = "timeout"
)

// InitializeParams is the first request. ProtocolVersions never changes shape, so any two
// versions can tell that they do not match.
type InitializeParams struct {
	ProtocolVersions []int  `json:"protocol_versions"`
	Kind             string `json:"kind"`
	// Instance is the name the operator gave this provider in the configuration.
	Instance string `json:"instance"`
	// Settings are the operator's, passed on as they are.
	Settings json.RawMessage `json:"settings,omitempty"`
	// Secrets are the credentials the operator gave this instance. Never log them.
	Secrets map[string]string `json:"secrets,omitempty"`
	// Containers are the only places, such as projects, that calls will be about.
	Containers []string `json:"containers,omitempty"`
	// Allowed are the capabilities the operator permits. Nothing else will be called.
	Allowed []string `json:"allowed,omitempty"`
}

// InitializeResult says what the provider is and offers.
type InitializeResult struct {
	ProtocolVersion int      `json:"protocol_version"`
	Name            string   `json:"name"`
	Version         string   `json:"version,omitempty"`
	Kinds           []string `json:"kinds"`
	Capabilities    []string `json:"capabilities,omitempty"`
}

// CancelParams names a call whose answer is no longer wanted. It must still be answered, soon.
type CancelParams struct {
	ID int64 `json:"id"`
}

// PartialParams carries items of the list that call ID will answer with.
type PartialParams struct {
	ID    int64             `json:"id"`
	Items []json.RawMessage `json:"items"`
}

// ListResult answers every method that returns a list. Its items follow the partial ones.
type ListResult struct {
	Items []json.RawMessage `json:"items,omitempty"`
	// NextCursor is for events.poll: where the next poll continues.
	NextCursor string `json:"next_cursor,omitempty"`
}
