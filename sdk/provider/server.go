package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/ungarscool1/goblins/sdk/protocol"
)

// chunkBytes is how much of a list goes in one message.
const chunkBytes = 1 << 20

type server struct {
	p Provider
	h Handlers

	wmu sync.Mutex
	out io.Writer

	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[int64]context.CancelFunc
	open    bool
}

func (s *server) loop(ctx context.Context, in io.Reader) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64<<10), protocol.MaxRequestBytes+1)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var m protocol.Message
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			return fmt.Errorf("unreadable message: %w", err)
		}
		if err := s.receive(ctx, m); err != nil {
			return err
		}
	}
	return sc.Err()
}

func (s *server) receive(ctx context.Context, m protocol.Message) error {
	switch {
	case m.Method == protocol.MethodCancel:
		var c protocol.CancelParams
		if err := json.Unmarshal(m.Params, &c); err == nil {
			s.cancel(c.ID)
		}
		return nil
	case m.ID == nil:
		return nil // a notification from a later protocol
	case m.Method == protocol.MethodPing:
		return s.reply(*m.ID, struct{}{}, nil)
	case m.Method == protocol.MethodInitialize:
		res, err := s.initialize(ctx, m.Params)
		return s.reply(*m.ID, res, err)
	case !s.open:
		return s.reply(*m.ID, nil, Errorf(protocol.ErrInvalid, "initialize comes first"))
	}
	cctx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.running[*m.ID] = cancel
	s.mu.Unlock()
	s.wg.Go(func() {
		defer s.cancel(*m.ID)
		res, err := s.dispatch(cctx, *m.ID, m)
		if err := s.reply(*m.ID, res, err); err != nil {
			fmt.Fprintln(os.Stderr, "cannot answer:", err)
		}
	})
	return nil
}

func (s *server) cancel(id int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.running[id]; ok {
		c()
		delete(s.running, id)
	}
}

// versionError refuses every version that was offered.
type versionError struct{ offered []int }

func (e versionError) Error() string {
	return fmt.Sprintf("this provider speaks protocol versions %v, not %v", protocol.Versions(),
		e.offered)
}

func (s *server) initialize(ctx context.Context, raw json.RawMessage) (any, error) {
	if s.open {
		return nil, Errorf(protocol.ErrInvalid, "already initialized")
	}
	var in protocol.InitializeParams
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, Errorf(protocol.ErrInvalid, "unreadable initialize: %s", err)
	}
	version := 0
	for _, v := range protocol.Versions() {
		if slices.Contains(in.ProtocolVersions, v) {
			version = v
		}
	}
	if version == 0 {
		return nil, versionError{offered: in.ProtocolVersions}
	}
	h, err := s.p.Open(ctx, in)
	if err != nil {
		return nil, err
	}
	s.h, s.open = h, true
	return protocol.InitializeResult{ProtocolVersion: version, Name: s.p.Name,
		Version: s.p.Version, Kinds: h.Kinds, Capabilities: h.Capabilities}, nil
}

func (s *server) reply(id int64, result any, err error) error {
	m := protocol.Message{ID: &id}
	if err != nil {
		m.Error = wireError(err)
		return s.write(m)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	m.Result = raw
	return s.write(m)
}

func wireError(err error) *protocol.Error {
	var v versionError
	if errors.As(err, &v) {
		return &protocol.Error{Code: protocol.CodeProvider, Message: v.Error(),
			Data: &protocol.ErrorData{Kind: protocol.ErrUnsupported,
				ProtocolVersions: protocol.Versions()}}
	}
	var e *Error
	if !errors.As(err, &e) {
		fmt.Fprintln(os.Stderr, "internal error:", err)
		e = &Error{Kind: protocol.ErrInternal, Message: "internal error"}
	}
	d := &protocol.ErrorData{Kind: e.Kind}
	if !e.RetryAt.IsZero() {
		d.RetryAt = &e.RetryAt
	}
	return &protocol.Error{Code: protocol.CodeProvider, Message: e.Message, Data: d}
}

func (s *server) write(m protocol.Message) error {
	m.JSONRPC = "2.0"
	line, err := json.Marshal(m)
	if err != nil {
		return err
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_, err = s.out.Write(append(line, '\n'))
	return err
}

func (s *server) dispatch(ctx context.Context, id int64, m protocol.Message) (any, error) {
	h := s.h
	switch m.Method {
	case protocol.MethodNotify:
		return call(ctx, m, noResult(h.Notify))
	case protocol.MethodGetIssue:
		if h.GetIssue == nil {
			return nil, missing(m)
		}
		return call(ctx, m, func(ctx context.Context, p protocol.IssueParams) (any, error) {
			return h.GetIssue(ctx, p.Issue)
		})
	case protocol.MethodListIssues:
		return list(ctx, s, id, m, h.ListIssues)
	case protocol.MethodListComments:
		return list(ctx, s, id, m, h.ListComments)
	case protocol.MethodPostComment:
		return call(ctx, m, h.PostComment)
	case protocol.MethodUpdateComment:
		return call(ctx, m, h.UpdateComment)
	case protocol.MethodActorPermission:
		if h.ActorPermission == nil {
			return nil, missing(m)
		}
		return call(ctx, m, func(ctx context.Context, p protocol.PermissionParams) (any, error) {
			perm, err := h.ActorPermission(ctx, p)
			return protocol.PermissionResult{Permission: perm}, err
		})
	case protocol.MethodSetLabels:
		return call(ctx, m, noResult(h.SetLabels))
	case protocol.MethodTransition:
		return call(ctx, m, noResult(h.Transition))
	case protocol.MethodWebhook:
		return list(ctx, s, id, m, h.Webhook)
	case protocol.MethodPoll:
		return s.poll(ctx, id, m)
	}
	return nil, missing(m)
}

func (s *server) poll(ctx context.Context, id int64, m protocol.Message) (any, error) {
	if s.h.Poll == nil {
		return nil, missing(m)
	}
	var next string
	res, err := list(ctx, s, id, m,
		func(ctx context.Context, p protocol.PollParams) (evs []protocol.Event, err error) {
			evs, next, err = s.h.Poll(ctx, p)
			return evs, err
		})
	res.NextCursor = next
	return res, err
}

func missing(m protocol.Message) error {
	return Errorf(protocol.ErrUnsupported, "%s is not supported", m.Method)
}

func call[P, R any](ctx context.Context, m protocol.Message,
	f func(context.Context, P) (R, error)) (any, error) {
	if f == nil {
		return nil, missing(m)
	}
	var p P
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return nil, Errorf(protocol.ErrInvalid, "unreadable parameters of %s", m.Method)
	}
	return f(ctx, p)
}

func noResult[P any](f func(context.Context, P) error) func(context.Context, P) (struct{}, error) {
	if f == nil {
		return nil
	}
	return func(ctx context.Context, p P) (struct{}, error) { return struct{}{}, f(ctx, p) }
}

// list answers with a list, sending it in pieces when it is long.
func list[P, T any](ctx context.Context, s *server, id int64, m protocol.Message,
	f func(context.Context, P) ([]T, error)) (protocol.ListResult, error) {
	var out protocol.ListResult
	if f == nil {
		return out, missing(m)
	}
	var p P
	if err := json.Unmarshal(m.Params, &p); err != nil {
		return out, Errorf(protocol.ErrInvalid, "unreadable parameters of %s", m.Method)
	}
	items, err := f(ctx, p)
	if err != nil {
		return out, err
	}
	size := 0
	for _, item := range items {
		raw, err := json.Marshal(item)
		if err != nil {
			return out, err
		}
		if size+len(raw) > chunkBytes && len(out.Items) > 0 {
			if err := s.partial(id, out.Items); err != nil {
				return out, err
			}
			out.Items, size = nil, 0
		}
		out.Items, size = append(out.Items, raw), size+len(raw)
	}
	return out, nil
}

func (s *server) partial(id int64, items []json.RawMessage) error {
	raw, err := json.Marshal(protocol.PartialParams{ID: id, Items: items})
	if err != nil {
		return err
	}
	return s.write(protocol.Message{Method: protocol.MethodPartial, Params: raw})
}

func decodeStrict(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(out)
}
