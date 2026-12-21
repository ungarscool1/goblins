// Package provider helps write a Goblins provider that runs as a separate process. Fill in a
// Provider with the functions you support and call Main.
//
//	func main() {
//		provider.Main(provider.Provider{
//			Name: "pager",
//			Open: open, // reads the settings and secrets
//		})
//	}
//
// See docs/external-providers.md, and examples/external-provider for a complete one.
package provider

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/ungarscool1/goblins/sdk/protocol"
)

// Provider describes a program. Open is called once, with what the operator configured.
type Provider struct {
	Name    string
	Version string
	Open    func(ctx context.Context, in protocol.InitializeParams) (Handlers, error)
}

// Handlers are the operations of one instance. Leave out those it does not support. They can be
// called concurrently, and should stop when their context is cancelled.
type Handlers struct {
	// Kinds are the provider kinds these handlers serve.
	Kinds []string
	// Capabilities are the optional features offered, among the protocol.Cap constants.
	Capabilities []string

	Notify func(context.Context, protocol.Notification) error

	GetIssue      func(context.Context, protocol.IssueRef) (protocol.Issue, error)
	ListIssues    func(context.Context, protocol.ListIssuesParams) ([]protocol.Issue, error)
	ListComments  func(context.Context, protocol.ListCommentsParams) ([]protocol.Comment, error)
	PostComment   func(context.Context, protocol.CommentParams) (protocol.Comment, error)
	UpdateComment func(context.Context, protocol.CommentParams) (protocol.Comment, error)
	// ActorPermission returns one of the protocol.Permission constants.
	ActorPermission func(context.Context, protocol.PermissionParams) (string, error)
	SetLabels       func(context.Context, protocol.LabelsParams) error
	Transition      func(context.Context, protocol.TransitionParams) error

	// Poll returns events and the cursor the next poll continues from.
	Poll    func(context.Context, protocol.PollParams) ([]protocol.Event, string, error)
	Webhook func(context.Context, protocol.WebhookParams) ([]protocol.Event, error)
}

// Error is a failure Goblins can react to. Message can reach a ticket: keep secrets out of it.
// Any other error is reported as internal, with its text on standard error only.
type Error struct {
	Kind    string
	Message string
	RetryAt time.Time
}

func (e *Error) Error() string { return e.Kind + ": " + e.Message }

// Errorf builds an Error. kind is one of the protocol.Err constants.
func Errorf(kind, format string, args ...any) error {
	return &Error{Kind: kind, Message: fmt.Sprintf(format, args...)}
}

// DecodeSettings reads the operator's settings into out, refusing any it does not know.
func DecodeSettings(in protocol.InitializeParams, out any) error {
	if len(in.Settings) == 0 {
		return nil
	}
	if err := decodeStrict(in.Settings, out); err != nil {
		return Errorf(protocol.ErrInvalid, "settings: %s", err)
	}
	return nil
}

// Main serves p on standard input and output until its input ends, then exits. Standard output
// belongs to the protocol, so anything else printed there goes to standard error instead.
func Main(p Provider) {
	out := os.Stdout
	os.Stdout = os.Stderr
	if err := Serve(context.Background(), p, os.Stdin, out); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

// Serve runs the protocol over in and out until in ends.
func Serve(ctx context.Context, p Provider, in io.Reader, out io.Writer) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	s := &server{p: p, out: out, running: map[int64]context.CancelFunc{}}
	err := s.loop(ctx, in)
	cancel()
	s.wg.Wait()
	return err
}
