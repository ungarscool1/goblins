package gateway

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/observability"
	"github.com/ungarscool1/goblins/internal/runtoken"
)

// canaryKey stands for the billable key. It has no shape a redactor could recognize, so only
// the gateway's own care keeps it out of anything a workload or a log gets. The slash is there
// because JSON may escape it.
const canaryKey = "Canary/BillableKey"

var signingKey = core.NewSecret(strings.Repeat("s", 40))

// seen is one request as the provider got it.
type seen struct {
	header http.Header
	path   string
	body   map[string]any
}

// provider is a fake upstream that records what it serves.
type provider struct {
	*httptest.Server
	mu     sync.Mutex
	seen   []seen
	billed int64
}

func (p *provider) requests() []seen {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]seen(nil), p.seen...)
}

func (p *provider) bill(n int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.billed += n
}

func (p *provider) total() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.billed
}

func newProvider(t *testing.T, answer http.HandlerFunc) *provider {
	t.Helper()
	p := &provider{}
	p.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		s := seen{header: r.Header.Clone(), path: r.URL.RequestURI()}
		_ = json.Unmarshal(raw, &s.body)
		p.mu.Lock()
		p.seen = append(p.seen, s)
		p.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(raw))
		answer(w, r)
	}))
	t.Cleanup(p.Close)
	return p
}

func reply(input, output int) string {
	return fmt.Sprintf(`{"choices":[{"message":{"role":"assistant","content":"hi"}}],`+
		`"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d}}`,
		input, output, input+output)
}

func answerWith(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	}
}

// buffer is a log that many goroutines write to.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// rig is a gateway in front of a fake provider.
type rig struct {
	t   *testing.T
	gw  *Gateway
	url string
	log *buffer
}

func upstreamAt(t *testing.T, address string) Upstream {
	t.Helper()
	u, err := url.Parse(address + "/v1")
	if err != nil {
		t.Fatal(err)
	}
	return Upstream{BaseURL: u, APIKey: core.NewSecret(canaryKey), AllowPrivate: true,
		Models: []string{"m1", "m2"}}
}

// newRig starts a gateway that is past its first seconds, unless o sets a clock.
func newRig(t *testing.T, up Upstream, o Options) *rig {
	t.Helper()
	r := &rig{t: t, log: &buffer{}}
	log, err := observability.NewLogger(r.log, observability.LogOptions{Level: "debug"})
	if err != nil {
		t.Fatal(err)
	}
	started := o.Now
	if started == nil {
		o.Now = func() time.Time { return time.Now().Add(-time.Minute) }
	}
	o.Log = log
	o.Config = Config{RunTokenKey: signingKey, Upstreams: map[string]Upstream{"up": up}}
	if r.gw, err = New(o); err != nil {
		t.Fatal(err)
	}
	if started == nil {
		r.gw.o.Now, r.gw.tokens.Now = time.Now, time.Now
		for _, f := range r.gw.upstreams {
			f.o.Now = time.Now
		}
	}
	srv := httptest.NewUnstartedServer(r.gw)
	srv.Config.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	srv.Start()
	t.Cleanup(srv.Close)
	t.Cleanup(func() {
		if s := r.log.String(); strings.Contains(s, canaryKey) ||
			strings.Contains(s, "goblins_run1_") {
			t.Errorf("the log holds a credential:\n%s", s)
		}
	})
	r.url = srv.URL
	return r
}

func runClaims() runtoken.Claims {
	now := time.Now()
	return runtoken.Claims{Run: "run-1", Upstream: "up", Models: []string{"m1"}, IssuedAt: now,
		ExpiresAt: now.Add(time.Hour), MaxRunTokens: 100_000, MaxOutputTokens: 100,
		MaxInFlight: 1}
}

func signed(t *testing.T, key core.Secret, c runtoken.Claims) string {
	t.Helper()
	tok, err := runtoken.Sign(key, c)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

// answer is what the workload gets back.
type answer struct {
	status int
	header http.Header
	body   string
	err    error
}

func (a answer) code() string {
	var e errorBody
	_ = json.Unmarshal([]byte(a.body), &e)
	return e.Error.Code
}

func (r *rig) do(ctx context.Context, method, path, token, body string) answer {
	req, err := http.NewRequestWithContext(ctx, method, r.url+path, strings.NewReader(body))
	if err != nil {
		return answer{err: err}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return answer{err: err}
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	a := answer{status: resp.StatusCode, header: resp.Header, body: string(data), err: err}
	if strings.Contains(fmt.Sprint(a.header)+a.body, canaryKey) || decodesToKey(a.body) {
		r.t.Errorf("the workload got the key: %v %s", a.header, a.body)
	}
	return a
}

// decodesToKey looks for the key as a client finds it, in the strings of an answer or of the
// events of a stream. It does not use the gateway's own way of reading JSON.
func decodesToKey(body string) bool {
	for _, text := range append(strings.Split(body, "\n"), body) {
		var v any
		text = strings.TrimPrefix(text, "data:")
		if json.Unmarshal([]byte(text), &v, lenient) == nil &&
			strings.Contains(fmt.Sprintf("%v", v), canaryKey) {
			return true
		}
	}
	return false
}

func (r *rig) chat(token, body string) answer {
	return r.do(context.Background(), http.MethodPost, chatPath, token, body)
}

func (r *rig) report(token string) Report {
	r.t.Helper()
	a := r.do(context.Background(), http.MethodGet, usagePath, token, "")
	var rep Report
	if err := json.Unmarshal([]byte(a.body), &rep); err != nil || a.status != http.StatusOK {
		r.t.Fatalf("report: %d %s", a.status, a.body)
	}
	return rep
}

// settled waits for every request of a run to end, as those of clients that left end late.
func (r *rig) settled(token string) Report {
	r.t.Helper()
	for range 500 {
		if rep := r.report(token); rep.Reserved == 0 {
			return rep
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.t.Fatal("a reservation was never settled")
	return Report{}
}

const hello = `{"model":"m1","messages":[{"role":"user","content":"hello"}]}`

func to(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(context.Context, string) ([]netip.Addr, error) {
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}
