// Package opencode is what the driver in the OpenCode image and the orchestrator agree on: the
// events a run prints. See docs/opencode.md.
package opencode

import (
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// Version is the only OpenCode release the driver accepts, and the one the image installs.
const Version = "2.6.6"

// EventType says what an Event reports.
type EventType string

const (
	// EventSession comes once, as soon as the session can be resumed.
	EventSession EventType = "session"
	// EventText is one whole message of the model.
	EventText EventType = "text"
	// EventTool is a tool the model called.
	EventTool EventType = "tool"
	// EventResult and EventError are last: a run prints exactly one of the two, unless it is
	// killed.
	EventResult EventType = "result"
	EventError  EventType = "error"
)

// Event is one line of a run's output, in JSON.
type Event struct {
	Type      EventType `json:"type"`
	SessionID string    `json:"session_id,omitempty"`
	Tool      string    `json:"tool,omitempty"`
	// Text is a message, and in a result the last one.
	Text string `json:"text,omitempty"`

	// The rest is only in errors.
	Kind    core.ErrorKind `json:"kind,omitempty"`
	Message string         `json:"message,omitempty"`
	// Action is what OpenCode tried to do that the policy does not allow.
	Action string `json:"action,omitempty"`
	// RetryAt is when a limit ends, if the provider said so.
	RetryAt *time.Time `json:"retry_at,omitempty"`
}
