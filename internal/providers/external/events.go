package external

import (
	"context"
	"slices"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// source implements core.EventSource, for tickets in an allow-list of containers.
type source struct {
	*client
	containers []string
}

// Serves implements core.ContainerScoped.
func (s *source) Serves(container string) bool { return slices.Contains(s.containers, container) }

// HandleWebhook implements core.EventSource. The provider authenticates the delivery.
func (s *source) HandleWebhook(ctx context.Context, req core.WebhookRequest) ([]core.Event,
	error) {
	if err := s.require(core.CapEventsWebhook); err != nil {
		return nil, err
	}
	in, _, err := getList[protocol.Event](ctx, s.client, protocol.MethodWebhook,
		protocol.WebhookParams{Headers: req.Headers, Body: req.Body})
	if err != nil {
		return nil, err
	}
	return s.events(protocol.MethodWebhook, in, s.containers)
}

// Poll implements core.EventSource.
func (s *source) Poll(ctx context.Context, req core.PollRequest) (core.PollResult, error) {
	var none core.PollResult
	if err := s.require(core.CapEventsPoll); err != nil {
		return none, err
	}
	if !s.Serves(req.Container) {
		return none, core.Errorf(core.KindForbidden, "external.poll",
			"%q is not in the containers of provider %q", req.Container, s.info.Name)
	}
	in, next, err := getList[protocol.Event](ctx, s.client, protocol.MethodPoll,
		protocol.PollParams{Container: req.Container, Cursor: req.Cursor, Since: req.Since})
	if err != nil {
		return none, err
	}
	if len(next) > maxCursor {
		return none, s.invalid(protocol.MethodPoll, "too long a cursor")
	}
	evs, err := s.events(protocol.MethodPoll, in, []string{req.Container})
	if err != nil {
		return none, err
	}
	return core.PollResult{Events: evs, NextCursor: next}, nil
}

func (s *source) events(method string, in []protocol.Event, containers []string) ([]core.Event,
	error) {
	out := make([]core.Event, 0, len(in))
	for _, e := range in {
		ev, err := eventFrom(e, containers)
		if err != nil {
			return nil, s.invalid(method, err.Error())
		}
		// Keys are shared by all of a project's sources, so one must not claim another's.
		ev.DedupKey = "external:" + s.info.Name + ":" + ev.DedupKey
		out = append(out, ev)
	}
	return out, nil
}
