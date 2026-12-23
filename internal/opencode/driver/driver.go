// Package driver runs one OpenCode session over the Agent Client Protocol and prints it as
// events. It is the last of the policy layers of ADR 0010: it refuses to start when the others
// are not in place, and discards a run that did something they should have stopped.
package driver

import (
	"context"
	"encoding/json/v2"
	"errors"
	"io"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

const op = "opencode"

// Config is one run.
type Config struct {
	// Command starts OpenCode's ACP server.
	Command []string
	// Policy is the managed file, PolicyPath but in tests.
	Policy    string
	Workspace string
	// DataDir keeps OpenCode's sessions. It belongs to one task.
	DataDir string

	Gateway string
	Token   core.Secret
	Model   string
	// ContextTokens and OutputTokens tell OpenCode when to shorten a conversation. The gateway
	// enforces its own limits.
	ContextTokens int
	OutputTokens  int

	Prompt string
	System string
	// Resume is the session to continue, if any.
	Resume string
	// Write lets the run edit files.
	Write   bool
	Timeout time.Duration
}

var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,199}$`)

func (c Config) check() error {
	gateway, err := url.Parse(c.Gateway)
	switch {
	case err != nil || gateway.Host == "" || gateway.Path != "" || gateway.RawQuery != "" ||
		gateway.User != nil || (gateway.Scheme != "http" && gateway.Scheme != "https"):
		return core.Errorf(core.KindInvalid, op, "the model gateway's address must be like "+
			"http://model-gateway:8080")
	case !modelName.MatchString(c.Model):
		return core.Errorf(core.KindInvalid, op, "the model's name is not valid")
	case c.Token.Empty() || c.Prompt == "":
		return core.Errorf(core.KindInvalid, op, "a run needs a run token and a prompt")
	}
	if c.ContextTokens <= 0 || c.OutputTokens <= 0 || c.Timeout <= 0 {
		return core.Errorf(core.KindInvalid, op, "the token limits and the timeout must be positive")
	}
	return nil
}

// Run runs one session and prints its events to out. The last one is a result, or the error that
// Run also returns. Neither holds the run token.
func Run(ctx context.Context, c Config, out io.Writer) error {
	p := &printer{out: out, token: c.Token}
	ctx, cancel := context.WithTimeoutCause(ctx, c.Timeout, core.Errorf(core.KindTimeout, op,
		"the run took more than %s", c.Timeout))
	defer cancel()
	text, err := c.run(ctx, p)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			err = core.Errorf(core.KindCancelled, op, "the run was cancelled")
		}
		return p.fail(err)
	}
	return p.print(opencode.Event{Type: opencode.EventResult, Text: text})
}

// Refuse prints why a run cannot even be described, and returns the same.
func Refuse(out io.Writer, err error) error {
	err = core.Errorf(core.KindInvalid, op, "%v", err)
	return (&printer{out: out}).fail(err)
}

func (c Config) run(ctx context.Context, p *printer) (string, error) {
	for _, check := range []func() error{
		c.check,
		func() error { return checkPolicy(c.Policy) },
		func() error { return checkWorkspace(c.Workspace) },
		func() error { _, err := c.ask(ctx); return err },
	} {
		if err := check(); err != nil {
			return "", err
		}
	}
	home, err := os.MkdirTemp("", "opencode-")
	if err != nil {
		return "", core.Wrap(core.KindInternal, op, err)
	}
	defer func() { _ = os.RemoveAll(home) }()
	env, err := c.environment(home)
	if err != nil {
		return "", err
	}
	proc, err := start(c.Command, c.Workspace, env)
	if err != nil {
		return "", err
	}
	defer proc.kill()

	// The connection outlives ctx, so that the session can still be told to stop.
	connCtx, hangUp := context.WithCancel(context.WithoutCancel(ctx))
	defer hangUp()
	s := &session{Config: c, conn: newConn(connCtx, proc.stdout, proc.stdin), events: p,
		allowed: c.tools(), calls: map[string]bool{}}
	text, err := s.converse(ctx)
	if errors.Is(err, errStopped) {
		err = proc.explain(c.Token)
	}
	if err != nil {
		s.stop(connCtx)
	}
	return text, err
}

// printer writes events. Everything OpenCode chose passes through it, so it is where the run
// token is removed.
type printer struct {
	out   io.Writer
	token core.Secret
	total int
}

const (
	// maxText is how much a run may print in all.
	maxText    = 32 << 20
	maxMessage = 4000
	maxName    = 200
)

func (p *printer) print(e opencode.Event) error {
	e.SessionID = clean(e.SessionID, p.token, maxName)
	e.Tool, e.Action = clean(e.Tool, p.token, maxName), clean(e.Action, p.token, maxName)
	e.Message = clean(e.Message, p.token, maxMessage)
	e.Text = scrub(e.Text, p.token)
	b, err := json.Marshal(e, lenient)
	if err != nil {
		return core.Wrap(core.KindInternal, op, err)
	}
	p.total += len(b)
	if p.total > maxText && e.Type != opencode.EventError {
		return core.Errorf(core.KindInternal, op, "the run printed more than %d MiB", maxText>>20)
	}
	if _, err = p.out.Write(append(b, '\n')); err != nil {
		return core.Wrap(core.KindInternal, op, err)
	}
	return nil
}

// notAllowed is something the policy should have stopped. The run is discarded.
type notAllowed struct {
	err    error
	action string
}

func forbid(action, format string, args ...any) error {
	return notAllowed{err: core.Errorf(core.KindForbidden, op, format, args...), action: action}
}

func (e notAllowed) Error() string { return e.err.Error() }

func (e notAllowed) Unwrap() error { return e.err }

// fail prints err and returns what it printed, without what only err's text may hold.
func (p *printer) fail(err error) error {
	e := opencode.Event{Type: opencode.EventError, Kind: core.KindInternal, Message: err.Error()}
	var known *core.Error
	if errors.As(err, &known) {
		e.Kind, e.Message = known.Kind, known.Message
		if known.Message == "" {
			e.Message = err.Error()
		}
		if !known.RetryAt.IsZero() {
			at := known.RetryAt.UTC()
			e.RetryAt = &at
		}
	}
	var refused notAllowed
	if errors.As(err, &refused) {
		e.Action = refused.action
	}
	e.Message = clean(e.Message, p.token, maxMessage)
	safe := core.Errorf(e.Kind, op, "%s", e.Message)
	if known != nil {
		safe.RetryAt = known.RetryAt
	}
	return errors.Join(safe, p.print(e))
}

// userPrompt keeps a prompt from being taken as one of OpenCode's commands, such as /compact.
func userPrompt(text string) string {
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		return "The request is:\n" + text
	}
	return text
}
