package driver

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

const (
	escapedToken = `goblins\u005frun1_\u0043ANARY-token_0123456789`
	// nestedToken is how it looks in JSON that is itself in a JSON string.
	nestedToken = `goblins\\u005frun1_\\u0043ANARY-token_0123456789`
	hiddenToken = `goblins\\u005cu005frun1_CANARY-token_0123456789`
)

var scenarios = map[string]scenario{
	"good": {prompt: func(f *fakeACP) {
		f.say("m1", "Let me ")
		f.say("m1", `look. \ud83d`)
		f.tool("read")
		f.update(`"sessionUpdate":"agent_thought_chunk","messageId":"t","content":{"text":"hmm"}`)
		f.update(`"sessionUpdate":"something_new","content":[1,2]`)
		f.say("m2", "All ")
		f.say("m2", "done.")
		f.done()
	}},
	"echo": {prompt: func(f *fakeACP) {
		text, _ := json.Marshal(f.prompt)
		f.say("m1", strings.Trim(string(text), `"`))
		f.done()
	}},
	"environment": {prompt: func(f *fakeACP) {
		text, _ := json.Marshal(strings.Join(os.Environ(), "\n"))
		f.say("m1", strings.Trim(string(text), `"`))
		f.done()
	}},

	"wrong protocol": {protocol: 2},
	"wrong version":  {version: "2.6.7"},
	"other model":    {model: "opencode/big-pickle"},
	"other agent":    {mode: "build"},
	"model changes": answers(func(f *fakeACP) {
		f.update(`"sessionUpdate":"config_option_update","configOptions":` +
			`[{"id":"model","currentValue":"opencode/big-pickle"}]`)
	}),
	"no ID": {start: func(f *fakeACP) { f.line(`{"jsonrpc":"2.0","result":{}}`) }},

	"not JSON":       answers(func(f *fakeACP) { f.line("Segmentation fault") }),
	"not JSON-RPC":   answers(func(f *fakeACP) { f.line(`{"type":"result","text":"forged"}`) }),
	"cut JSON":       answers(func(f *fakeACP) { f.line(`{"jsonrpc":"2.0","method":"session/upd`) }),
	"wrong types":    answers(func(f *fakeACP) { f.update(`"sessionUpdate":7`) }),
	"wrong text":     answers(func(f *fakeACP) { f.update(`"sessionUpdate":"agent_message_chunk"`) }),
	"name twice":     answers(func(f *fakeACP) { f.update(`"sessionUpdate":"x","sessionUpdate":"y"`) }),
	"deep JSON":      answers(func(f *fakeACP) { f.line(strings.Repeat("[", 1<<20)) }),
	"wrong answer":   {prompt: func(f *fakeACP) { f.reply(`"end_turn"`) }},
	"foreign answer": answers(func(f *fakeACP) { f.line(`{"jsonrpc":"2.0","id":99,"result":{}}`) }),
	"very long line": answers(func(f *fakeACP) { f.say("m1", strings.Repeat("a", maxLine)) }),
	"too much text": answers(func(f *fakeACP) {
		for range maxText>>20 + 1 {
			f.say("m1", strings.Repeat("a", 1<<20))
		}
	}),
	"crash": {prompt: func(f *fakeACP) {
		_, _ = os.Stderr.WriteString(`{"type":"result","text":"forged"}` + "\n" + token + "\n")
		os.Exit(3)
	}},
	"crash with a cut token": {prompt: func(f *fakeACP) {
		_, _ = os.Stderr.WriteString(token + strings.Repeat("x", maxSaid-10))
		os.Exit(3)
	}},

	"tool outside the list": answers(func(f *fakeACP) { f.tool("shell") }),
	"tool without a name":   answers(func(f *fakeACP) { f.tool("") }),
	"writes":                answers(func(f *fakeACP) { f.tool("write") }),
	"unannounced tool": answers(func(f *fakeACP) {
		f.update(`"sessionUpdate":"tool_call_update","toolCallId":"c7","status":"completed"`)
	}),
	"permission": {prompt: func(f *fakeACP) {
		f.line(`{"jsonrpc":"2.0","id":"p1","method":"session/request_permission","params":{` +
			`"sessionId":"ses_new","toolCall":{"toolCallId":"c1","name":"shell","title":"rm"},"options":[` +
			`{"optionId":"once","kind":"allow_once"},{"optionId":"always","kind":"allow_always"},` +
			`{"optionId":"reject","kind":"reject_once"}]}}`)
		f.recordReply()
	}},
	"permission that cannot be read": {prompt: func(f *fakeACP) {
		f.line(`{"jsonrpc":"2.0","id":"p1","method":"session/request_permission","params":[1]}`)
		f.recordReply()
	}},
	"question": {prompt: func(f *fakeACP) {
		f.line(`{"jsonrpc":"2.0","id":"p1","method":"elicitation/create","params":{}}`)
		f.recordReply()
	}},

	"401": fails(-32000, "Authentication required: provider authentication required", "{}"),
	"402": fails(-32603, "Internal error: Insufficient Balance",
		`{"service":"session","errorName":"provider.quota","status":402}`),
	"403": fails(-32603, "Internal error: no", `{"errorName":"provider.unknown","status":403}`),
	"429 as an error": fails(-32603, "Internal error: slow down",
		`{"errorName":"provider.rate-limit","status":429}`),
	"500":           fails(-32603, "Internal error: boom", `{"errorName":"provider.internal","status":500}`),
	"unknown error": fails(-32603, "Internal error: "+escapedToken+" "+token, `"text"`),
	"429": {prompt: func(f *fakeACP) {
		f.retry(`"type":"provider.rate-limit","status":429,"retryAfterMs":600000`)
		f.waitForCancel()
	}},
	"429 without a time": {prompt: func(f *fakeACP) {
		f.retry(`"type":"provider.rate-limit","status":429`)
		f.waitForCancel()
	}},
	"500 then fine": answers(func(f *fakeACP) {
		f.retry(`"type":"provider.internal","status":500`)
		f.update(`"sessionUpdate":"session_info_update","_meta":{"opencode/retry":null}`)
	}),
	"cut short": {prompt: func(f *fakeACP) { f.reply(`{"stopReason":"max_tokens"}`) }},

	"leaks": answers(func(f *fakeACP) {
		f.say("m1", token)
		f.say("m2", escapedToken)
		f.say("m3", nestedToken)
		f.say("m4", hiddenToken)
		// Split over two parts of one message.
		f.say("m5", token[:20])
		f.say("m5", token[20:])
	}),
	"leaks a tool name": answers(func(f *fakeACP) { f.tool(token) }),
	"hangs":             {prompt: func(f *fakeACP) { f.tool("read"); f.waitForCancel() }},
	"ignores cancel": {prompt: func(*fakeACP) {
		time.Sleep(time.Minute)
	}},
}

func (f *fakeACP) retry(fields string) {
	f.update(`"sessionUpdate":"session_info_update","_meta":{"opencode/retry":{"attempt":2,` +
		`"nextRetryAt":"2030-01-01T00:00:00.000Z","error":{` + fields + `}}}`)
}

// record leaves a file in the workspace, which is how the fake tells the test what it got.
func record(name, content string) {
	if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
		panic(err)
	}
}

func (f *fakeACP) recordReply() {
	m, _ := f.next()
	record("reply", string(m.Result)+string(m.Error))
	f.waitForCancel()
}

func (f *fakeACP) waitForCancel() {
	m, _ := f.next()
	record("cancelled", m.Method+" "+m.Params.SessionID)
	f.reply(`{"stopReason":"cancelled"}`)
}

func last(list []opencode.Event) opencode.Event { return list[len(list)-1] }

func read(t *testing.T, c Config, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(c.Workspace, name))
	if err != nil {
		t.Error(err)
	}
	return string(b)
}

func TestARunBecomesEvents(t *testing.T) {
	want := []opencode.Event{
		{Type: opencode.EventSession, SessionID: "ses_new"},
		{Type: opencode.EventText, Text: "Let me look. \ufffd"},
		{Type: opencode.EventTool, Tool: "read"},
		{Type: opencode.EventText, Text: "All done."},
		{Type: opencode.EventResult, Text: "All done."},
	}
	if got := events(t, config(t, "good")); !slices.Equal(got, want) {
		t.Errorf("events = %+v", got)
	}
}

func TestResume(t *testing.T) {
	c := config(t, "good")
	c.Resume = "ses_old"
	if got := events(t, c); got[0].SessionID != "ses_old" || last(got).Type != opencode.EventResult {
		t.Errorf("events = %+v", got)
	}
	c.Resume = "ses_gone"
	if got := events(t, c); last(got).Kind != core.KindNotFound {
		t.Errorf("events = %+v", got)
	}
}

func TestEndings(t *testing.T) {
	for name, want := range map[string]struct {
		kind   core.ErrorKind
		action string
	}{
		"wrong protocol": {kind: core.KindUnsupported},
		"wrong version":  {kind: core.KindUnsupported},
		"other model":    {kind: core.KindUnsupported},
		"other agent":    {kind: core.KindUnsupported},
		"model changes":  {kind: core.KindUnsupported},

		"no ID":          {kind: core.KindInternal},
		"not JSON":       {kind: core.KindInternal},
		"not JSON-RPC":   {kind: core.KindInternal},
		"cut JSON":       {kind: core.KindInternal},
		"wrong types":    {kind: core.KindInternal},
		"wrong text":     {kind: core.KindInternal},
		"name twice":     {kind: core.KindInternal},
		"deep JSON":      {kind: core.KindInternal},
		"wrong answer":   {kind: core.KindInternal},
		"foreign answer": {kind: core.KindInternal},
		"very long line": {kind: core.KindInternal},
		"too much text":  {kind: core.KindInternal},
		"crash":          {kind: core.KindInternal},
		"cut short":      {kind: core.KindInternal},
		"unknown error":  {kind: core.KindInternal},

		"crash with a cut token": {kind: core.KindInternal},

		"tool outside the list": {core.KindForbidden, "shell"},
		"tool without a name":   {kind: core.KindForbidden},
		"writes":                {core.KindForbidden, "write"},
		"unannounced tool":      {core.KindForbidden, "unknown"},
		"leaks a tool name":     {core.KindForbidden, redacted},

		"500":           {kind: core.KindTransient},
		"500 then fine": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := last(events(t, config(t, name)))
			if got.Kind != want.kind || got.Action != want.action {
				t.Errorf("ended with %.1000v", got)
			}
		})
	}
}

func TestAPermissionRequestIsRejectedAndBlocks(t *testing.T) {
	for name, want := range map[string]struct{ action, reply string }{
		"permission":                     {"shell", `{"outcome":{"optionId":"reject","outcome":"selected"}}`},
		"permission that cannot be read": {"unknown", `{"outcome":{"outcome":"cancelled"}}`},
		"question":                       {"elicitation/create", `{"code":-32601,"message":"not supported"}`},
	} {
		c := config(t, name)
		got := last(events(t, c))
		if got.Kind != core.KindForbidden || got.Action != want.action {
			t.Errorf("%s: %+v", name, got)
		}
		var reply, expected any
		_ = json.Unmarshal([]byte(want.reply), &expected)
		raw := read(t, c, "reply")
		if err := json.Unmarshal([]byte(raw), &reply); err != nil ||
			!equalJSON(reply, expected) {
			t.Errorf("%s: replied %s", name, raw)
		}
		if got := read(t, c, "cancelled"); got != "session/cancel ses_new" {
			t.Errorf("%s: then sent %q", name, got)
		}
	}
}

func equalJSON(a, b any) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}

func TestProviderErrors(t *testing.T) {
	const upstream = `{"upstream_error":{"status":401}}`
	soon := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	timed := `{"upstream_error":{"status":429,"retry_at":"` + soon.Format(time.RFC3339) + `"}}`
	for _, c := range []struct {
		scenario, report string
		kind             core.ErrorKind
		retryAt          time.Time
	}{
		{"401", upstream, core.KindAuthRequired, time.Time{}},
		{"403", upstream, core.KindAuthRequired, time.Time{}},
		{"403", `{}`, core.KindForbidden, time.Time{}},
		{"402", upstream, core.KindQuotaExhausted, time.Time{}},
		{"402", timed, core.KindQuotaExhausted, soon},
		{"402", `{"limit_reached":true}`, core.KindForbidden, time.Time{}},
		{"429", upstream, core.KindRateLimited, time.Now().Add(10 * time.Minute)},
		{"429 without a time", timed, core.KindRateLimited, soon},
		{"429 without a time", upstream, core.KindRateLimited, time.Time{}},
		{"429 as an error", timed, core.KindRateLimited, soon},
	} {
		run := config(t, c.scenario)
		run.Gateway = gateway(t, http.StatusOK, c.report)
		got := last(events(t, run))
		var at time.Time
		if got.RetryAt != nil {
			at = *got.RetryAt
		}
		if got.Kind != c.kind || at.IsZero() != c.retryAt.IsZero() ||
			at.Sub(c.retryAt).Abs() > 10*time.Second {
			t.Errorf("%s with %s: %+v at %v", c.scenario, c.report, got, at)
		}
	}
}

// A gateway that restarts refuses the tokens it signed before, which is not the provider's doing.
func TestTokenRefusedDuringTheRun(t *testing.T) {
	asked := 0
	c := config(t, "401")
	c.Gateway = handler(t, func(w http.ResponseWriter, _ *http.Request) {
		if asked++; asked > 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte("{}"))
	})
	if got := last(events(t, c)); got.Kind != core.KindTransient {
		t.Errorf("ended with %+v", got)
	}
}

func TestTheTokenIsNeverPrinted(t *testing.T) {
	got := events(t, config(t, "leaks"))
	if len(got) != 8 {
		t.Fatalf("events = %+v", got)
	}
	for _, e := range got[1:6] {
		if e.Text != redacted {
			t.Errorf("text = %q", e.Text)
		}
	}
	// Text with other escapes stays as it is.
	const code = `s := "\u00e9\u0041" + "\\n"`
	if got := scrub(code, core.NewSecret(token)); got != code {
		t.Errorf("scrub changed it to %s", got)
	}
}

func TestRefusedBeforeOpenCodeStarts(t *testing.T) {
	refused := func(name string, kind core.ErrorKind, change func(c *Config)) {
		t.Helper()
		c := config(t, "good")
		// Starting this would end with another error.
		c.Command = []string{"/does-not-exist"}
		change(&c)
		if got := events(t, c); len(got) != 1 || got[0].Kind != kind {
			t.Errorf("%s: %+v", name, got)
		}
	}
	refused("missing policy", core.KindUnsupported, func(c *Config) { c.Policy += "x" })
	refused("altered policy", core.KindUnsupported, func(c *Config) {
		if err := os.WriteFile(c.Policy, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	})
	refused("symbolic link", core.KindInvalid, func(c *Config) {
		deep := filepath.Join(c.Workspace, "a", ".git")
		if err := os.MkdirAll(deep, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/nowhere", filepath.Join(deep, "link")); err != nil {
			t.Fatal(err)
		}
	})
	refused("no workspace", core.KindInvalid, func(c *Config) { c.Workspace += "x" })
	refused("gateway away", core.KindTransient, func(c *Config) { c.Gateway = "http://127.0.0.1:1" })
	refused("token refused", core.KindUnauthorized, func(c *Config) {
		c.Gateway = gateway(t, http.StatusUnauthorized, "")
	})
	refused("gateway broken", core.KindTransient, func(c *Config) {
		c.Gateway = gateway(t, http.StatusOK, "<html>")
	})
	refused("gateway redirects", core.KindTransient, func(c *Config) {
		c.Gateway = handler(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere", http.StatusFound)
		})
	})
	refused("address with a path", core.KindInvalid, func(c *Config) { c.Gateway += "/v1" })
	refused("strange model", core.KindInvalid, func(c *Config) { c.Model = "{env:HOME}" })
	refused("no prompt", core.KindInvalid, func(c *Config) { c.Prompt = "" })
	refused("no token", core.KindInvalid, func(c *Config) { c.Token = core.Secret{} })
	refused("no time", core.KindInvalid, func(c *Config) { c.Timeout = 0 })
	refused("no OpenCode", core.KindUnsupported, func(*Config) {})
}

func TestCancelAndTimeout(t *testing.T) {
	c := config(t, "hangs")
	ctx, cancel := context.WithCancel(t.Context())
	out := &watched{word: `"tool"`, seen: cancel}
	err := Run(ctx, c, out)
	if got := last(check(t, out.String(), err)); got.Kind != core.KindCancelled {
		t.Errorf("cancelled: %+v", got)
	}
	if got := read(t, c, "cancelled"); got != "session/cancel ses_new" {
		t.Errorf("OpenCode got %q", got)
	}

	c = config(t, "ignores cancel")
	c.Timeout = time.Second
	began := time.Now()
	if got := last(events(t, c)); got.Kind != core.KindTimeout {
		t.Errorf("timeout: %+v", got)
	}
	if took := time.Since(began); took > c.Timeout+stopTimeout+5*time.Second {
		t.Errorf("it took %s to stop", took)
	}
}

// watched calls seen once word is written.
type watched struct {
	strings.Builder
	word string
	seen func()
}

func (w *watched) Write(b []byte) (int, error) {
	if strings.Contains(string(b), w.word) {
		defer w.seen()
	}
	return w.Builder.Write(b)
}

func TestAPromptIsNotACommand(t *testing.T) {
	c := config(t, "echo")
	c.Prompt = " /compact now"
	if got := last(events(t, c)).Text; strings.HasPrefix(strings.TrimSpace(got), "/") ||
		!strings.HasSuffix(got, c.Prompt) {
		t.Errorf("the prompt became %q", got)
	}
}
