package external_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/external"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

// misbehave is a provider written against the wire format alone, with one flaw per mode.
func misbehave(mode string) {
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(nil, protocol.MaxRequestBytes)
	say := func(format string, args ...any) { fmt.Printf(format+"\n", args...) }
	for in.Scan() {
		var m protocol.Message
		if err := json.Unmarshal(in.Bytes(), &m); err != nil {
			os.Exit(9)
		}
		if m.ID == nil {
			continue
		}
		if m.Method == protocol.MethodPing {
			if mode != "no-ping" {
				say(`{"jsonrpc":"2.0","id":%d,"result":{}}`, *m.ID)
			}
			continue
		}
		if m.Method == protocol.MethodInitialize {
			if !hello(mode, *m.ID, m.Params, say) {
				return
			}
			continue
		}
		answerBadly(mode, *m.ID, m, say)
	}
	if mode == "ignore-eof" {
		time.Sleep(time.Hour)
	}
}

func hello(mode string, id int64, params json.RawMessage, say func(string, ...any)) bool {
	version, kinds := 1, `"notification","tracker","event_source"`
	switch mode {
	case "future":
		say(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"no",`+
			`"data":{"kind":"unsupported","protocol_versions":[7,8]}}}`, id)
		return true
	case "ignores-versions":
		version = 9
	case "wrong-kind":
		kinds = `"scm"`
	case "silent":
		return true
	case "exit-early":
		fmt.Fprintln(os.Stderr, "cannot load my library")
		os.Exit(4)
	case "not-a-provider":
		say("Usage: something [flags]")
		return false
	case "refuses":
		var in protocol.InitializeParams
		_ = json.Unmarshal(params, &in)
		say(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"bad key %s\nsecond line",`+
			`"data":{"kind":"invalid"}}}`, id, in.Secrets["KEY"])
		return true
	}
	caps := `"tracker.permissions","events.poll","from.the.future"`
	if marker := os.Getenv("MARKER"); mode == "shrinks" {
		if _, err := os.Stat(marker); err == nil {
			caps = ``
		}
		_ = os.WriteFile(marker, nil, 0o600)
	}
	say(`{"jsonrpc":"2.0","id":%d,"result":{"protocol_version":%d,"name":"bad","kinds":[%s],`+
		`"capabilities":[%s],"unknown_field":true}}`, id, version, kinds, caps)
	return true
}

func answerBadly(mode string, id int64, m protocol.Message, say func(string, ...any)) {
	result := func(v string) { say(`{"jsonrpc":"2.0","id":%d,"result":%s}`, id, v) }
	switch mode {
	case "crash", "shrinks":
		os.Exit(3)
	case "crash-once":
		if _, err := os.Stat(os.Getenv("MARKER")); err != nil {
			_ = os.WriteFile(os.Getenv("MARKER"), nil, 0o600)
			os.Exit(3)
		}
		result(`{}`)
	case "hang":
		time.Sleep(time.Hour)
	case "slow":
		time.Sleep(time.Second)
		result(`{}`)
	case "stubborn": // answers everything but this
	case "oversized":
		say(`{"jsonrpc":"2.0","id":%d,"result":{"x":"%s"}}`, id,
			strings.Repeat("a", protocol.MaxMessageBytes))
	case "endless":
		for {
			fmt.Print(strings.Repeat("a", 1<<16))
		}
	case "malformed":
		say(`{"jsonrpc":"2.0","id":%d,"result":`, id)
	case "wrong-id":
		say(`{"jsonrpc":"2.0","id":%d,"result":{}}`, id+100)
	case "calls-back":
		say(`{"jsonrpc":"2.0","id":1,"method":"store.delete","params":{}}`)
	case "both":
		say(`{"jsonrpc":"2.0","id":%d,"result":{},"error":{"code":1,"message":"x"}}`, id)
	case "too-many":
		items := strings.TrimSuffix(strings.Repeat(`{},`, 6000), ",")
		for range 2 {
			say(`{"jsonrpc":"2.0","method":"partial","params":{"id":%d,"items":[%s]}}`, id, items)
		}
		result(`{}`)
	case "error":
		say(`{"jsonrpc":"2.0","id":%d,"error":%s}`, id, os.Getenv("ERROR"))
	case "result":
		result(os.Getenv("RESULT"))
	case "environ":
		env, _ := json.Marshal(strings.Join(os.Environ(), "|"))
		say(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":%s,`+
			`"data":{"kind":"conflict"}}}`, id, env)
	case "parent":
		_, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", os.Getppid()))
		say(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"denied=%t",`+
			`"data":{"kind":"conflict"}}}`, id, errors.Is(err, os.ErrPermission))
	case "children":
		cmd := exec.Command("/bin/sleep", "300")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		_ = cmd.Start()
		say(`{"jsonrpc":"2.0","id":%d,"error":{"code":-32000,"message":"%d",`+
			`"data":{"kind":"conflict"}}}`, id, cmd.Process.Pid)
	default:
		result(`{}`)
	}
	_ = m
}

func bad(t *testing.T, mode string, extra providers.Options) providers.Options {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Under -race, a process otherwise takes a second to exit.
	env := map[string]any{"GOBLINS_TEST_PROVIDER": mode, "GORACE": "atexit_sleep_ms=0",
		"MARKER": filepath.Join(t.TempDir(), "marker")}
	opts := providers.Options{"command": self, "env": env}
	for k, v := range extra {
		if k == "env" {
			for name, value := range v.(map[string]any) {
				env[name] = value
			}
			continue
		}
		opts[k] = v
	}
	return opts
}

func badNotifier(t *testing.T, mode string, extra providers.Options) core.NotificationProvider {
	t.Helper()
	return mustBuild[core.NotificationProvider](t, providers.KindNotification,
		bad(t, mode, extra))
}

func wantError(t *testing.T, err error, kind core.ErrorKind, text string) {
	t.Helper()
	if !core.IsKind(err, kind) || !strings.Contains(core.UserMessage(err), text) {
		t.Fatalf("error = %v (%s), want %s saying %q", err, core.KindOf(err), kind, text)
	}
}

func TestStartupFailuresSayWhatIsWrong(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode string
		kind core.ErrorKind
		want string
	}{
		{"future", core.KindInvalid, "speaks protocol versions [7 8], and this Goblins speaks [1]"},
		{"ignores-versions", core.KindInvalid, "speaks protocol versions [9]"},
		{"wrong-kind", core.KindInvalid, "is not a notification provider"},
		{"silent", core.KindTimeout, "did not answer initialize within 500ms"},
		{"exit-early", core.KindTransient, "exit status 4"},
		{"not-a-provider", core.KindInternal, "is not JSON-RPC"},
		{"refuses", core.KindInvalid, `provider "x": bad key [REDACTED] second line`},
	} {
		t.Run(c.mode, func(t *testing.T) {
			t.Parallel()
			extra := providers.Options{
				"secrets": []any{map[string]any{"name": "KEY", "env": "OTHER"}}}
			if c.mode == "silent" {
				extra["start_timeout"] = "500ms"
			}
			_, err := build[core.NotificationProvider](t, providers.KindNotification,
				bad(t, c.mode, extra))
			wantError(t, err, c.kind, c.want)
		})
	}
}

func TestCallFailuresAreClassified(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		mode string
		kind core.ErrorKind
		want string
	}{
		{"crash", core.KindTransient, "stopped unexpectedly, with exit status 3"},
		{"hang", core.KindTimeout, "did not answer notification.notify within 500ms"},
		{"oversized", core.KindInternal, "over 8388608 bytes"},
		{"endless", core.KindInternal, "over 8388608 bytes"},
		{"malformed", core.KindInternal, "is not JSON-RPC"},
		{"wrong-id", core.KindInternal, "which is not running"},
		{"calls-back", core.KindInternal, "it called store.delete, and a provider only answers"},
		{"both", core.KindInternal, "either a result or an error"},
	} {
		t.Run(c.mode, func(t *testing.T) {
			t.Parallel()
			extra := providers.Options{}
			if c.mode == "hang" {
				extra["timeout"] = "500ms"
			}
			n := badNotifier(t, c.mode, extra)
			wantError(t, n.Notify(t.Context(), core.Notification{}), c.kind, c.want)
		})
	}
}

func TestProviderErrorsAreUntrusted(t *testing.T) {
	t.Parallel()
	soon := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	for _, c := range []struct {
		name, wire string
		kind       core.ErrorKind
		want       string
		retry      time.Time
	}{
		{"classified", `{"code":-32000,"message":"slow down","data":{"kind":"rate_limited",` +
			`"retry_at":"` + soon.Format(time.RFC3339) + `"}}`, core.KindRateLimited,
			"slow down", soon},
		{"far away", `{"code":-32000,"message":"x","data":{"kind":"rate_limited",` +
			`"retry_at":"2999-01-01T00:00:00Z"}}`, core.KindRateLimited, "x", time.Time{}},
		// It would pause an agent's account.
		{"quota", `{"code":-32000,"message":"x","data":{"kind":"quota_exhausted"}}`,
			core.KindInternal, "x", time.Time{}},
		{"unknown", `{"code":-32000,"message":"x","data":{"kind":"odd"}}`, core.KindInternal,
			"x", time.Time{}},
		{"method", `{"code":-32601,"message":"no such method"}`, core.KindUnsupported,
			"no such method", time.Time{}},
		{"long", `{"code":1,"message":"` + strings.Repeat("a", 5000) + `"}`, core.KindInternal,
			"…", time.Time{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			n := badNotifier(t, "error",
				providers.Options{"env": map[string]any{"ERROR": c.wire}})
			err := n.Notify(t.Context(), core.Notification{})
			wantError(t, err, c.kind, c.want)
			if !core.RetryAtOf(err).Equal(c.retry) || len(err.Error()) > 700 {
				t.Fatalf("retry at %v, %d bytes", core.RetryAtOf(err), len(err.Error()))
			}
		})
	}
}

func TestCrashedProviderIsRestarted(t *testing.T) {
	t.Parallel()
	n := badNotifier(t, "crash-once", nil)
	wantError(t, n.Notify(t.Context(), core.Notification{}), core.KindTransient, "exit status 3")
	// Too soon after the crash, or just late enough: either is right.
	if err := n.Notify(t.Context(), core.Notification{}); err != nil {
		wantError(t, err, core.KindTransient, "restarts in")
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		err := n.Notify(t.Context(), core.Notification{})
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRestartCannotChangeWhatIsOffered(t *testing.T) {
	t.Parallel()
	tr := mustBuild[core.IssueTracker](t, providers.KindTracker, bad(t, "shrinks",
		providers.Options{"containers": []any{"OPS"}, "allow": []any{"tracker.permissions"}}))
	ref := core.IssueRef{Container: "OPS", ExternalID: "1"}
	_, err := tr.GetIssue(t.Context(), ref)
	wantError(t, err, core.KindTransient, "exit status 3")
	time.Sleep(1100 * time.Millisecond)
	_, err = tr.GetIssue(t.Context(), ref)
	wantError(t, err, core.KindInvalid, "no longer offers tracker.permissions")
}

func TestCancelledCallReturnsAtOnceAndKeepsTheProcess(t *testing.T) {
	t.Parallel()
	n := badNotifier(t, "slow", nil)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := n.Notify(ctx, core.Notification{})
	if !core.IsKind(err, core.KindTimeout) || !errors.Is(err, context.DeadlineExceeded) ||
		time.Since(start) > 900*time.Millisecond {
		t.Fatalf("after %s: %v", time.Since(start), err)
	}
	if err := n.Notify(t.Context(), core.Notification{}); err != nil {
		t.Fatalf("the next call: %v", err)
	}
	ctx2, cancel2 := context.WithCancel(t.Context())
	cancel2()
	if err := n.Notify(ctx2, core.Notification{}); !core.IsKind(err, core.KindCancelled) {
		t.Fatalf("cancelled: %v", err)
	}
}

func TestListsAreBounded(t *testing.T) {
	t.Parallel()
	src := mustBuild[core.EventSource](t, providers.KindEventSource, bad(t, "too-many",
		providers.Options{"containers": []any{"OPS"}, "allow": []any{"events.poll"}}))
	_, err := src.Poll(t.Context(), core.PollRequest{Container: "OPS"})
	wantError(t, err, core.KindInternal, "over 10000 items")
}

func TestAnswersAreChecked(t *testing.T) {
	t.Parallel()
	issue := func(ref, more string) string {
		return `{"ref":` + ref + `,"title":"t","body":"b","open":true,` +
			`"author":{"id":"1","login":"a","type":"human"}` + more + `}`
	}
	ours := `{"container":"OPS","id":"1"}`
	event := func(typ, ref, more string) string {
		return `{"items":[{"type":"` + typ + `","issue":` + ref + `,"dedup_key":"k",` +
			`"actor":{},"occurred_at":"2026-01-02T03:04:05Z"` + more + `}],"next_cursor":"n"}`
	}
	details := `,"details":` + issue(ours, "")
	for _, c := range []struct {
		name, method, result, want string
	}{
		{"fine", "get", issue(ours, `,"url":"https://t.example/1"`), ""},
		{"another issue", "get", issue(`{"container":"OPS","id":"2"}`, ""), "another issue"},
		{"script url", "get", issue(ours, `,"url":"javascript:alert(1)"`), "plain http"},
		{"huge title", "get", `{"ref":` + ours + `,"title":"` + strings.Repeat("a", 5000) + `"}`,
			"too large"},
		{"wrong shape", "get", `["x"]`, "unreadable"},
		{"event", "poll", event("issue.opened", ours, details), ""},
		{"pull request event", "poll", event("pr.reviewed", ours, details), "not a ticket event"},
		{"operator event", "poll", event("operator.command", ours, details), "not a ticket event"},
		{"other container", "poll", event("issue.opened", `{"container":"acme/app","id":"1"}`,
			details), "not asked for"},
		{"no comment", "poll", event("comment.created", ours, ""), "without its comment"},
		{"control characters", "poll", event("issue.opened", `{"container":"OPS","id":"1\n2"}`,
			details), "control characters"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			extra := providers.Options{"containers": []any{"OPS"},
				"env": map[string]any{"RESULT": c.result}}
			var err error
			if c.method == "get" {
				tr := mustBuild[core.IssueTracker](t, providers.KindTracker, bad(t, "result", extra))
				_, err = tr.GetIssue(t.Context(), core.IssueRef{Container: "OPS", ExternalID: "1"})
			} else {
				extra["allow"] = []any{"events.poll"}
				src := mustBuild[core.EventSource](t, providers.KindEventSource,
					bad(t, "result", extra))
				var res core.PollResult
				res, err = src.Poll(t.Context(), core.PollRequest{Container: "OPS"})
				if err == nil && (res.Events[0].DedupKey != "external:x:k" ||
					res.Events[0].Subject.Kind != core.SubjectIssue) {
					t.Fatalf("event = %+v", res.Events[0])
				}
			}
			if c.want == "" {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			wantError(t, err, core.KindInternal, c.want)
		})
	}
}

func TestCallsStayInTheContainers(t *testing.T) {
	t.Parallel()
	tr := trackerHarness(t).Tracker
	_, err := tr.GetIssue(t.Context(), core.IssueRef{Container: "HR", ExternalID: "1"})
	wantError(t, err, core.KindForbidden, `"HR" is not in the containers`)
	if tr.(core.ContainerScoped).Serves("HR") {
		t.Fatal("serves a container it was not given")
	}
}

func TestEnvironmentIsNotInherited(t *testing.T) {
	t.Setenv("ORCHESTRATOR_SECRET", "leaked")
	n := badNotifier(t, "environ", nil)
	err := n.Notify(t.Context(), core.Notification{})
	if msg := core.UserMessage(err); strings.Contains(msg, "leaked") ||
		strings.Contains(msg, "HOME=") || !strings.Contains(msg, "PATH=/usr/local/bin:") {
		t.Fatalf("environment: %s", msg)
	}
}

func TestOrchestratorEnvironmentIsHidden(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/environ"); err != nil {
		t.Skip("no /proc here")
	}
	n := badNotifier(t, "parent", nil)
	wantError(t, n.Notify(t.Context(), core.Notification{}), core.KindConflict, "denied=true")
}

func TestCloseEndsTheProcessAndItsChildren(t *testing.T) {
	t.Parallel()
	n := badNotifier(t, "children", nil)
	err := n.Notify(t.Context(), core.Notification{})
	var pid int
	if _, serr := fmt.Sscanf(core.UserMessage(err), `provider "x": %d`, &pid); serr != nil {
		t.Fatal(err)
	}
	closeProvider(t, n)
	deadline := time.Now().Add(5 * time.Second)
	for syscall.Kill(pid, 0) == nil {
		if time.Now().After(deadline) {
			t.Fatalf("child %d is still running", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
	wantError(t, n.Notify(t.Context(), core.Notification{}), core.KindTransient, "is stopped")
}

func closeProvider(t *testing.T, p any) {
	t.Helper()
	if err := p.(interface{ Close() error }).Close(); err != nil {
		t.Fatal(err)
	}
}

func TestOtherKindsAreRefused(t *testing.T) {
	t.Parallel()
	r := providers.NewRegistry()
	external.Register(r)
	for _, k := range []providers.Kind{providers.KindAgent, providers.KindSCM,
		providers.KindRuntime, providers.KindReview, providers.KindValidation,
		providers.KindEnvironment, providers.KindKnowledge} {
		_, err := r.Build(k, "external", "x", providers.Deps{},
			providers.Options{"command": "/bin/sh"})
		wantError(t, err, core.KindUnsupported,
			fmt.Sprintf("a provider of kind %s cannot be external", k))
	}
}

func TestConfigurationIsChecked(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	ok := write("ok", 0o755)
	for _, c := range []struct {
		name string
		opts providers.Options
		want string
	}{
		{"none", providers.Options{}, "command is required"},
		{"relative", providers.Options{"command": "sh"}, "plain absolute path"},
		{"dots", providers.Options{"command": "/bin/../bin/sh"}, "plain absolute path"},
		{"missing", providers.Options{"command": dir + "/nope"}, "does not exist"},
		{"not executable", providers.Options{"command": write("data", 0o644)}, "not an executable"},
		{"directory", providers.Options{"command": dir}, "not an executable"},
		{"replaceable", providers.Options{"command": write("open", 0o777)}, "replaced by any user"},
		{"unknown option", providers.Options{"command": ok, "shell": "x"}, "shell"},
		{"unknown capability", providers.Options{"command": ok, "containers": []any{"A"},
			"allow": []any{"scm.merge"}}, "scm.merge is not a capability"},
		{"no containers", providers.Options{"command": ok}, "containers is required"},
		{"secret", providers.Options{"command": ok, "containers": []any{"A"},
			"secrets": []any{map[string]any{"name": "K"}}}, "either env or file"},
		{"unset secret", providers.Options{"command": ok, "containers": []any{"A"},
			"secrets": []any{map[string]any{"name": "K", "env": "NOPE"}}}, "NOPE"},
		{"timeout", providers.Options{"command": ok, "containers": []any{"A"},
			"timeout": "1h"}, "timeout must be"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := build[core.IssueTracker](t, providers.KindTracker, c.opts)
			wantError(t, err, core.KindInvalid, c.want)
		})
	}
}
