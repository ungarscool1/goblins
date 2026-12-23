package driver

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

const (
	protocol = 1
	// startTimeout covers OpenCode's slow first start: it unpacks libraries and creates its
	// database.
	startTimeout = 90 * time.Second
	// stopTimeout leaves room in the few seconds a runtime gives a workload to stop.
	stopTimeout = 3 * time.Second
	// maxCalls bounds what a run makes the driver remember.
	maxCalls = 20_000
)

// session is one conversation. One goroutine uses it.
type session struct {
	Config
	conn    *conn
	events  *printer
	allowed map[string]bool

	id string
	// prompt is the ID of the request in progress, and is empty before and after it.
	prompt string
	// calls are the tool calls OpenCode announced, which it later refers to by ID.
	calls map[string]bool
	// messageID and text are the message being received.
	messageID string
	text      strings.Builder
	last      string
}

// object is a JSON object whose shape does not deserve a type.
type object map[string]any

func (s *session) converse(ctx context.Context) (string, error) {
	starting, cancel := context.WithTimeoutCause(ctx, startTimeout, core.Errorf(core.KindTransient,
		op, "OpenCode did not start within %s", startTimeout))
	defer cancel()
	if err := s.open(starting); err != nil {
		return "", err
	}
	err := s.events.print(opencode.Event{Type: opencode.EventSession, SessionID: s.id})
	if err != nil {
		return "", err
	}
	s.prompt, err = s.conn.request(ctx, "session/prompt", object{"sessionId": s.id,
		"prompt": []object{{"type": "text", "text": userPrompt(s.Prompt)}}})
	if err != nil {
		return "", err
	}
	var end struct {
		StopReason string `json:"stopReason"`
	}
	if err = s.await(ctx, s.prompt, &end); err != nil {
		return "", s.diagnose(ctx, err)
	}
	s.prompt = ""
	if err = s.endMessage(); err != nil {
		return "", err
	}
	if end.StopReason != "end_turn" {
		return "", core.Errorf(core.KindInternal, op, "the model did not finish: %q", end.StopReason)
	}
	return s.last, nil
}

// open makes sure this is the OpenCode the image was tested with, then starts or resumes a
// session with the requested model.
func (s *session) open(ctx context.Context) error {
	var hello struct {
		Protocol int `json:"protocolVersion"`
		Agent    struct {
			Version string `json:"version"`
		} `json:"agentInfo"`
	}
	err := s.call(ctx, "initialize", object{"protocolVersion": protocol,
		"clientCapabilities": object{}}, &hello)
	if err != nil {
		return err
	}
	if hello.Protocol != protocol {
		return core.Errorf(core.KindUnsupported, op, "OpenCode speaks version %d of the Agent "+
			"Client Protocol, and only %d is accepted", hello.Protocol, protocol)
	}
	if err = checkVersion(hello.Agent.Version); err != nil {
		return err
	}
	var opened struct {
		ID      string   `json:"sessionId"`
		Options []option `json:"configOptions"`
	}
	params := object{"cwd": s.Workspace, "mcpServers": []object{}}
	method := "session/new"
	if s.Resume != "" {
		method, params["sessionId"] = "session/resume", s.Resume
	}
	if err = s.call(ctx, method, params, &opened); err != nil {
		return s.lost(err)
	}
	if s.id = opened.ID; s.Resume != "" {
		s.id = s.Resume
	}
	if s.id == "" {
		return core.Errorf(core.KindInternal, op, "OpenCode gave the session no ID")
	}
	return s.checkOptions(opened.Options)
}

// invalidParams is JSON-RPC's code, which OpenCode uses for a session it does not have.
const invalidParams = -32602

func (s *session) lost(err error) error {
	var failed *callError
	if s.Resume != "" && errors.As(err, &failed) && failed.Code == invalidParams {
		return core.Errorf(core.KindNotFound, op, "OpenCode does not have the session to resume: %s",
			failed.Message)
	}
	return err
}

type option struct {
	ID    string         `json:"id"`
	Value jsontext.Value `json:"currentValue"`
}

// checkOptions refuses another model or agent than the ones requested: OpenCode takes another by
// itself when it does not know one.
func (s *session) checkOptions(options []option) error {
	current := map[string]string{}
	for _, o := range options {
		var value string
		if decode(o.Value, &value) == nil {
			current[o.ID] = value
		}
	}
	if want := provider + "/" + s.Model; current["model"] != want {
		return core.Errorf(core.KindUnsupported, op, "OpenCode would use the model %q, not %q",
			current["model"], want)
	}
	if current["mode"] != agent {
		return core.Errorf(core.KindUnsupported, op, "OpenCode would use the agent %q, not %q",
			current["mode"], agent)
	}
	return nil
}

func (s *session) call(ctx context.Context, method string, params, into any) error {
	id, err := s.conn.request(ctx, method, params)
	if err != nil {
		return err
	}
	return s.await(ctx, id, into)
}

// callError is an error OpenCode answered with.
type callError struct {
	rpcError
	failure
}

func (e *callError) Error() string { return "OpenCode refused: " + e.rpcError.Message }

// await handles what OpenCode sends until it answers the request.
func (s *session) await(ctx context.Context, id string, into any) error {
	for {
		m, err := s.conn.receive(ctx)
		if err != nil {
			return err
		}
		if m.Method != "" {
			if err = s.handle(ctx, m); err != nil {
				return err
			}
			continue
		}
		if string(m.ID) != id {
			return core.Errorf(core.KindInternal, op, "OpenCode answered a request nobody made")
		}
		if m.Error != nil {
			failed := &callError{rpcError: *m.Error}
			// The details are optional, and without them it is an unknown failure.
			_ = decode(m.Error.Data, &failed.failure)
			return failed
		}
		if err = decode(m.Result, into); err != nil {
			return core.Errorf(core.KindInternal, op, "OpenCode's answer is not valid: %v", err)
		}
		return nil
	}
}

func (s *session) handle(ctx context.Context, m message) error {
	if len(m.ID) != 0 {
		return s.refuse(ctx, m)
	}
	if m.Method != "session/update" {
		return nil
	}
	var params struct {
		SessionID string `json:"sessionId"`
		Update    update `json:"update"`
	}
	if err := decode(m.Params, &params); err != nil {
		return core.Errorf(core.KindInternal, op, "OpenCode sent an update that is not valid: %v", err)
	}
	return s.update(params.SessionID, params.Update)
}

// refuse answers a request from OpenCode. The policy denies all it does not allow, so nothing
// should be left to ask, and whatever is asked ends the run.
func (s *session) refuse(ctx context.Context, m message) error {
	if m.Method != "session/request_permission" {
		// The run ends whether or not OpenCode gets this.
		_ = s.conn.send(ctx, message{ID: m.ID, Error: &rpcError{Code: -32601,
			Message: "not supported"}})
		return forbid(m.Method, "OpenCode asked for %q, which a run has nobody to answer", m.Method)
	}
	var ask struct {
		Call struct {
			Name  string `json:"name"`
			Title string `json:"title"`
		} `json:"toolCall"`
		Options []struct {
			ID   string `json:"optionId"`
			Kind string `json:"kind"`
		} `json:"options"`
	}
	// What cannot be read is still rejected.
	_ = decode(m.Params, &ask)
	outcome := object{"outcome": "cancelled"}
	for _, o := range ask.Options {
		if o.Kind == "reject_once" {
			outcome = object{"outcome": "selected", "optionId": o.ID}
		}
	}
	answer, err := marshal(object{"outcome": outcome})
	if err != nil {
		return err
	}
	_ = s.conn.send(ctx, message{ID: m.ID, Result: answer})
	action := ask.Call.Name
	if action == "" {
		action = ask.Call.Title
	}
	if action == "" {
		action = "unknown"
	}
	return forbid(action, "OpenCode asked for permission to use %q, which was rejected: the policy "+
		"should have denied it", action)
}

// stop tells OpenCode to end the session, so that it saves it, and waits a little.
func (s *session) stop(ctx context.Context) {
	if s.prompt == "" {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, stopTimeout)
	defer cancel()
	if s.conn.notify(ctx, "session/cancel", object{"sessionId": s.id}) != nil {
		return
	}
	for {
		m, err := s.conn.receive(ctx)
		if err != nil || (m.Method == "" && string(m.ID) == s.prompt) {
			return
		}
		if m.Method != "" && len(m.ID) != 0 {
			_ = s.refuse(ctx, m)
		}
	}
}

const authRequired = -32000

// diagnose turns the error that ended a prompt into one that Goblins acts on.
func (s *session) diagnose(ctx context.Context, err error) error {
	var early rateLimited
	if errors.As(err, &early) {
		return s.limited(ctx, early.failure)
	}
	var failed *callError
	if !errors.As(err, &failed) {
		return err
	}
	switch {
	case failed.Code == authRequired, failed.Status == http.StatusForbidden:
		return s.unauthorized(ctx, failed)
	case failed.Name == "provider.quota", failed.Status == http.StatusPaymentRequired:
		return s.quota(ctx, failed)
	case failed.Status == http.StatusTooManyRequests, failed.Name == rateLimit:
		return s.limited(ctx, failed.failure)
	case failed.Status >= http.StatusInternalServerError, failed.Name == "provider.transport":
		return core.Errorf(core.KindTransient, op, "the provider failed: %s", failed.Message)
	}
	return core.Errorf(core.KindInternal, op, "OpenCode failed: %s", failed.Message)
}

// unauthorized asks the gateway whose refusal it was, as OpenCode does not say.
func (s *session) unauthorized(ctx context.Context, failed *callError) error {
	r, err := s.ask(ctx)
	var known *core.Error
	if errors.As(err, &known) && known.Kind == core.KindUnauthorized {
		return core.Errorf(core.KindTransient, op, "the model gateway no longer accepts this run's "+
			"token, as after a restart")
	}
	if err == nil && r.UpstreamError == nil {
		return core.Errorf(core.KindForbidden, op, "the model gateway refused the request: %s",
			failed.Message)
	}
	return core.Errorf(core.KindAuthRequired, op, "the provider refuses the model gateway's key")
}

func (s *session) quota(ctx context.Context, failed *callError) error {
	r, err := s.ask(ctx)
	if err == nil && r.LimitReached {
		return core.Errorf(core.KindForbidden, op, "the run reached its own token limit")
	}
	return core.WithRetryAt(core.Errorf(core.KindQuotaExhausted, op,
		"the provider's quota is exhausted: %s", failed.Message), r.retryAt())
}

const rateLimit = "provider.rate-limit"

// limited reports when the limit ends only if the provider said so, not when OpenCode would have
// tried again.
func (s *session) limited(ctx context.Context, f failure) error {
	at := time.Time{}
	if f.RetryAfterMs > 0 && f.RetryAfterMs < float64((365*24*time.Hour).Milliseconds()) {
		at = time.Now().Add(time.Duration(f.RetryAfterMs) * time.Millisecond).Truncate(time.Second)
	} else if r, err := s.ask(ctx); err == nil {
		at = r.retryAt()
	}
	return core.WithRetryAt(core.Errorf(core.KindRateLimited, op, "the provider limits the rate"),
		at)
}
