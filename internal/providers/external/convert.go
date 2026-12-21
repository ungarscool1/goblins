package external

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// Bounds on single values. A provider's answer over one of them is refused, not cut: half a
// ticket could mean something else.
const (
	maxID     = 256
	maxTitle  = 4 << 10
	maxBody   = 1 << 20
	maxLabels = 200
	maxCursor = 4 << 10
	maxURL    = 2 << 10
)

var errOtherIssue = errors.New("it is about another issue")

// checkID accepts an identifier that is safe in keys, logs and messages.
func checkID(what, s string) error {
	if s == "" || len(s) > maxID || strings.ContainsFunc(s, unicode.IsControl) {
		return fmt.Errorf("%s must have 1 to %d characters, and no control characters", what,
			maxID)
	}
	return nil
}

func checkURL(s string) error {
	if s == "" {
		return nil
	}
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURL || (u.Scheme != "https" && u.Scheme != "http") ||
		u.Host == "" || u.User != nil || strings.ContainsAny(s, " <>\"") {
		return errors.New("url is not a plain http address")
	}
	return nil
}

func actorFrom(a protocol.Actor) (core.Actor, error) {
	if len(a.ID) > maxID || len(a.Login) > maxID ||
		strings.ContainsFunc(a.ID+a.Login, unicode.IsControl) {
		return core.Actor{}, errors.New("an actor's id or login is too long or not plain text")
	}
	out := core.Actor{ID: a.ID, Login: a.Login, Type: core.ActorUnknown}
	switch t := core.ActorType(a.Type); t {
	case core.ActorHuman, core.ActorBot:
		out.Type = t
	}
	return out, nil
}

func issueFrom(i protocol.Issue) (core.Issue, error) {
	var none core.Issue
	author, err := actorFrom(i.Author)
	if err := errors.Join(err, checkID("container", i.Ref.Container), checkID("id", i.Ref.ID),
		checkURL(i.URL)); err != nil {
		return none, err
	}
	if len(i.Title) > maxTitle || len(i.Body) > maxBody || len(i.Labels) > maxLabels {
		return none, errors.New("an issue is too large")
	}
	for _, l := range i.Labels {
		if err := checkID("label", l); err != nil {
			return none, err
		}
	}
	return core.Issue{Ref: core.IssueRef{Container: i.Ref.Container, ExternalID: i.Ref.ID},
		Title: i.Title, Body: i.Body, Open: i.Open, Labels: i.Labels, Author: author, URL: i.URL,
		CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt}, nil
}

func commentFrom(c protocol.Comment, ref core.IssueRef) (core.Comment, error) {
	author, err := actorFrom(c.Author)
	if err := errors.Join(err, checkID("comment id", c.ID)); err != nil {
		return core.Comment{}, err
	}
	if len(c.Body) > maxBody {
		return core.Comment{}, errors.New("a comment is too large")
	}
	return core.Comment{ID: c.ID, Issue: ref, Author: author, Body: c.Body,
		CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Own: c.Own}, nil
}

// issueEvents and commentEvents are all an external source may report: what happens on a pull
// request is for the SCM to say.
var (
	issueEvents = []core.EventType{core.EventIssueOpened, core.EventIssueEdited,
		core.EventIssueLabeled, core.EventIssueClosed}
	commentEvents = []core.EventType{core.EventCommentCreated, core.EventCommentEdited}
)

func eventFrom(e protocol.Event, containers []string) (core.Event, error) {
	var none core.Event
	typ := core.EventType(e.Type)
	isComment := slices.Contains(commentEvents, typ)
	if !isComment && !slices.Contains(issueEvents, typ) {
		return none, fmt.Errorf("%q is not a ticket event", clean(e.Type, 60))
	}
	actor, err := actorFrom(e.Actor)
	if err := errors.Join(err, checkID("issue id", e.Issue.ID),
		checkID("dedup_key", e.DedupKey)); err != nil {
		return none, err
	}
	if !slices.Contains(containers, e.Issue.Container) {
		return none, errors.New("an event is about a container that was not asked for")
	}
	if e.OccurredAt.IsZero() || e.OccurredAt.After(time.Now().Add(maxClockSkew)) {
		return none, errors.New("an event has no time, or one in the future")
	}
	ref := core.IssueRef{Container: e.Issue.Container, ExternalID: e.Issue.ID}
	ev := core.Event{Type: typ, DedupKey: e.DedupKey, Actor: actor, OccurredAt: e.OccurredAt,
		Subject: core.Subject{Kind: core.SubjectIssue, Container: ref.Container,
			ExternalID: ref.ExternalID}}
	if isComment {
		if e.Comment == nil {
			return none, errors.New("a comment event without its comment")
		}
		c, err := commentFrom(*e.Comment, ref)
		ev.Comment = &c
		return ev, err
	}
	if typ == core.EventIssueLabeled {
		if err := checkID("label", e.Label); err != nil {
			return none, err
		}
		ev.Label = e.Label
	}
	if e.Details == nil {
		return none, errors.New("an issue event without its issue")
	}
	iss, err := issueFrom(*e.Details)
	if err == nil && iss.Ref != ref {
		err = errOtherIssue
	}
	ev.Issue = &iss
	return ev, err
}

// maxClockSkew is how far ahead of ours a tracker's clock can be.
const maxClockSkew = 10 * time.Minute
