package external

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/observability"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// maxConcurrent bounds calls running at once in one process. Others wait their turn.
const maxConcurrent = 16

// client keeps one provider running: it starts it, restarts it on demand, and calls it.
type client struct {
	o    Options
	log  *slog.Logger
	info core.ProviderInfo
	// slots bounds the calls running at once.
	slots chan struct{}
	// starting is held by whoever starts or stops the process, and guards the fields below.
	starting chan struct{}
	conn     *conn
	failures int
	notUntil time.Time
	lastErr  error
	closed   bool
}

// start runs the program and agrees on a protocol with it. The caller owns the result.
func (c *client) start() (*conn, protocol.InitializeResult, error) {
	var none protocol.InitializeResult
	path, err := programPath(c.o.Command)
	if err != nil {
		return nil, none, err
	}
	hideProcess(c.log)
	cmd := exec.Command(path, c.o.Args...)
	cmd.Args[0] = c.o.Command
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=" + defaultPath}
	for k, v := range c.o.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = &lineLogger{log: c.log, clean: c.redact}
	// Bounds the wait for a descendant that keeps standard error open.
	cmd.WaitDelay = 2 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, none, core.Wrap(core.KindInternal, "external.start", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, none, core.Wrap(core.KindInternal, "external.start", err)
	}
	if err := cmd.Start(); err != nil {
		c.log.Error("cannot start the provider", "err", err)
		return nil, none, configError("provider %q: %s cannot be started; is it built for this "+
			"system?", c.info.Name, c.o.Command)
	}
	cn := &conn{name: c.info.Name, cmd: cmd, lim: c.o.limits, stdin: stdin, stdout: stdout,
		out: make(chan []byte, maxConcurrent), calls: map[int64]*pending{},
		dead: make(chan struct{})}
	cn.run()
	hello, err := c.initialize(cn)
	if err != nil {
		cn.abort(err)
		<-cn.dead
		return nil, none, err
	}
	go cn.heartbeat()
	return cn, hello, nil
}

func (c *client) initialize(cn *conn) (protocol.InitializeResult, error) {
	in := protocol.InitializeParams{ProtocolVersions: protocol.Versions(),
		Kind: string(c.info.Kind), Instance: c.info.Name, Settings: c.o.settings,
		Containers: c.o.Containers, Secrets: map[string]string{}}
	for name, s := range c.o.secrets {
		in.Secrets[name] = s.Reveal()
	}
	for _, a := range c.o.Allow {
		in.Allowed = append(in.Allowed, string(a))
	}
	var out protocol.InitializeResult
	ctx, cancel := context.WithTimeout(context.Background(), c.o.StartTimeout)
	defer cancel()
	a, err := cn.call(ctx, protocol.MethodInitialize, in)
	if errors.Is(err, context.DeadlineExceeded) {
		return out, cn.failure(core.KindTimeout, "did not answer initialize within %s",
			c.o.StartTimeout)
	}
	if err != nil {
		return out, err
	}
	if a.err != nil {
		if d := a.err.Data; d != nil && len(d.ProtocolVersions) > 0 {
			return out, c.mismatch(d.ProtocolVersions)
		}
		return out, c.remoteError(protocol.MethodInitialize, a.err)
	}
	if err := json.Unmarshal(a.result, &out); err != nil {
		return out, cn.violation("unreadable answer to initialize")
	}
	if !slices.Contains(protocol.Versions(), out.ProtocolVersion) {
		return out, c.mismatch([]int{out.ProtocolVersion})
	}
	if !slices.Contains(out.Kinds, string(c.info.Kind)) {
		return out, configError("provider %q: %s is not a %s provider", c.info.Name, c.o.Command,
			c.info.Kind)
	}
	return out, nil
}

func (c *client) mismatch(theirs []int) error {
	return configError("provider %q speaks protocol versions %v, and this Goblins speaks %v: "+
		"install a release of %s for one of these, or another Goblins", c.info.Name,
		theirs[:min(len(theirs), 10)], protocol.Versions(), c.o.Command)
}

// acquire returns a running process, starting one if the last ended. Failures space out the
// attempts, so a broken provider costs little.
func (c *client) acquire(ctx context.Context) (*conn, error) {
	select {
	case c.starting <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-c.starting }()
	if c.closed {
		return nil, c.failure(core.KindTransient, "is stopped")
	}
	if c.conn != nil {
		select {
		case <-c.conn.dead:
			c.failed(c.conn.err, c.conn.died)
			c.conn = nil
		default:
			return c.conn, nil
		}
	}
	if wait := time.Until(c.notUntil); wait > 0 {
		return nil, c.failure(core.KindTransient, "failed and restarts in %s: %s",
			wait.Round(time.Second), core.UserMessage(c.lastErr))
	}
	cn, hello, err := c.start()
	if err != nil {
		c.failed(err, time.Now())
		return nil, err
	}
	for _, have := range c.info.Capabilities {
		if !slices.Contains(hello.Capabilities, string(have)) {
			cn.close()
			err := configError("provider %q no longer offers %s since it restarted: restart "+
				"Goblins to accept that", c.info.Name, have)
			c.failed(err, time.Now())
			return nil, err
		}
	}
	c.log.Info("external provider restarted")
	c.conn = cn
	return cn, nil
}

// failed records a failure and when the next attempt can be, which is soon after a first one.
func (c *client) failed(err error, at time.Time) {
	wait := c.o.limits.minBackoff << min(c.failures, 10)
	c.notUntil = at.Add(min(wait, c.o.limits.maxBackoff))
	c.failures++
	c.lastErr = err
	c.log.Error("external provider failed", "err", err, "failures", c.failures)
}

// succeeded forgets past failures once a provider works again.
func (c *client) succeeded(cn *conn) {
	select {
	case c.starting <- struct{}{}:
		if c.conn == cn {
			c.failures = 0
		}
		<-c.starting
	default: // someone is replacing it
	}
}

func (c *client) failure(kind core.ErrorKind, format string, args ...any) error {
	return (&conn{name: c.info.Name}).failure(kind, format, args...)
}

// call runs one method within the configured timeout, and classifies whatever goes wrong.
func (c *client) call(ctx context.Context, method string, params any) (answer, error) {
	cctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	cn, a, err := c.attempt(cctx, method, params)
	switch {
	case ctx.Err() != nil && err != nil:
		kind := core.KindCancelled
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			kind = core.KindTimeout
		}
		return answer{}, core.Wrap(kind, "external.call", ctx.Err())
	case errors.Is(err, context.DeadlineExceeded):
		return answer{}, c.failure(core.KindTimeout, "did not answer %s within %s", method,
			c.o.Timeout)
	case err != nil:
		return answer{}, err
	}
	c.succeeded(cn)
	if a.err != nil {
		return answer{}, c.remoteError(method, a.err)
	}
	return a, nil
}

func (c *client) attempt(ctx context.Context, method string, params any) (*conn, answer, error) {
	select {
	case c.slots <- struct{}{}:
	case <-ctx.Done():
		return nil, answer{}, ctx.Err()
	}
	defer func() { <-c.slots }()
	cn, err := c.acquire(ctx)
	if err != nil {
		return nil, answer{}, err
	}
	a, err := cn.call(ctx, method, params)
	return cn, a, err
}

// get is call for a method answering with one value.
func get[T any](ctx context.Context, c *client, method string, params any) (T, error) {
	var out T
	a, err := c.call(ctx, method, params)
	if err != nil {
		return out, err
	}
	if err := json.Unmarshal(a.result, &out); err != nil {
		return out, c.invalid(method, "unreadable")
	}
	return out, nil
}

// getList is call for a method answering with a list. It also returns the cursor, if any.
func getList[T any](ctx context.Context, c *client, method string, params any) ([]T, string,
	error) {
	a, err := c.call(ctx, method, params)
	if err != nil {
		return nil, "", err
	}
	var last protocol.ListResult
	if err := json.Unmarshal(a.result, &last); err != nil {
		return nil, "", c.invalid(method, "unreadable")
	}
	items := append(a.items, last.Items...)
	if len(items) > protocol.MaxItems {
		return nil, "", c.invalid(method, "too long a list")
	}
	out := make([]T, len(items))
	for i, raw := range items {
		if err := json.Unmarshal(raw, &out[i]); err != nil {
			return nil, "", c.invalid(method, "unreadable item")
		}
	}
	return out, last.NextCursor, nil
}

// invalid reports an answer that parses but cannot be trusted.
func (c *client) invalid(method, why string) error {
	return c.failure(core.KindInternal, "gave an invalid answer to %s: %s", method, why)
}

// acceptedKinds are the errors a provider may report. The others describe the orchestrator's own
// agents and jobs, and would pause or cancel them.
var acceptedKinds = []core.ErrorKind{core.KindInternal, core.KindInvalid, core.KindNotFound,
	core.KindConflict, core.KindUnauthorized, core.KindForbidden, core.KindUnsupported,
	core.KindTransient, core.KindAuthRequired, core.KindRateLimited, core.KindTimeout}

// maxRetryAfter bounds how long a provider can ask to be left alone.
const maxRetryAfter = 24 * time.Hour

func (c *client) remoteError(method string, e *protocol.Error) error {
	kind := core.KindInternal
	if e.Code == protocol.CodeMethodNotFound {
		kind = core.KindUnsupported
	}
	if e.Data != nil && slices.Contains(acceptedKinds, core.ErrorKind(e.Data.Kind)) {
		kind = core.ErrorKind(e.Data.Kind)
	}
	err := core.Errorf(kind, "external."+method, "provider %q: %s", c.info.Name,
		clean(c.redact(e.Message), 500))
	if e.Data != nil && e.Data.RetryAt != nil &&
		time.Until(*e.Data.RetryAt) < maxRetryAfter {
		err.RetryAt = *e.Data.RetryAt
	}
	return err
}

// redact removes this provider's own secrets, and anything shaped like one, from its text.
func (c *client) redact(s string) string {
	for _, secret := range c.o.secrets {
		s = strings.ReplaceAll(s, secret.Reveal(), "[REDACTED]")
	}
	return observability.RedactText(s)
}

// Close stops the process, letting it finish what it writes. It is not restarted.
func (c *client) Close() error {
	c.starting <- struct{}{}
	defer func() { <-c.starting }()
	c.closed = true
	if c.conn != nil {
		c.conn.close()
		c.conn = nil
	}
	return nil
}

// lineLogger logs a provider's standard error: whole lines, bounded in size and number.
type lineLogger struct {
	log   *slog.Logger
	clean func(string) string

	mu     sync.Mutex
	line   []byte
	window time.Time
	count  int
}

const (
	maxLogLine = 2000
	// maxLogLines is how many lines a minute are kept.
	maxLogLines = 200
)

func (l *lineLogger) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, b := range p {
		if b == '\n' {
			l.flush()
			continue
		}
		if len(l.line) <= maxLogLine {
			l.line = append(l.line, b)
		}
	}
	return len(p), nil
}

func (l *lineLogger) flush() {
	line := clean(l.clean(string(l.line)), maxLogLine)
	l.line = l.line[:0]
	if line == "" {
		return
	}
	if now := time.Now(); now.Sub(l.window) > time.Minute {
		l.window, l.count = now, 0
	}
	l.count++
	switch {
	case l.count <= maxLogLines:
		l.log.Info("external provider says", "line", line)
	case l.count == maxLogLines+1:
		l.log.Warn("the provider logs too much: lines are dropped for up to a minute")
	}
}
