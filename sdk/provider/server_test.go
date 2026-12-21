package provider_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/sdk/protocol"
	"github.com/ungarscool1/goblins/sdk/provider"
)

type session struct {
	t    *testing.T
	in   *io.PipeWriter
	out  *bufio.Scanner
	done chan error
}

func serve(t *testing.T, h provider.Handlers) *session {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	s := &session{t: t, in: inW, out: bufio.NewScanner(outR), done: make(chan error, 1)}
	s.out.Buffer(nil, protocol.MaxMessageBytes)
	p := provider.Provider{Name: "p", Open: func(context.Context, protocol.InitializeParams) (
		provider.Handlers, error) {
		return h, nil
	}}
	go func() {
		s.done <- provider.Serve(context.Background(), p, inR, outW)
		_ = outW.Close()
	}()
	t.Cleanup(func() { _ = inW.Close(); _ = outR.Close() })
	return s
}

func (s *session) send(line string) {
	s.t.Helper()
	if _, err := io.WriteString(s.in, line+"\n"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *session) receive() protocol.Message {
	s.t.Helper()
	if !s.out.Scan() {
		s.t.Fatalf("no answer: %v", s.out.Err())
	}
	var m protocol.Message
	if err := json.Unmarshal(s.out.Bytes(), &m); err != nil || m.JSONRPC != "2.0" {
		s.t.Fatalf("%v: %s", err, s.out.Bytes())
	}
	return m
}

func (s *session) initialize() {
	s.t.Helper()
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_versions":[1,2]}}`)
	if m := s.receive(); m.Error != nil {
		s.t.Fatalf("initialize: %+v", m.Error)
	}
}

func TestVersionsAreNegotiated(t *testing.T) {
	s := serve(t, provider.Handlers{})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_versions":[5]}}`)
	if m := s.receive(); m.Error == nil || m.Error.Data.Kind != protocol.ErrUnsupported ||
		len(m.Error.Data.ProtocolVersions) == 0 {
		t.Fatalf("answer = %+v", m)
	}
	s.initialize()
}

func TestCallsBeforeInitializeAreRefused(t *testing.T) {
	s := serve(t, provider.Handlers{})
	s.send(`{"jsonrpc":"2.0","id":1,"method":"tracker.get_issue","params":{}}`)
	if m := s.receive(); m.Error == nil || m.Error.Data.Kind != protocol.ErrInvalid {
		t.Fatalf("answer = %+v", m)
	}
}

func TestErrors(t *testing.T) {
	s := serve(t, provider.Handlers{
		Notify: func(context.Context, protocol.Notification) error {
			return errors.New("password hunter2 was refused")
		},
		GetIssue: func(context.Context, protocol.IssueRef) (protocol.Issue, error) {
			return protocol.Issue{}, provider.Errorf(protocol.ErrNotFound, "no ticket")
		}})
	s.initialize()
	for _, c := range []struct{ method, kind, message string }{
		{"notification.notify", protocol.ErrInternal, "internal error"},
		{"tracker.get_issue", protocol.ErrNotFound, "no ticket"},
		{"tracker.transition", protocol.ErrUnsupported, "tracker.transition is not supported"},
		{"later.method", protocol.ErrUnsupported, "later.method is not supported"},
	} {
		s.send(`{"jsonrpc":"2.0","id":2,"method":"` + c.method + `","params":{}}`)
		if m := s.receive(); m.Error == nil || m.Error.Data.Kind != c.kind ||
			m.Error.Message != c.message {
			t.Fatalf("%s: %+v", c.method, m.Error)
		}
	}
}

func TestCancelAndPingWhileACallRuns(t *testing.T) {
	s := serve(t, provider.Handlers{
		Notify: func(ctx context.Context, _ protocol.Notification) error {
			<-ctx.Done()
			return provider.Errorf(protocol.ErrTransient, "stopped")
		}})
	s.initialize()
	s.send(`{"jsonrpc":"2.0","id":2,"method":"notification.notify","params":{}}`)
	s.send(`{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	if m := s.receive(); *m.ID != 3 {
		t.Fatalf("answer = %+v", m)
	}
	s.send(`{"jsonrpc":"2.0","method":"cancel","params":{"id":2}}`)
	if m := s.receive(); *m.ID != 2 || m.Error == nil {
		t.Fatalf("answer = %+v", m)
	}
	// The end of input ends everything, calls included.
	s.send(`{"jsonrpc":"2.0","id":4,"method":"notification.notify","params":{}}`)
	_ = s.in.Close()
	s.receive()
	select {
	case err := <-s.done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("still serving after its input ended")
	}
}

func TestLongListsAreSentInParts(t *testing.T) {
	s := serve(t, provider.Handlers{
		ListComments: func(context.Context, protocol.ListCommentsParams) ([]protocol.Comment,
			error) {
			return []protocol.Comment{{ID: "1", Body: strings.Repeat("a", 800<<10)},
				{ID: "2", Body: strings.Repeat("b", 800<<10)}, {ID: "3"}}, nil
		}})
	s.initialize()
	s.send(`{"jsonrpc":"2.0","id":2,"method":"tracker.list_comments","params":{}}`)
	first := s.receive()
	var p protocol.PartialParams
	if err := json.Unmarshal(first.Params, &p); err != nil || first.ID != nil ||
		first.Method != protocol.MethodPartial || p.ID != 2 || len(p.Items) != 1 {
		t.Fatalf("first message: %s for %d with %d items, %v", first.Method, p.ID, len(p.Items), err)
	}
	var last protocol.ListResult
	if m := s.receive(); json.Unmarshal(m.Result, &last) != nil || len(last.Items) != 2 {
		t.Fatalf("last message has %d items", len(last.Items))
	}
}
