package driver

import (
	"encoding/json/jsontext"
	"net/http"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

// update is the parts of a session/update that matter here. Its kind says which are set.
type update struct {
	Kind      string         `json:"sessionUpdate"`
	MessageID string         `json:"messageId"`
	Content   jsontext.Value `json:"content"`
	CallID    string         `json:"toolCallId"`
	Tool      string         `json:"name"`
	Options   []option       `json:"configOptions"`
	Meta      struct {
		Retry *struct {
			Error struct {
				Type         string  `json:"type"`
				Status       int     `json:"status"`
				RetryAfterMs float64 `json:"retryAfterMs"`
			} `json:"error"`
		} `json:"opencode/retry"`
	} `json:"_meta"`
}

// rateLimited is the first sign of a rate limit. OpenCode would wait for up to 15 minutes, while
// Goblins can pause the task and give its place to another.
type rateLimited struct{ failure }

func (rateLimited) Error() string { return "the provider limits the rate" }

func (s *session) update(sessionID string, u update) error {
	switch u.Kind {
	case "agent_message_chunk":
		if sessionID != s.id {
			return nil
		}
		return s.chunk(u)
	case "tool_call":
		return s.toolCall(u)
	case "tool_call_update":
		if !s.calls[u.CallID] {
			return forbid("unknown", "OpenCode ran a tool without saying which")
		}
	case "config_option_update":
		return s.checkOptions(u.Options)
	case "session_info_update":
		if r := u.Meta.Retry; r != nil &&
			(r.Error.Status == http.StatusTooManyRequests || r.Error.Type == rateLimit) {
			return rateLimited{failure{Name: r.Error.Type, Status: r.Error.Status,
				RetryAfterMs: r.Error.RetryAfterMs}}
		}
	}
	return nil
}

func (s *session) chunk(u update) error {
	var content struct {
		Text string `json:"text"`
	}
	if err := decode(u.Content, &content); err != nil {
		return core.Errorf(core.KindInternal, op, "OpenCode sent text that is not valid: %v", err)
	}
	if u.MessageID != s.messageID {
		if err := s.endMessage(); err != nil {
			return err
		}
		s.messageID = u.MessageID
	}
	if s.text.Len()+len(content.Text) > maxText {
		return core.Errorf(core.KindInternal, op, "the model wrote more than %d MiB", maxText>>20)
	}
	s.text.WriteString(content.Text)
	return nil
}

// endMessage prints the message received so far as one event. Printing each part would split a
// run token over two of them, where nothing could recognize it.
func (s *session) endMessage() error {
	if s.text.Len() == 0 {
		return nil
	}
	s.last = s.text.String()
	s.text.Reset()
	return s.events.print(opencode.Event{Type: opencode.EventText, Text: s.last})
}

// toolCall discards the run if the tool is not one of the role's. OpenCode announces a call to a
// tool it does not have too, so a model that makes a name up also ends the run.
func (s *session) toolCall(u update) error {
	if err := s.endMessage(); err != nil {
		return err
	}
	if !s.allowed[u.Tool] {
		return forbid(u.Tool, "OpenCode called the tool %q, which this run may not use", u.Tool)
	}
	if len(s.calls) >= maxCalls {
		return core.Errorf(core.KindInternal, op, "the run called more than %d tools", maxCalls)
	}
	s.calls[u.CallID] = true
	return s.events.print(opencode.Event{Type: opencode.EventTool, Tool: u.Tool})
}
