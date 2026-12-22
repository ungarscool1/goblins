package gateway

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/ungarscool1/goblins/internal/runtoken"
)

// keepRuns is how long a run's count outlives its last token, so that the orchestrator can
// still read it. Until then a new token for the same run continues the old count.
const keepRuns = 24 * time.Hour

// ledger counts what each run uses. It lives in memory: the gateway refuses tokens signed
// before it started, so losing the ledger never resets a limit.
type ledger struct {
	mu   sync.Mutex
	runs map[string]*account
	// queue is how many requests of one run may wait for a slot.
	queue int
	swept time.Time
}

type account struct {
	// places counts requests being served or waiting, active those with a slot.
	places  int
	active  int
	waiting []chan struct{}
	expires time.Time
	report  Report
}

// Report is what a run used. Input, output and unreported tokens add up to Used.
type Report struct {
	Run      string `json:"run"`
	Upstream string `json:"upstream"`
	// Requests counts those sent to the provider.
	Requests    int64 `json:"requests"`
	Input       int64 `json:"input_tokens"`
	CachedInput int64 `json:"cached_input_tokens"`
	Output      int64 `json:"output_tokens"`
	// Unreported counts requests whose use the provider did not say, by their reservation.
	Unreported int64 `json:"unreported_tokens"`
	Used       int64 `json:"used_tokens"`
	// Reserved is held by requests still in progress.
	Reserved     int64 `json:"reserved_tokens"`
	MaxRunTokens int64 `json:"max_run_tokens"`
	// LimitReached says that a request was refused because of MaxRunTokens.
	LimitReached bool `json:"limit_reached"`
	// UpstreamError is set when the provider refused the last request.
	UpstreamError *UpstreamError `json:"upstream_error,omitempty"`
}

// UpstreamError is how the provider refused a request.
type UpstreamError struct {
	Status int    `json:"status"`
	Code   string `json:"code,omitempty"`
	// RetryAt is when the provider said to try again.
	RetryAt *time.Time `json:"retry_at,omitempty"`
}

func newLedger(queue int) *ledger {
	return &ledger{runs: map[string]*account{}, queue: queue}
}

// open returns the account of a token's run. The caller holds the lock.
func (l *ledger) open(c runtoken.Claims) *account {
	a := l.runs[c.Run]
	if a == nil {
		a = &account{}
		l.runs[c.Run] = a
	}
	if c.ExpiresAt.After(a.expires) {
		a.expires = c.ExpiresAt
	}
	return a
}

// sweep forgets runs nobody can ask about any more. The caller holds the lock.
func (l *ledger) sweep(now time.Time) {
	if now.Sub(l.swept) < time.Hour {
		return
	}
	l.swept = now
	for name, a := range l.runs {
		if a.places == 0 && now.After(a.expires.Add(keepRuns)) {
			delete(l.runs, name)
		}
	}
}

// enter takes a place for one request, served or waiting, or refuses at once. It bounds what
// a run can make the gateway hold in memory.
func (l *ledger) enter(c runtoken.Claims, now time.Time) (*account, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sweep(now)
	a := l.open(c)
	if a.places >= c.MaxInFlight+l.queue {
		return nil, false
	}
	a.places++
	return a, true
}

func (l *ledger) leave(a *account) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a.places--
}

// acquire waits for a slot, in order of arrival, until ctx ends.
func (l *ledger) acquire(ctx context.Context, a *account, slots int) error {
	l.mu.Lock()
	if a.active < slots && len(a.waiting) == 0 {
		a.active++
		l.mu.Unlock()
		return nil
	}
	turn := make(chan struct{})
	a.waiting = append(a.waiting, turn)
	l.mu.Unlock()
	select {
	case <-turn:
		return nil
	case <-ctx.Done():
	}
	l.mu.Lock()
	i := slices.Index(a.waiting, turn)
	if i >= 0 {
		a.waiting = slices.Delete(a.waiting, i, i+1)
	}
	l.mu.Unlock()
	if i < 0 {
		// The slot was handed over just as ctx ended.
		l.release(a)
	}
	return ctx.Err()
}

// release hands the slot to the next in line, if any.
func (l *ledger) release(a *account) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(a.waiting) > 0 {
		close(a.waiting[0])
		a.waiting = a.waiting[1:]
		return
	}
	a.active--
}

// reserve sets tokens aside for a request before it is sent, or refuses it when they do not
// fit. Counting after the answer would let requests sent together all pass.
func (l *ledger) reserve(a *account, tokens, limit int64) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if limit > 0 && a.report.Used+a.report.Reserved+tokens > limit {
		a.report.LimitReached = true
		return false
	}
	a.report.Reserved += tokens
	return true
}

// cancel returns a reservation whose request never left the gateway.
func (l *ledger) cancel(a *account, tokens int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a.report.Reserved -= tokens
}

// settle replaces a reservation with what the provider reported. Without a report, the whole
// reservation stays counted.
func (l *ledger) settle(a *account, tokens int64, res result) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := &a.report
	r.Reserved -= tokens
	r.Requests++
	r.UpstreamError = res.refused
	u := res.usage
	if u == nil {
		r.Unreported += tokens
		r.Used += tokens
		return
	}
	r.Input += u.input
	r.CachedInput += u.cached
	r.Output += u.output
	r.Used += u.input + u.output
}

// report describes the run a token names. A run the gateway has not seen used nothing.
func (l *ledger) report(c runtoken.Claims) Report {
	l.mu.Lock()
	defer l.mu.Unlock()
	var r Report
	if a := l.runs[c.Run]; a != nil {
		r = a.report
	}
	r.Run, r.Upstream, r.MaxRunTokens = c.Run, c.Upstream, c.MaxRunTokens
	return r
}
