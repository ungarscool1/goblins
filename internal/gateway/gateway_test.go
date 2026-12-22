package gateway

import (
	"context"
	"crypto/x509"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtoken"
)

func TestTheCredentialIsReplacedAndNothingElseIsForwarded(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "a=b")
		w.Header().Set("X-Provider", "yes")
		answerWith(reply(10, 5))(w, r)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	tok := signed(t, signingKey, runClaims())
	req, _ := http.NewRequest(http.MethodPost, r.url+chatPath, strings.NewReader(hello))
	for k, v := range map[string]string{"Authorization": "Bearer " + tok, "X-Api-Key": "mine",
		"Api-Key": "mine", "Cookie": "c=d", "Proxy-Authorization": "Basic eA==",
		"Connection": "X-Hop", "X-Hop": "1", "X-Forwarded-For": "1.2.3.4", "Te": "trailers",
		"OpenAI-Organization": "org", "User-Agent": "workload"} {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Set-Cookie") != "" ||
		resp.Header.Get("X-Provider") != "" {
		t.Errorf("reply: %d %v", resp.StatusCode, resp.Header)
	}
	got := p.requests()[0]
	if got.path != "/v1/chat/completions" ||
		got.header.Get("Authorization") != "Bearer "+canaryKey {
		t.Errorf("sent to %s with %q", got.path, got.header.Get("Authorization"))
	}
	allowed := []string{"Accept", "Accept-Encoding", "Authorization", "Content-Length",
		"Content-Type", "User-Agent"}
	for name, v := range got.header {
		if !slices.Contains(allowed, name) || strings.Contains(strings.Join(v, ""), "workload") {
			t.Errorf("the provider got %s: %v", name, v)
		}
	}
}

func TestAnUpstreamWithoutAKeyGetsNone(t *testing.T) {
	p := newProvider(t, answerWith(reply(10, 5)))
	up := upstreamAt(t, p.URL)
	up.APIKey = core.Secret{}
	r := newRig(t, up, Options{})
	c := runClaims()
	c.MaxRunTokens = 0
	if a := r.chat(signed(t, signingKey, c), hello); a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if _, ok := p.requests()[0].header["Authorization"]; ok {
		t.Error("the run token went to the provider")
	}
}

func TestTokensThatAreRefused(t *testing.T) {
	p := newProvider(t, answerWith(reply(1, 1)))
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	with := func(change func(*runtoken.Claims)) string {
		c := runClaims()
		change(&c)
		return signed(t, signingKey, c)
	}
	good := with(func(*runtoken.Claims) {})
	for name, tt := range map[string]struct {
		token  string
		status int
		code   string
	}{
		"none":    {"", 401, "run_token_rejected"},
		"altered": {good[:40] + "x" + good[41:], 401, "run_token_rejected"},
		"foreign": {signed(t, core.NewSecret(strings.Repeat("f", 40)), runClaims()), 401,
			"run_token_rejected"},
		"provider key": {canaryKey, 401, "run_token_rejected"},
		"expired": {with(func(c *runtoken.Claims) {
			c.IssuedAt, c.ExpiresAt = c.IssuedAt.Add(-20*time.Second),
				c.IssuedAt.Add(-10*time.Second)
		}), 401, "run_token_rejected"},
		"signed before the start": {with(func(c *runtoken.Claims) {
			c.IssuedAt = c.IssuedAt.Add(-time.Hour)
		}), 401, "run_token_rejected"},
		"other upstream": {with(func(c *runtoken.Claims) { c.Upstream = "else" }), 403,
			"upstream_not_allowed"},
		"model not in the token": {with(func(c *runtoken.Claims) { c.Models = []string{"m2"} }), 403,
			"model_not_allowed"},
		"no limit with a billed upstream": {with(func(c *runtoken.Claims) { c.MaxRunTokens = 0 }),
			403, "limit_required"},
	} {
		if a := r.chat(tt.token, hello); a.status != tt.status || a.code() != tt.code {
			t.Errorf("%s: %d %s", name, a.status, a.body)
		}
	}
	if a := r.do(context.Background(), http.MethodGet, usagePath, "", ""); a.status != 401 {
		t.Errorf("report without a token: %d", a.status)
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests reached the provider", n)
	}
}

func TestOtherPathsAndMethodsAreRefused(t *testing.T) {
	p := newProvider(t, answerWith(reply(1, 1)))
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	tok := signed(t, signingKey, runClaims())
	for _, tt := range []struct {
		method, path string
		status       int
	}{
		{"GET", chatPath, 405}, {"DELETE", chatPath, 405}, {"POST", usagePath, 405},
		{"POST", "/v1/responses", 404}, {"POST", "/v1/completions", 404},
		{"GET", "/v1/models", 404}, {"POST", "/v1/files", 404},
		{"POST", chatPath + "/", 404}, {"POST", "/v1/../v1/chat/completions", 404},
		{"POST", "/" + chatPath, 404}, {"POST", chatPath + "?api-version=1", 404},
		{"GET", "/", 404},
	} {
		if a := r.do(context.Background(), tt.method, tt.path, tok, hello); a.status != tt.status {
			t.Errorf("%s %s: %d", tt.method, tt.path, a.status)
		}
	}
	if n := len(p.requests()); n != 0 {
		t.Errorf("%d requests reached the provider", n)
	}
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	other := newProvider(t, answerWith(reply(1, 1)))
	p := newProvider(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/?k="+canaryKey, http.StatusTemporaryRedirect)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	a := r.chat(signed(t, signingKey, runClaims()), hello)
	if a.status != http.StatusBadGateway || a.header.Get("Location") != "" {
		t.Errorf("%d %v %s", a.status, a.header, a.body)
	}
	if len(other.requests()) != 0 {
		t.Error("the redirect was followed")
	}
}

// Names are checked after they are resolved, so a DNS answer cannot send the key inside.
func TestPrivateAddressesAreRefused(t *testing.T) {
	p := newProvider(t, answerWith(reply(1, 1)))
	_, port, _ := net.SplitHostPort(p.Listener.Addr().String())
	for _, addrs := range [][]string{{"127.0.0.1"}, {"10.0.0.8"}, {"169.254.169.254"},
		{"::1"}, {"::ffff:127.0.0.1"}, {"93.184.216.34", "127.0.0.1"}} {
		up := upstreamAt(t, "https://provider.test:"+port)
		up.AllowPrivate = false
		r := newRig(t, up, Options{Lookup: to(addrs...)})
		tok := signed(t, signingKey, runClaims())
		if a := r.chat(tok, hello); a.code() != "upstream_unreachable" {
			t.Errorf("%v: %d %s", addrs, a.status, a.body)
		}
		if !strings.Contains(r.log.String(), "private address") {
			t.Errorf("%v: the log does not say why: %s", addrs, r.log)
		}
		if rep := r.report(tok); rep.Used != 0 || rep.Reserved != 0 || rep.Requests != 0 {
			t.Errorf("%v: a request that was never sent counted: %+v", addrs, rep)
		}
	}
	if len(p.requests()) != 0 {
		t.Error("the provider was reached")
	}
	r := newRig(t, upstreamAt(t, "http://provider.test:"+port), Options{Lookup: to("127.0.0.1")})
	if a := r.chat(signed(t, signingKey, runClaims()), hello); a.status != http.StatusOK {
		t.Errorf("with allow_private: %d %s", a.status, a.body)
	}
}

func TestCertificatesAreVerified(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) { answerWith(reply(10, 5))(w, r) }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	r := newRig(t, upstreamAt(t, srv.URL), Options{})
	tok := signed(t, signingKey, runClaims())
	if a := r.chat(tok, hello); a.code() != "upstream_unreachable" {
		t.Errorf("unknown authority: %d %s", a.status, a.body)
	}
	if !strings.Contains(r.log.String(), "certificate") {
		t.Errorf("log: %s", r.log)
	}
	if rep := r.report(tok); rep.Used != 0 {
		t.Errorf("a request that was never sent counted: %+v", rep)
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	trusting := newRig(t, upstreamAt(t, srv.URL), Options{})
	trusting.gw.upstreams["up"].transport.TLSClientConfig.RootCAs = roots
	if a := trusting.chat(tok, hello); a.status != http.StatusOK {
		t.Errorf("known authority: %d %s", a.status, a.body)
	}
	if rep := trusting.report(tok); rep.Used != 15 {
		t.Errorf("over TLS: %+v", rep)
	}
}

// Providers repeat what they got in errors. None of it may reach the workload or the log.
func TestTheKeyNeverComesBack(t *testing.T) {
	errorReply := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Key", canaryKey)
			w.Header().Set("Retry-After", canaryKey)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, body)
		}
	}
	cases := map[string]http.HandlerFunc{
		"401": errorReply(401, `{"error":{"message":"bad key `+canaryKey+`","code":"`+
			canaryKey+`"}}`),
		"400":         errorReply(400, `{"error":{"message":"key `+canaryKey+` cannot do this"}}`),
		"escaped":     errorReply(400, `{"error":{"message":"key \u0043anary\/BillableKey"}}`),
		"plain text":  errorReply(500, "failed for "+canaryKey),
		"answer":      answerWith(`{"choices":[],"debug":"` + canaryKey + `"}`),
		"broken JSON": answerWith(`{"debug":"` + canaryKey),
		"stream":      streamOf("data: {\"k\":\"" + canaryKey + "\"}\n\ndata: [DONE] \n\n"),
		"other lines": streamOf(": " + canaryKey + "\nevent: " + canaryKey +
			"\n\ndata: [DONE]\n\n"),
		"cut": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	}
	for style, key := range escapedKeys {
		for place, body := range map[string]string{
			"value":   `{"choices":[],"debug":["x ` + key + ` y"]}`,
			"content": `{"choices":[{"message":{"content":"` + key + `"}}]}`,
			"name":    `{"choices":[],"debug":{"` + key + `":1}}`,
		} {
			cases["answer, "+place+", "+style] = answerWith(body)
			cases["stream, "+place+", "+style] = streamOf("data: " + body +
				"\n\ndata: [DONE]\n\n")
		}
	}
	for name, h := range cases {
		r := newRig(t, upstreamAt(t, newProvider(t, h).URL), Options{})
		tok := signed(t, signingKey, runClaims())
		a := r.chat(tok, hello) // chat and the rig's cleanup look for the key
		if a.body == "" && a.err == nil {
			t.Errorf("%s: empty answer", name)
		}
		if strings.Contains(name, ", ") && !strings.Contains(a.body, redacted) {
			t.Errorf("%s: %q %v", name, a.body, a.err)
		}
		r.report(tok)
	}
}

func TestProviderErrorsReachTheClientAndTheReport(t *testing.T) {
	p := newProvider(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "120")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"error":{"message":"slow down","type":"requests",`+
			`"code":"insufficient_quota"}}`)
	})
	r := newRig(t, upstreamAt(t, p.URL), Options{})
	tok := signed(t, signingKey, runClaims())
	a := r.chat(tok, hello)
	if a.status != 429 || a.code() != "insufficient_quota" ||
		!strings.Contains(a.body, "slow down") || a.header.Get("Retry-After") == "" {
		t.Errorf("%d %v %s", a.status, a.header, a.body)
	}
	e := r.report(tok).UpstreamError
	if e == nil || e.Status != 429 || e.Code != "insufficient_quota" || e.RetryAt == nil {
		t.Errorf("report: %+v", e)
	}
}

func TestHealthWaitsForTheFirstUsableToken(t *testing.T) {
	now := time.Now()
	r := newRig(t, upstreamAt(t, "http://127.0.0.1:1"), Options{
		Now: func() time.Time { return now }})
	get := func() int {
		return r.do(context.Background(), http.MethodGet, healthPath, "", "").status
	}
	if s := get(); s != http.StatusServiceUnavailable {
		t.Errorf("at once: %d", s)
	}
	later := newRig(t, upstreamAt(t, "http://127.0.0.1:1"), Options{})
	if a := later.do(context.Background(), http.MethodGet, healthPath, "", ""); a.status != 200 {
		t.Errorf("later: %d", a.status)
	}
}

func TestCanaryAcceptsAndSaysNothing(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- ServeCanary(ln) }()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(5 * time.Second))
	if data, err := io.ReadAll(c); err != nil || len(data) != 0 {
		t.Errorf("read %q, %v", data, err)
	}
	_ = ln.Close()
	if err := <-ended; err == nil {
		t.Error("a closed canary did not report it")
	}
}
