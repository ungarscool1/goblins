package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json/jsontext"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ungarscool1/goblins/internal/netguard"
)

const (
	maxErrorBody = 64 << 10
	maxLine      = 4 << 20
	// maxStream is far above any answer. It stops an upstream that never ends one.
	maxStream = 256 << 20
)

// forwarder sends requests to one upstream.
type forwarder struct {
	upstream  Upstream
	url       string
	transport *http.Transport
	o         Options
}

func newForwarder(u Upstream, o Options) *forwarder {
	dialer := netguard.Dialer{AllowPrivate: u.AllowPrivate, Lookup: o.Lookup}
	return &forwarder{upstream: u, o: o,
		url: strings.TrimSuffix(u.BaseURL.String(), "/") + "/chat/completions",
		transport: &http.Transport{
			// No proxy, not even from the environment: the address checks happen here.
			Proxy: nil,
			DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
				host, port, err := net.SplitHostPort(addr)
				if err != nil {
					return nil, err
				}
				n, err := strconv.Atoi(port)
				if err != nil {
					return nil, err
				}
				return dialer.Dial(ctx, host, n)
			},
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout:    10 * time.Second,
			ForceAttemptHTTP2:      true,
			DisableCompression:     true,
			MaxResponseHeaderBytes: 64 << 10,
			IdleConnTimeout:        90 * time.Second,
		}}
}

// result is how one exchange went.
type result struct {
	// sent is false only if the provider cannot have seen the request.
	sent  bool
	usage *usage
	// status is the provider's, or 0 without an answer. reason is for the log.
	status int
	reason string
	// refused is set when the provider answered with an error.
	refused *UpstreamError
	// problem is what to tell the client, if nothing was written to it yet. broken means that
	// it was cut off during the answer.
	problem *problem
	broken  bool
}

// forward sends a request once. It uses the transport directly, which follows no redirect.
func (f *forwarder) forward(ctx context.Context, w http.ResponseWriter, c chat) result {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := time.AfterFunc(f.o.IdleTimeout, cancel)
	defer idle.Stop()
	var sent atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.url, bytes.NewReader(c.body))
	if err != nil {
		return result{reason: "invalid request", problem: unreachable()}
	}
	// Nothing the client sent is copied, so none of its headers can reach the provider.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Accept-Encoding", "identity")
	req.Header.Set("User-Agent", "goblins-model-gateway")
	if !f.upstream.APIKey.Empty() {
		req.Header.Set("Authorization", "Bearer "+f.upstream.APIKey.Reveal())
	}
	resp, err := f.transport.RoundTrip(req)
	if err != nil {
		return result{sent: sent.Load(), problem: unreachable(),
			reason: string(f.upstream.scrub([]byte(err.Error())))}
	}
	defer func() { _ = resp.Body.Close() }()
	res := f.relay(w, resp, func() { idle.Reset(f.o.IdleTimeout) })
	res.sent, res.status = true, resp.StatusCode
	return res
}

func unreachable() *problem {
	return refuse(http.StatusBadGateway, "upstream_unreachable",
		"the provider cannot be reached, or did not answer in time")
}

func (f *forwarder) relay(w http.ResponseWriter, resp *http.Response, alive func()) result {
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		p, seen := f.upstream.upstreamProblem(resp, body, f.o.Now())
		if seen.RetryAt != nil {
			wait := max(0, int64(seen.RetryAt.Sub(f.o.Now())/time.Second))
			w.Header().Set("Retry-After", strconv.FormatInt(wait, 10))
		}
		return result{refused: &seen, problem: p, reason: "provider error"}
	}
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if kind == "text/event-stream" {
		return f.stream(w, resp.Body, alive)
	}
	return f.whole(w, resp.Body)
}

// whole relays an answer that is not streamed.
func (f *forwarder) whole(w http.ResponseWriter, from io.Reader) result {
	bad := func(reason string) result {
		return result{reason: reason, problem: refuse(http.StatusBadGateway,
			"upstream_invalid_reply", "the provider's answer cannot be used")}
	}
	body, err := io.ReadAll(io.LimitReader(from, f.o.MaxBody+1))
	switch {
	case err != nil:
		return bad("answer cut")
	case int64(len(body)) > f.o.MaxBody:
		return bad("answer too large")
	case !jsontext.Value(body).IsValid():
		return bad("answer is not JSON")
	}
	clean, ok := f.upstream.redact(body)
	if !ok {
		return bad("answer holds the key")
	}
	res := result{usage: parseUsage(body)}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(f.o.WriteTimeout))
	if _, err := w.Write(clean); err != nil {
		res.reason = "client gone"
	}
	return res
}

// stream relays server-sent events as they come. Usage counts only once the stream has said
// that it is done: some providers send running counts, and a stream that was cut cost more
// than the last of them.
func (f *forwarder) stream(w http.ResponseWriter, from io.Reader, alive func()) result {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	conn := http.NewResponseController(w)
	lines := bufio.NewReaderSize(io.LimitReader(from, maxStream), 64<<10)
	var last *usage
	for {
		line, err := readLine(lines)
		alive()
		data, _ := bytes.CutPrefix(line, []byte("data:"))
		if string(bytes.TrimSpace(data)) == "[DONE]" {
			// Nothing follows, so there is no reason to wait for the provider to hang up.
			_ = send(conn, w, []byte("data: [DONE]\n"), f.o.WriteTimeout)
			_ = send(conn, w, []byte("\n"), f.o.WriteTimeout)
			return result{usage: last}
		}
		if u := parseUsage(data); u != nil {
			last = u
		}
		clean, ok := f.upstream.redactLine(line)
		if !ok && err == nil {
			return result{reason: "stream has a line that cannot be checked", broken: true}
		}
		// A line that was cut short may be refused too. Then only its end is reported.
		if send(conn, w, clean, f.o.WriteTimeout) != nil {
			return result{reason: "client gone", broken: true}
		}
		if errors.Is(err, io.EOF) {
			return result{reason: "stream ended without saying so"}
		}
		if err != nil {
			return result{reason: "stream cut", broken: true}
		}
	}
}

// redactLine removes the key from one line of a stream. It reports false for a line it cannot
// check: an event may spread JSON over several lines, or over carriage returns, but providers of
// Chat Completions send one JSON value on one line.
func (u Upstream) redactLine(line []byte) ([]byte, bool) {
	if bytes.IndexByte(bytes.TrimRight(line, "\r\n"), '\r') >= 0 {
		return nil, false
	}
	field, data, _ := bytes.Cut(line, []byte(":"))
	switch string(bytes.TrimRight(field, "\r\n")) {
	case "", "event", "id", "retry": // An empty field is a blank line or a comment.
		return u.scrub(line), true
	case "data":
	default:
		return nil, false
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return line, true
	}
	if !jsontext.Value(data).IsValid(lenient) {
		return nil, false
	}
	clean, ok := u.redact(data)
	if !ok {
		return nil, false
	}
	return append(line[:len(line)-len(data)], clean...), true
}

// send writes a line, and lets the client have each event as soon as it is whole.
func send(conn *http.ResponseController, w io.Writer, line []byte, limit time.Duration) error {
	_ = conn.SetWriteDeadline(time.Now().Add(limit))
	if _, err := w.Write(line); err != nil {
		return err
	}
	if len(bytes.TrimSpace(line)) > 0 {
		return nil
	}
	return conn.Flush()
}

var errLine = errors.New("line too long")

func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		line = append(line, part...)
		if len(line) > maxLine {
			return nil, errLine
		}
		if !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}
