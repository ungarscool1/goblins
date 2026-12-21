package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/sdk/protocol"
	"github.com/ungarscool1/goblins/sdk/provider"
)

// source reports new tickets and comments, by polling the file or when told by a webhook.
type source struct {
	store      *store
	containers []string
	secret     []byte
}

// poll reports what was created since the cursor, which is a time. What happened at that very
// time is reported again: its key is the same, so Goblins ignores it.
func (s *source) poll(_ context.Context, p protocol.PollParams) ([]protocol.Event, string,
	error) {
	since := p.Since
	if p.Cursor != "" {
		t, err := time.Parse(time.RFC3339Nano, p.Cursor)
		if err != nil {
			return nil, "", provider.Errorf(protocol.ErrInvalid, "unreadable cursor")
		}
		since = t
	}
	st, err := s.store.read()
	if err != nil {
		return nil, "", err
	}
	var out []protocol.Event
	latest := since
	add := func(e protocol.Event) {
		if e.Issue.Container != p.Container || e.OccurredAt.Before(since) {
			return
		}
		out = append(out, e)
		if e.OccurredAt.After(latest) {
			latest = e.OccurredAt
		}
	}
	for _, i := range st.Issues {
		add(opened(i))
	}
	for _, c := range st.Comments {
		add(protocol.Event{Type: protocol.EventCommentCreated, Issue: c.Issue,
			DedupKey: c.Issue.Container + ":comment:" + c.ID, Actor: c.Author,
			OccurredAt: c.CreatedAt, Comment: &c.Comment})
	}
	return out, latest.UTC().Format(time.RFC3339Nano), nil
}

func opened(i protocol.Issue) protocol.Event {
	return protocol.Event{Type: protocol.EventIssueOpened, Issue: i.Ref, Actor: i.Author,
		DedupKey:   i.Ref.Container + ":issue:" + i.Ref.ID + ":opened",
		OccurredAt: i.CreatedAt, Details: &i}
}

// webhook takes a reference to a new ticket, signed with the shared secret. The signature is
// checked first, and the ticket is read from the file rather than from the delivery.
func (s *source) webhook(ctx context.Context, p protocol.WebhookParams) ([]protocol.Event,
	error) {
	mac := hmac.New(sha256.New, s.secret)
	mac.Write(p.Body)
	got, err := hex.DecodeString(http.Header(p.Headers).Get("X-Signature"))
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return nil, provider.Errorf(protocol.ErrUnauthorized, "invalid signature")
	}
	var ref protocol.IssueRef
	if err := json.Unmarshal(p.Body, &ref); err != nil {
		return nil, provider.Errorf(protocol.ErrInvalid, "unreadable delivery")
	}
	if !slices.Contains(s.containers, ref.Container) {
		return nil, nil
	}
	iss, err := s.store.getIssue(ctx, ref)
	if err != nil {
		return nil, err
	}
	return []protocol.Event{opened(iss)}, nil
}
