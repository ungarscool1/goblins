package gateway

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// generous answers with as many tokens as it is allowed to, and bills them.
func generous(p **provider, usage bool, delay time.Duration) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			MaxTokens int64 `json:"max_tokens"`
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		input := int64(len(raw)) / 4
		(*p).bill(input + body.MaxTokens)
		time.Sleep(delay)
		if !usage {
			answerWith(`{"choices":[]}`)(w, r)
			return
		}
		answerWith(reply(int(input), int(body.MaxTokens)))(w, r)
	}
}

// Requests sent together must not all pass before the first is counted.
func TestParallelRequestsStayWithinTheLimit(t *testing.T) {
	for name, tt := range map[string]struct{ usage, hangUp bool }{
		"usage reported":  {usage: true},
		"no usage":        {},
		"clients hang up": {usage: true, hangUp: true},
	} {
		t.Run(name, func(t *testing.T) { flood(t, tt.usage, tt.hangUp) })
	}
}

func flood(t *testing.T, usage, hangUp bool) {
	var p *provider
	p = newProvider(t, generous(&p, usage, 5*time.Millisecond))
	r := newRig(t, upstreamAt(t, p.URL), Options{Queue: 200})
	c := runClaims()
	c.MaxRunTokens, c.MaxInFlight = 2000, 3
	tok := signed(t, signingKey, c)
	var wg sync.WaitGroup
	var refused atomic.Int64
	for range 150 {
		wg.Go(func() {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if hangUp {
				time.AfterFunc(3*time.Millisecond, cancel)
			}
			if a := r.do(ctx, http.MethodPost, chatPath, tok, hello); a.status == 402 {
				refused.Add(1)
			}
		})
	}
	wg.Wait()
	rep := r.settled(tok)
	if p.total() > c.MaxRunTokens || rep.Used > c.MaxRunTokens {
		t.Errorf("billed %d, counted %d, limit %d", p.total(), rep.Used, c.MaxRunTokens)
	}
	if rep.Used < p.total() {
		t.Errorf("counted %d for %d billed", rep.Used, p.total())
	}
	if !hangUp && (refused.Load() == 0 || !rep.LimitReached || p.total() < 1000) {
		t.Errorf("refused %d, billed %d, report %+v", refused.Load(), p.total(), rep)
	}
}

// The input is estimated at one token per three bytes, and text can be as dense as one token
// per byte. With usage reported, that error counts for the requests in flight only. Without,
// it stays for every request, which a hostile run can arrange by hanging up each time. This
// pins how far that goes, as the documentation tells operators.
func TestHowFarARunCanPassItsLimit(t *testing.T) {
	const limit = 20_000
	billed, requests := spendAll(t, limit, false)
	if one := billed / requests; billed > limit+one {
		t.Errorf("usage reported: %d billed, over %d by more than one request", billed, limit)
	}
	billed, _ = spendAll(t, limit, true)
	if billed > bytesPerToken*limit || billed < 2*limit {
		t.Errorf("hanging up: %d billed for a limit of %d: correct the documentation", billed, limit)
	}
}

// spendAll sends dense requests until the run's limit refuses one, and returns what a provider
// that counts one token per byte billed, and for how many.
func spendAll(t *testing.T, limit int64, hangUp bool) (billed, requests int64) {
	body := strings.Replace(with(`,"max_tokens":1`), `"x"`, `"`+strings.Repeat("~", 1500)+`"`, 1)
	arrived := make(chan struct{}, 1)
	var p *provider
	p = newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		p.bill(int64(len(raw)) + 1)
		if hangUp {
			arrived <- struct{}{}
			<-r.Context().Done()
			return
		}
		answerWith(reply(len(raw), 1))(w, r)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	c := runClaims()
	c.MaxRunTokens = limit
	tok := signed(t, signingKey, c)
	for range 200 {
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			select {
			case <-arrived:
				cancel()
			case <-ctx.Done():
			}
		}()
		a := r.do(ctx, http.MethodPost, chatPath, tok, body)
		cancel()
		r.settled(tok)
		if a.status == http.StatusPaymentRequired {
			return p.total(), int64(len(p.requests()))
		}
	}
	t.Fatal("the limit never stopped the run")
	return 0, 0
}

func TestInFlightLimitAndQueue(t *testing.T) {
	var now, highest atomic.Int64
	arrived, free := make(chan struct{}, 10), make(chan struct{})
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		highest.Store(max(highest.Load(), now.Add(1)))
		arrived <- struct{}{}
		<-free
		now.Add(-1)
		answerWith(reply(10, 5))(w, r)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{Queue: 2})
	tok := signed(t, signingKey, runClaims())
	other := runClaims()
	other.Run = "run-2"
	otherTok := signed(t, signingKey, other)
	answers := make(chan answer, 8)
	for range 6 {
		go func() { answers <- r.chat(tok, hello) }()
	}
	// One is with the provider and two wait, so three are refused without waiting.
	for range 3 {
		if a := <-answers; a.status != 503 || a.code() != "too_many_requests_in_flight" {
			t.Errorf("%d %s", a.status, a.body)
		}
	}
	<-arrived
	go func() { answers <- r.chat(otherTok, hello) }()
	<-arrived // another run is not held up
	close(free)
	for range 4 {
		if a := <-answers; a.status != 200 {
			t.Errorf("%d %s", a.status, a.body)
		}
	}
	if highest.Load() != 2 {
		t.Errorf("%d at once for two runs with one slot each", highest.Load())
	}
}

func TestWaitingEnds(t *testing.T) {
	free := make(chan struct{})
	arrived := make(chan struct{}, 4)
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		arrived <- struct{}{}
		<-free
		answerWith(reply(10, 5))(w, r)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{QueueWait: 50 * time.Millisecond})
	tok := signed(t, signingKey, runClaims())
	first := make(chan answer, 1)
	go func() { first <- r.chat(tok, hello) }()
	<-arrived
	if a := r.chat(tok, hello); a.status != 503 {
		t.Errorf("waited past the limit: %d %s", a.status, a.body)
	}
	close(free)
	if a := <-first; a.status != 200 {
		t.Errorf("%d %s", a.status, a.body)
	}
	// The slot is not lost with the request that gave up on it.
	if a := r.chat(tok, hello); a.status != 200 {
		t.Errorf("after the wait: %d %s", a.status, a.body)
	}
}

func TestSettlement(t *testing.T) {
	body := `{"model":"m1","max_tokens":50,"messages":[{"role":"user","content":"hello"}]}`
	reserved := int64(0)
	{
		c, p := checkChat([]byte(body), runClaims(), []string{"m1"})
		if p != nil {
			t.Fatal(p.message)
		}
		reserved = c.tokens
	}
	usage := func(s string) string { return `{"choices":[],"usage":` + s + `}` }
	for name, tt := range map[string]struct {
		reply string
		used  int64
	}{
		"reported": {usage(`{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}`), 9},
		"hidden reasoning in the total": {
			usage(`{"prompt_tokens":7,"completion_tokens":2,"total_tokens":30}`), 30},
		"more than reserved": {usage(`{"prompt_tokens":900,"completion_tokens":2}`), 902},
		"missing":            {`{"choices":[]}`, reserved},
		"null":               {usage(`null`), reserved},
		"zero":               {usage(`{"prompt_tokens":0,"completion_tokens":0}`), reserved},
		"negative":           {usage(`{"prompt_tokens":-900,"completion_tokens":2}`), reserved},
		"absurd":             {usage(`{"prompt_tokens":9000000000000000000}`), reserved},
		"not a number":       {usage(`{"prompt_tokens":"7"}`), reserved},
		"not JSON":           {`<html>`, reserved},
	} {
		r := newRig(t, upstreamAt(t, newProvider(t, answerWith(tt.reply)).URL), Options{})
		tok := signed(t, signingKey, runClaims())
		r.chat(tok, body)
		rep := r.report(tok)
		if rep.Used != tt.used || rep.Input+rep.Output+rep.Unreported != rep.Used ||
			rep.Requests != 1 || rep.Reserved != 0 {
			t.Errorf("%s: %+v, want %d used", name, rep, tt.used)
		}
	}
}

func TestStreaming(t *testing.T) {
	step := make(chan struct{})
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}],"+
			"\"usage\":null}\n\n")
		_ = http.NewResponseController(w).Flush()
		<-step
		_, _ = io.WriteString(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":11,"+
			"\"completion_tokens\":3,\"prompt_tokens_details\":{\"cached_tokens\":4}}}\n\n"+
			"data: [DONE]\n\n")
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	tok := signed(t, signingKey, runClaims())
	req, _ := http.NewRequest(http.MethodPost, r.url+chatPath, strings.NewReader(
		`{"model":"m1","stream":true,"stream_options":{"include_usage":false},`+
			`"messages":[{"role":"user","content":"hello"}]}`))
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	// The first event arrives while the provider is still working on the second.
	first := make([]byte, 5)
	if _, err := io.ReadFull(resp.Body, first); err != nil || string(first) != "data:" {
		t.Fatalf("%q %v", first, err)
	}
	close(step)
	rest, err := io.ReadAll(resp.Body)
	if err != nil || !strings.HasSuffix(string(rest), "data: [DONE]\n\n") {
		t.Errorf("%q %v", rest, err)
	}
	if o := p.requests()[0].body["stream_options"]; fmt.Sprint(o) != "map[include_usage:true]" {
		t.Errorf("usage was not asked for: %v", o)
	}
	if rep := r.settled(tok); rep.Input != 11 || rep.Output != 3 || rep.CachedInput != 4 ||
		rep.Used != 14 {
		t.Errorf("%+v", rep)
	}
}

// Running counts in a stream that is cut are too low, so the reservation stays.
func TestACutStreamKeepsItsReservation(t *testing.T) {
	event := "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":1,\"completion_tokens\":1}}\n\n"
	for name, tt := range map[string]struct {
		end    func()
		hangUp bool
		idle   time.Duration
		broken bool
	}{
		"provider breaks off":    {end: func() { panic(http.ErrAbortHandler) }, broken: true},
		"ends without [DONE]":    {end: func() {}},
		"provider falls silent":  {idle: 50 * time.Millisecond, broken: true},
		"client hangs up midway": {hangUp: true, broken: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, event)
				_ = http.NewResponseController(w).Flush()
				if tt.end != nil {
					tt.end()
					return
				}
				<-r.Context().Done() // the gateway must let go of the provider
			})
			r := newRig(t, upstreamAt(t, p.URL), Options{IdleTimeout: tt.idle})
			tok := signed(t, signingKey, runClaims())
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.hangUp {
				time.AfterFunc(50*time.Millisecond, cancel)
			}
			a := r.do(ctx, http.MethodPost, chatPath, tok, hello)
			if (a.err != nil) != tt.broken {
				t.Errorf("the client saw: %v", a.err)
			}
			if rep := r.settled(tok); rep.Used < 100 || rep.Unreported != rep.Used {
				t.Errorf("%+v", rep)
			}
		})
	}
}

// Counts are in memory, so a new gateway refuses the old one's tokens instead of starting
// their runs over, even if the orchestrator's clock is a little ahead.
func TestARestartDoesNotResetALimit(t *testing.T) {
	p := newProvider(t, answerWith(reply(10, 5)))
	now := time.Now()
	r := newRig(t, upstreamAt(t, p.URL), Options{Now: func() time.Time { return now }})
	for _, ahead := range []time.Duration{-time.Minute, 0, 4 * time.Second} {
		c := runClaims()
		c.IssuedAt = now.Add(ahead)
		if a := r.chat(signed(t, signingKey, c), hello); a.status != 401 {
			t.Errorf("signed %s from the start: %d", ahead, a.status)
		}
	}
	if len(p.requests()) != 0 {
		t.Error("the provider was reached")
	}
}

func TestReportsAreSeparate(t *testing.T) {
	r := newRig(t, upstreamAt(t, newProvider(t, answerWith(reply(10, 5))).URL), Options{})
	one, two := runClaims(), runClaims()
	two.Run = "run-2"
	r.chat(signed(t, signingKey, one), hello)
	if rep := r.report(signed(t, signingKey, two)); rep.Run != "run-2" || rep.Used != 0 {
		t.Errorf("%+v", rep)
	}
	// A second token for the same run continues its count.
	one.ExpiresAt = one.ExpiresAt.Add(time.Hour)
	if rep := r.report(signed(t, signingKey, one)); rep.Used != 15 || rep.MaxRunTokens != 100_000 {
		t.Errorf("%+v", rep)
	}
}

func TestLedgerForgetsOldRuns(t *testing.T) {
	l := newLedger(1)
	visit := func(run string, at time.Time) {
		c := runClaims()
		c.Run, c.ExpiresAt = run, at.Add(time.Hour)
		a, _ := l.enter(c, at)
		l.leave(a)
	}
	start := time.Now()
	visit("run-1", start)
	visit("run-2", start.Add(keepRuns))
	if len(l.runs) != 2 {
		t.Errorf("%d runs, the first was forgotten too early", len(l.runs))
	}
	visit("run-3", start.Add(keepRuns+2*time.Hour))
	if len(l.runs) != 2 || l.runs["run-1"] != nil {
		t.Errorf("%d runs, the first should be gone", len(l.runs))
	}
}

func TestSizeAndBodyTimeLimits(t *testing.T) {
	p := newProvider(t, answerWith(reply(1, 1)))
	r := newRig(t, upstreamAt(t, p.URL), Options{MaxBody: 1000,
		BodyTimeout: 100 * time.Millisecond})
	tok := signed(t, signingKey, runClaims())
	long := strings.Replace(hello, "hello", strings.Repeat("x", 2000), 1)
	if a := r.chat(tok, long); a.status != http.StatusRequestEntityTooLarge {
		t.Errorf("too long: %d %s", a.status, a.body)
	}
	chunked := func(body io.Reader) int {
		req, _ := http.NewRequest(http.MethodPost, r.url+chatPath, body)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			return 0
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if s := chunked(io.MultiReader(strings.NewReader(long))); s != 413 {
		t.Errorf("too long, without saying so: %d", s)
	}
	slow, w := io.Pipe()
	defer func() { _ = w.Close() }()
	if s := chunked(slow); s != http.StatusBadRequest && s != 0 {
		t.Errorf("too slow: %d", s)
	}
	if len(p.requests()) != 0 {
		t.Error("the provider was reached")
	}
}

// The deadline for reading a request must not end an answer that takes longer.
func TestAnAnswerMayOutlastTheBodyTimeout(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		answerWith(reply(10, 5))(w, r)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{BodyTimeout: 100 * time.Millisecond,
		WriteTimeout: 50 * time.Millisecond})
	tok := signed(t, signingKey, runClaims())
	for i := range 2 { // the second reuses the connection
		if a := r.chat(tok, hello); a.status != 200 || a.err != nil {
			t.Errorf("request %d: %d %v %s", i, a.status, a.err, a.body)
		}
	}
	// Nor may the deadline of an answer end the next one on the same connection.
	time.Sleep(100 * time.Millisecond)
	r.report(tok)
}
