// Package gateway holds provider API keys on behalf of agent runs that must never see them
// (ADR 0010). A run presents a short-lived token. The gateway checks it and the request,
// replaces the credential, forwards to one fixed upstream, and counts what the run uses.
//
// It accepts OpenAI Chat Completions only. It is not a router: it does not translate
// protocols, choose models or retry.
package gateway

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtoken"
)

const (
	chatPath   = "/v1/chat/completions"
	usagePath  = "/goblins/v1/usage"
	healthPath = "/healthz"
)

// Options configures a Gateway. Zero limits and timeouts get defaults.
type Options struct {
	Config Config
	// MaxBody bounds a request, and a reply that is not streamed.
	MaxBody int64
	// Queue is how many requests of one run may wait while others are in flight.
	Queue int
	// QueueWait, BodyTimeout and WriteTimeout bound waiting for a slot, for the client to send
	// its request, and for it to take each part of the answer.
	QueueWait    time.Duration
	BodyTimeout  time.Duration
	WriteTimeout time.Duration
	// IdleTimeout bounds the provider's silence, and RequestTimeout a whole exchange. A
	// request also ends when its token expires.
	IdleTimeout    time.Duration
	RequestTimeout time.Duration
	// Lookup resolves upstream names; by default, the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	Now    func() time.Time
	Log    *slog.Logger
}

func (o *Options) defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.QueueWait, 2*time.Minute)
	def(&o.BodyTimeout, time.Minute)
	def(&o.WriteTimeout, time.Minute)
	def(&o.IdleTimeout, 10*time.Minute)
	def(&o.RequestTimeout, time.Hour)
	if o.MaxBody <= 0 {
		o.MaxBody = 8 << 20
	}
	if o.Queue <= 0 {
		o.Queue = 4
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
}

// Gateway implements http.Handler.
type Gateway struct {
	o         Options
	ready     time.Time
	tokens    runtoken.Verifier
	ledger    *ledger
	upstreams map[string]*forwarder
}

// New returns a gateway that accepts tokens signed from shortly after now.
func New(o Options) (*Gateway, error) {
	o.defaults()
	if o.Config.RunTokenKey.Empty() {
		return nil, core.Errorf(core.KindInvalid, "gateway", "a run token key is required")
	}
	// A clock that runs ahead can date a token after a restart it really precedes. Refusing
	// the few seconds in doubt keeps a restart from resetting that run's limit.
	ready := o.Now().Add(runtoken.Skew)
	g := &Gateway{o: o, ready: ready, ledger: newLedger(o.Queue),
		upstreams: map[string]*forwarder{},
		tokens: runtoken.Verifier{Key: o.Config.RunTokenKey, NotBefore: ready,
			Now: o.Now}}
	for name, u := range o.Config.Upstreams {
		g.upstreams[name] = newForwarder(u, o)
	}
	return g, nil
}

// ServeHTTP implements http.Handler.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// This also covers a body that is refused unread. The server lifts the deadline once it has
	// read the whole body, and between requests.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(g.o.BodyTimeout))
	method, serve := "", g.chat
	switch r.URL.Path {
	case healthPath:
		method, serve = http.MethodGet, g.health
	case usagePath:
		method, serve = http.MethodGet, g.usage
	case chatPath:
		method = http.MethodPost
	}
	switch {
	case method == "" || r.URL.Host != "" || r.URL.RawQuery != "":
		g.deny(w, "", refuse(http.StatusNotFound, "path_not_allowed", "there is nothing here"))
	case r.Method != method:
		w.Header().Set("Allow", method)
		g.deny(w, "", refuse(http.StatusMethodNotAllowed, "method_not_allowed",
			"use "+method+" here"))
	default:
		serve(w, r)
	}
}

func (g *Gateway) health(w http.ResponseWriter, _ *http.Request) {
	if g.o.Now().Before(g.ready) {
		http.Error(w, "starting", http.StatusServiceUnavailable)
		return
	}
	_, _ = io.WriteString(w, "ok\n")
}

// usage reports what the run that a token names has used.
func (g *Gateway) usage(w http.ResponseWriter, r *http.Request) {
	c, p := g.authorize(r)
	if p != nil {
		g.deny(w, "", p)
		return
	}
	writeJSON(w, http.StatusOK, g.ledger.report(c))
}

func (g *Gateway) authorize(r *http.Request) (runtoken.Claims, *problem) {
	token := ""
	if h := r.Header.Values("Authorization"); len(h) == 1 {
		if scheme, rest, ok := strings.Cut(h[0], " "); ok && strings.EqualFold(scheme, "Bearer") {
			token = rest
		}
	}
	c, err := g.tokens.Verify(token)
	if err != nil {
		p := refuse(http.StatusUnauthorized, "run_token_rejected", err.Error())
		p.detail = err.Error()
		return runtoken.Claims{}, p
	}
	return c, nil
}

// deny refuses a request. The log says why, but nothing of what was sent.
func (g *Gateway) deny(w http.ResponseWriter, run string, p *problem) {
	g.o.Log.Warn("model request refused", "run", run, "status", p.status, "reason", p.code,
		"detail", p.detail)
	p.write(w)
}

// chat checks a request in order of cost: the token first, and the body only once the run has
// a place, so that a run cannot fill the gateway's memory.
func (g *Gateway) chat(w http.ResponseWriter, r *http.Request) {
	c, p := g.authorize(r)
	if p != nil {
		g.deny(w, "", p)
		return
	}
	f := g.upstreams[c.Upstream]
	switch {
	case f == nil:
		g.deny(w, c.Run, refuse(http.StatusForbidden, "upstream_not_allowed",
			"the gateway has no such upstream"))
		return
	case c.MaxRunTokens == 0 && !f.upstream.APIKey.Empty():
		g.deny(w, c.Run, refuse(http.StatusForbidden, "limit_required",
			"an upstream that bills needs a token with max_run_tokens"))
		return
	}
	a, ok := g.ledger.enter(c, g.o.Now())
	if !ok {
		g.deny(w, c.Run, busy())
		return
	}
	defer g.ledger.leave(a)
	body, p := g.readBody(r)
	if p != nil {
		g.deny(w, c.Run, p)
		return
	}
	req, p := checkChat(body, c, f.upstream.Models)
	if p != nil {
		g.deny(w, c.Run, p)
		return
	}
	p = g.serve(w, r, exchange{claims: c, account: a, forwarder: f, chat: req})
	if p != nil {
		g.deny(w, c.Run, p)
	}
}

// busy is not a 429, which clients take for the provider's own rate limit.
func busy() *problem {
	return refuse(http.StatusServiceUnavailable, "too_many_requests_in_flight",
		"this run has too many requests in progress")
}

func (g *Gateway) readBody(r *http.Request) ([]byte, *problem) {
	tooLarge := refuse(http.StatusRequestEntityTooLarge, "request_too_large",
		"the request is too large")
	if r.ContentLength > g.o.MaxBody {
		return nil, tooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, g.o.MaxBody+1))
	if err != nil {
		return nil, badRequest("incomplete_request", "the request could not be read")
	}
	if int64(len(body)) > g.o.MaxBody {
		return nil, tooLarge
	}
	return body, nil
}

// exchange is one accepted request.
type exchange struct {
	claims    runtoken.Claims
	account   *account
	forwarder *forwarder
	chat      chat
}

// serve waits for a slot, reserves, forwards and settles. It returns a problem only for a
// request the gateway itself refused.
func (g *Gateway) serve(w http.ResponseWriter, r *http.Request, x exchange) *problem {
	wait, stop := context.WithTimeout(r.Context(), g.o.QueueWait)
	err := g.ledger.acquire(wait, x.account, x.claims.MaxInFlight)
	stop()
	if err != nil {
		return busy()
	}
	defer g.ledger.release(x.account)
	if !g.ledger.reserve(x.account, x.chat.tokens, x.claims.MaxRunTokens) {
		return refuse(http.StatusPaymentRequired, "run_token_limit",
			"this run has reached its token limit")
	}
	deadline := x.claims.ExpiresAt.Add(runtoken.Skew).Sub(g.o.Now())
	ctx, cancel := context.WithTimeout(r.Context(), min(deadline, g.o.RequestTimeout))
	defer cancel()
	started := time.Now()
	res := x.forwarder.forward(ctx, w, x.chat)
	if !res.sent {
		g.ledger.cancel(x.account, x.chat.tokens)
	} else {
		g.ledger.settle(x.account, x.chat.tokens, res)
	}
	g.logExchange(x, res, time.Since(started))
	if res.broken {
		// The client must not take a cut answer for a complete one.
		panic(http.ErrAbortHandler)
	}
	if res.problem != nil {
		res.problem.write(w)
	}
	return nil
}

func (g *Gateway) logExchange(x exchange, res result, took time.Duration) {
	// The logger hides any attribute with "token" in its name, so these have none.
	attrs := []any{"run", x.claims.Run, "upstream", x.claims.Upstream, "model", x.chat.model,
		"status", res.status, "ms", took.Milliseconds(), "reserved", x.chat.tokens,
		"usage_reported", res.usage != nil}
	if u := res.usage; u != nil {
		attrs = append(attrs, "input", u.input, "output", u.output)
	}
	if res.reason != "" {
		attrs = append(attrs, "reason", res.reason)
	}
	g.o.Log.Info("model request", attrs...)
}
