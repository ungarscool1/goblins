package driver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

// The test binary is also the fake ACP server: the driver starts it again with this argument and
// the name of a scenario.
const fakeArgument = "fake-acp"

func TestMain(m *testing.M) {
	if len(os.Args) == 3 && os.Args[1] == fakeArgument {
		serveFake(scenarios[os.Args[2]])
		return
	}
	os.Exit(m.Run())
}

// scenario is how the fake differs from a well-behaved OpenCode 2.6.6.
type scenario struct {
	protocol int
	version  string
	model    string
	mode     string
	// start replaces the answer to initialize.
	start func(*fakeACP)
	// prompt answers session/prompt.
	prompt func(*fakeACP)
}

type fakeACP struct {
	scenario
	in     *bufio.Scanner
	prompt string
	id     json.RawMessage
}

func serveFake(s scenario) {
	f := &fakeACP{scenario: s, in: bufio.NewScanner(os.Stdin)}
	f.in.Buffer(nil, 1<<20)
	for {
		m, ok := f.next()
		if !ok {
			return
		}
		f.id = m.ID
		switch m.Method {
		case "initialize":
			f.initialize()
		case "session/new":
			f.reply(fmt.Sprintf(`{"sessionId":"ses_new","configOptions":%s}`, f.options()))
		case "session/resume":
			f.resume(m)
		case "session/prompt":
			f.prompt = m.Params.Prompt[0].Text
			f.scenario.prompt(f)
		}
	}
}

type fakeMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params struct {
		SessionID string `json:"sessionId"`
		Prompt    []struct {
			Text string `json:"text"`
		} `json:"prompt"`
	} `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

func (f *fakeACP) next() (m fakeMessage, ok bool) {
	if !f.in.Scan() {
		return m, false
	}
	if err := json.Unmarshal(f.in.Bytes(), &m); err != nil {
		panic(err)
	}
	return m, true
}

func (f *fakeACP) initialize() {
	if f.start != nil {
		f.start(f)
		return
	}
	protocol, version := 1, opencode.Version
	if f.protocol != 0 {
		protocol = f.protocol
	}
	if f.version != "" {
		version = f.version
	}
	f.reply(fmt.Sprintf(`{"protocolVersion":%d,"agentInfo":{"name":"OpenCode","version":%q}}`,
		protocol, version))
}

func (f *fakeACP) resume(m fakeMessage) {
	if m.Params.SessionID != "ses_old" {
		f.refuse(-32602, "Invalid params: session not found: "+m.Params.SessionID, "{}")
		return
	}
	f.reply(fmt.Sprintf(`{"configOptions":%s}`, f.options()))
}

func (f *fakeACP) options() string {
	model, mode := "goblins/some/model", "goblins"
	if f.model != "" {
		model = f.model
	}
	if f.mode != "" {
		mode = f.mode
	}
	return fmt.Sprintf(`[{"id":"model","currentValue":%q},{"id":"mode","currentValue":%q}]`, model,
		mode)
}

func (*fakeACP) line(s string) { fmt.Println(s) }

func (f *fakeACP) reply(result string) {
	f.line(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, f.id, result))
}

func (f *fakeACP) refuse(code int, message, data string) {
	f.line(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q,"data":%s}}`, f.id,
		code, message, data))
}

func (f *fakeACP) update(fields string) {
	f.line(`{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"ses_new","update":{` +
		fields + `}}}`)
}

// say sends part of a message. The text is JSON, without its quotes.
func (f *fakeACP) say(id, text string) {
	f.update(fmt.Sprintf(`"sessionUpdate":"agent_message_chunk","messageId":%q,`+
		`"content":{"type":"text","text":"%s"}`, id, text))
}

func (f *fakeACP) tool(name string) {
	f.update(fmt.Sprintf(`"sessionUpdate":"tool_call","toolCallId":"c1","name":%q,"status":"pending"`,
		name))
	f.update(`"sessionUpdate":"tool_call_update","toolCallId":"c1","status":"completed"`)
}

func (f *fakeACP) done() { f.reply(`{"stopReason":"end_turn"}`) }

// answers is a prompt that ends well after what do sends.
func answers(do func(*fakeACP)) scenario {
	return scenario{prompt: func(f *fakeACP) {
		do(f)
		f.say("m9", "finished")
		f.done()
	}}
}

// fails is a prompt that ends with an error.
func fails(code int, message, data string) scenario {
	return scenario{prompt: func(f *fakeACP) { f.refuse(code, message, data) }}
}

// gateway is a fake model gateway, which only has the report.
func gateway(t *testing.T, status int, report string) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/goblins/v1/usage" || r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(report))
	}))
	t.Cleanup(s.Close)
	return s.URL
}

const token = "goblins_run1_CANARY-token_0123456789"

func config(t *testing.T, name string) Config {
	t.Helper()
	if _, ok := scenarios[name]; !ok {
		t.Fatalf("no scenario %q", name)
	}
	file := filepath.Join(t.TempDir(), "opencode.json")
	if err := os.WriteFile(file, policy, 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{Command: []string{os.Args[0], fakeArgument, name}, Policy: file,
		Workspace: t.TempDir(), DataDir: t.TempDir(), Gateway: gateway(t, http.StatusOK, "{}"),
		Token: core.NewSecret(token), Model: "some/model", ContextTokens: 1000, OutputTokens: 100,
		Prompt: "do it", Timeout: 20 * time.Second}
}

// events runs c and checks what holds for every run: each line is an event, the last one is the
// only end, and the token is nowhere.
func events(t *testing.T, c Config) []opencode.Event {
	t.Helper()
	var out strings.Builder
	err := Run(t.Context(), c, &out)
	return check(t, out.String(), err)
}

func check(t *testing.T, out string, err error) []opencode.Event {
	t.Helper()
	if strings.Contains(out, "CANARY") || err != nil && strings.Contains(err.Error(), "CANARY") {
		t.Errorf("the token is in the output or the error: %.3000s\n%v", out, err)
	}
	var list []opencode.Event
	for line := range strings.Lines(out) {
		var e opencode.Event
		if jsonErr := json.Unmarshal([]byte(line), &e); jsonErr != nil {
			t.Fatalf("not an event: %.300q: %v", line, jsonErr)
		}
		list = append(list, e)
	}
	for i, e := range list {
		end := e.Type == opencode.EventResult || e.Type == opencode.EventError
		if end != (i == len(list)-1) {
			t.Errorf("event %d of %d is a %s", i+1, len(list), e.Type)
		}
	}
	if len(list) == 0 {
		t.Fatalf("no events, and %v", err)
	}
	if failed := list[len(list)-1].Type == opencode.EventError; failed != (err != nil) {
		t.Errorf("last event %+v, but error %v", list[len(list)-1], err)
	}
	return list
}
