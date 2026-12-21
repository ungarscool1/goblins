package main

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/ungarscool1/goblins/sdk/protocol"
	"github.com/ungarscool1/goblins/sdk/provider"
)

// state is the file. One process at a time may write to it.
type state struct {
	Issues   []protocol.Issue `json:"issues,omitempty"`
	Comments []storedComment  `json:"comments,omitempty"`
	// Permissions maps a login to its permission.
	Permissions   map[string]string       `json:"permissions,omitempty"`
	Notifications []protocol.Notification `json:"notifications,omitempty"`
}

type storedComment struct {
	protocol.Comment
	Issue protocol.IssueRef `json:"issue"`
	// Key makes posting idempotent: it is stored in the same write as the comment.
	Key string `json:"key,omitempty"`
}

var bot = protocol.Actor{ID: "goblins", Login: "goblins", Type: protocol.ActorBot}

type store struct {
	path string
	mu   sync.Mutex
}

func (s *store) read() (state, error) {
	var st state
	data, err := os.ReadFile(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, provider.Errorf(protocol.ErrTransient, "the file cannot be read")
	}
	if err := json.Unmarshal(data, &st); err != nil {
		return st, provider.Errorf(protocol.ErrInvalid, "the file is not valid JSON")
	}
	return st, nil
}

// update changes the file as a whole or not at all.
func (s *store) update(change func(*state) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.read()
	if err != nil {
		return err
	}
	if err := change(&st); err != nil {
		return err
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".file-provider-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.Write(data)
	if err := errors.Join(err, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}

func (s *store) notify(_ context.Context, n protocol.Notification) error {
	return s.update(func(st *state) error {
		if !slices.ContainsFunc(st.Notifications, func(o protocol.Notification) bool {
			return n.IdempotencyKey != "" && o.IdempotencyKey == n.IdempotencyKey
		}) {
			st.Notifications = append(st.Notifications, n)
		}
		return nil
	})
}

func (st *state) issue(ref protocol.IssueRef) (*protocol.Issue, error) {
	for i := range st.Issues {
		if st.Issues[i].Ref == ref {
			return &st.Issues[i], nil
		}
	}
	return nil, provider.Errorf(protocol.ErrNotFound, "no such ticket")
}

func (s *store) getIssue(_ context.Context, ref protocol.IssueRef) (protocol.Issue, error) {
	st, err := s.read()
	if err != nil {
		return protocol.Issue{}, err
	}
	iss, err := st.issue(ref)
	if err != nil {
		return protocol.Issue{}, err
	}
	return *iss, nil
}

func (s *store) listIssues(_ context.Context, q protocol.ListIssuesParams) ([]protocol.Issue,
	error) {
	st, err := s.read()
	if err != nil {
		return nil, err
	}
	var out []protocol.Issue
	for _, i := range st.Issues {
		if i.Ref.Container != q.Container || (q.OpenOnly && !i.Open) ||
			i.UpdatedAt.Before(q.UpdatedSince) {
			continue
		}
		out = append(out, i)
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, nil
}

func (s *store) listComments(_ context.Context, p protocol.ListCommentsParams) (
	[]protocol.Comment, error) {
	st, err := s.read()
	if err != nil {
		return nil, err
	}
	var out []protocol.Comment
	for _, c := range st.Comments {
		if c.Issue == p.Issue && !c.UpdatedAt.Before(p.Since) {
			out = append(out, c.Comment)
		}
	}
	return out, nil
}

func (s *store) postComment(_ context.Context, p protocol.CommentParams) (protocol.Comment,
	error) {
	var out protocol.Comment
	err := s.update(func(st *state) error {
		if _, err := st.issue(p.Issue); err != nil {
			return err
		}
		for _, c := range st.Comments {
			if p.IdempotencyKey != "" && c.Key == p.IdempotencyKey && c.Issue == p.Issue {
				out = c.Comment
				return nil
			}
		}
		now := time.Now().UTC()
		out = protocol.Comment{ID: "c" + strconv.Itoa(len(st.Comments)+1), Author: bot,
			Body: p.Body, CreatedAt: now, UpdatedAt: now, Own: true}
		st.Comments = append(st.Comments, storedComment{Comment: out, Issue: p.Issue,
			Key: p.IdempotencyKey})
		return nil
	})
	return out, err
}

func (s *store) updateComment(_ context.Context, p protocol.CommentParams) (protocol.Comment,
	error) {
	var out protocol.Comment
	err := s.update(func(st *state) error {
		i := slices.IndexFunc(st.Comments, func(c storedComment) bool {
			return c.ID == p.CommentID && c.Issue == p.Issue
		})
		if i < 0 {
			return provider.Errorf(protocol.ErrNotFound, "no such comment")
		}
		c := &st.Comments[i]
		if !c.Own {
			return provider.Errorf(protocol.ErrForbidden, "the comment is someone else's")
		}
		if c.Body != p.Body {
			c.Body, c.UpdatedAt = p.Body, time.Now().UTC()
		}
		out = c.Comment
		return nil
	})
	return out, err
}

func (s *store) actorPermission(_ context.Context, p protocol.PermissionParams) (string, error) {
	st, err := s.read()
	if err != nil {
		return "", err
	}
	if perm, ok := st.Permissions[p.Actor.Login]; ok {
		return perm, nil
	}
	return protocol.PermissionNone, nil
}

func (s *store) setLabels(_ context.Context, p protocol.LabelsParams) error {
	return s.update(func(st *state) error {
		iss, err := st.issue(p.Issue)
		if err != nil {
			return err
		}
		iss.Labels = slices.DeleteFunc(iss.Labels, func(l string) bool {
			return slices.Contains(p.Remove, l) || slices.Contains(p.Add, l)
		})
		iss.Labels = append(iss.Labels, p.Add...)
		return nil
	})
}

func (s *store) transition(_ context.Context, p protocol.TransitionParams) error {
	return s.update(func(st *state) error {
		iss, err := st.issue(p.Issue)
		if err != nil {
			return err
		}
		switch p.Status {
		case "open", "closed":
			iss.Open = p.Status == "open"
			return nil
		}
		return provider.Errorf(protocol.ErrInvalid, "a ticket is open or closed")
	})
}
