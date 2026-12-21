package external

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// start runs the test binary as a misbehaving provider, with timings fit for a test.
func start(t *testing.T, mode string, change func(*Options)) *client {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	o, err := parseOptions(providers.KindNotification, providers.Deps{}, providers.Options{
		"command": self, "env": map[string]any{"GOBLINS_TEST_PROVIDER": mode,
			"GORACE": "atexit_sleep_ms=0"}})
	if err != nil {
		t.Fatal(err)
	}
	o.limits.cancelGrace, o.limits.stopGrace = 200*time.Millisecond, 200*time.Millisecond
	if change != nil {
		change(&o)
	}
	c, err := open(providers.KindNotification, "x", slog.New(slog.DiscardHandler), o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func waitDead(t *testing.T, cn *conn) error {
	t.Helper()
	select {
	case <-cn.dead:
		return cn.err
	case <-time.After(10 * time.Second):
		t.Fatal("the process is still running")
		return nil
	}
}

func TestIdleProviderThatHangsIsKilled(t *testing.T) {
	t.Parallel()
	c := start(t, "no-ping", func(o *Options) {
		o.limits.pingEvery, o.limits.pingWait = 50*time.Millisecond, 200*time.Millisecond
	})
	err := waitDead(t, c.conn)
	if !core.IsKind(err, core.KindTimeout) || !strings.Contains(err.Error(), "ping") {
		t.Fatalf("err = %v", err)
	}
}

func TestIdleProviderThatAnswersPingsStays(t *testing.T) {
	t.Parallel()
	c := start(t, "fine", func(o *Options) {
		o.limits.pingEvery, o.limits.pingWait = 20*time.Millisecond, 5*time.Second
	})
	select {
	case <-c.conn.dead:
		t.Fatalf("stopped: %v", c.conn.err)
	case <-time.After(500 * time.Millisecond):
	}
}

// It still answers pings, but one call never ends, even once cancelled.
func TestCallThatIgnoresCancellationEndsTheProcess(t *testing.T) {
	t.Parallel()
	c := start(t, "stubborn", func(o *Options) { o.Timeout = 100 * time.Millisecond })
	cn := c.conn
	if _, err := c.call(t.Context(), protocol.MethodNotify, struct{}{}); !core.IsKind(err,
		core.KindTimeout) {
		t.Fatalf("err = %v", err)
	}
	if err := waitDead(t, cn); !strings.Contains(err.Error(), "did not stop notification.notify") {
		t.Fatalf("err = %v", err)
	}
}

func TestCloseInsists(t *testing.T) {
	t.Parallel()
	c := start(t, "ignore-eof", nil)
	begin := time.Now()
	_ = c.Close()
	if d := time.Since(begin); d < 200*time.Millisecond || d > 5*time.Second {
		t.Fatalf("closed after %s", d)
	}
}

func TestFailuresSpaceOutRestarts(t *testing.T) {
	t.Parallel()
	c := &client{log: slog.New(slog.DiscardHandler), o: Options{limits: defaultLimits()}}
	now := time.Now()
	for _, want := range []time.Duration{1, 2, 4, 8, 16, 32, 60, 60} {
		c.failed(context.Canceled, now)
		if got := c.notUntil.Sub(now); got != want*time.Second {
			t.Fatalf("after %d failures: %s, want %ds", c.failures, got, want)
		}
	}
}

func TestLogsAreBoundedAndRedacted(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	c := &client{o: Options{secrets: map[string]core.Secret{"K": core.NewSecret("hunter22")}}}
	l := &lineLogger{log: slog.New(slog.NewTextHandler(&out, nil)), clean: c.redact}
	_, _ = l.Write([]byte("key hunter"))
	_, _ = l.Write([]byte("22\x1b[31m\n" + strings.Repeat("a", 1<<20) + "\n"))
	if s := out.String(); strings.Contains(s, "hunter22") || strings.Contains(s, "x1b") ||
		len(s) > 3*maxLogLine {
		t.Fatalf("%d bytes: %.300s", len(s), s)
	}
	out.Reset()
	_, _ = l.Write([]byte(strings.Repeat("noise\n", 10_000)))
	if n := strings.Count(out.String(), "\n"); n > maxLogLines+1 {
		t.Fatalf("%d lines logged", n)
	}
}
