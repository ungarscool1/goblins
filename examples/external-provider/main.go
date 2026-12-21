// Command file-provider is an example of a Goblins provider that runs as a separate process. It
// keeps tickets in a JSON file, and appends notifications to one. It is a module of its own, to
// show that nothing in Goblins has to change or be rebuilt.
package main

import (
	"context"
	"slices"

	"github.com/ungarscool1/goblins/sdk/protocol"
	"github.com/ungarscool1/goblins/sdk/provider"
)

func main() {
	provider.Main(provider.Provider{Name: "file-provider", Version: "1.0.0", Open: open})
}

// settings are what an operator writes under options.settings.
type settings struct {
	// File holds the tickets, or receives the notifications.
	File string `json:"file"`
}

// webhookSecret is the name an operator gives the shared secret under options.secrets.
const webhookSecret = "WEBHOOK_SECRET" //nolint:gosec // a name, not a value

func open(_ context.Context, in protocol.InitializeParams) (provider.Handlers, error) {
	var s settings
	if err := provider.DecodeSettings(in, &s); err != nil {
		return provider.Handlers{}, err
	}
	if s.File == "" {
		return provider.Handlers{}, provider.Errorf(protocol.ErrInvalid,
			"settings.file is required")
	}
	st := &store{path: s.File}
	h := provider.Handlers{Kinds: []string{protocol.KindNotification, protocol.KindTracker,
		protocol.KindEventSource}}
	switch in.Kind {
	case protocol.KindNotification:
		h.Notify = st.notify
	case protocol.KindTracker:
		h.Capabilities = []string{protocol.CapCommentWrite, protocol.CapCommentEdit,
			protocol.CapLabels, protocol.CapTransitions, protocol.CapPermissions}
		h.GetIssue, h.ListIssues, h.ListComments = st.getIssue, st.listIssues, st.listComments
		h.PostComment, h.UpdateComment = st.postComment, st.updateComment
		h.ActorPermission, h.SetLabels = st.actorPermission, st.setLabels
		h.Transition = st.transition
	case protocol.KindEventSource:
		src := &source{store: st, containers: slices.Clone(in.Containers),
			secret: []byte(in.Secrets[webhookSecret])}
		h.Capabilities = []string{protocol.CapPoll}
		h.Poll = src.poll
		if len(src.secret) > 0 {
			h.Capabilities = append(h.Capabilities, protocol.CapWebhook)
			h.Webhook = src.webhook
		}
	}
	return h, nil
}
