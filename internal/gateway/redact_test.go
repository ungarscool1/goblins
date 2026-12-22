package gateway

import (
	"encoding/json/jsontext"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

// escapedKeys are ways to write the key in JSON.
var escapedKeys = map[string]string{
	"plain":           `Canary/BillableKey`,
	"one escape":      `\u0043anary/BillableKey`,
	"slash":           `Canary\/BillableKey`,
	"lower case hex":  `Canary\u002fBillable\u004bey`,
	"upper case hex":  `Canary\u002FBillable\u004Bey`,
	"several escapes": `\u0043\u0061nary\/\u0042illableKe\u0079`,
}

func streamOf(events string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, events)
	}
}

func TestRedactionChangesOnlyTheKey(t *testing.T) {
	up := Upstream{APIKey: core.NewSecret(canaryKey)}
	const esc = `\u0043anary\/BillableKey`
	for name, tt := range map[string]struct{ in, want string }{
		"no key": {` { "b":1.50, "a":"\u00e9\/\n", "b2":1e400 } `,
			` { "b":1.50, "a":"\u00e9\/\n", "b2":1e400 } `},
		"value": {`{"z":1.0,  "k":"a ` + esc + ` b","a":"\u00e9","n":12345678901234567890}`,
			`{"z":1.0,  "k":"a [REDACTED] b","a":"\u00e9","n":12345678901234567890}`},
		"top level": {`"` + esc + `"`, `"[REDACTED]"`},
		"twice":     {`["` + esc + `","x","` + esc + esc + `"]`, `["[REDACTED]","x","[REDACTED][REDACTED]"]`},
		"name":      {`{"` + esc + `" : {"x":[]}}`, `{"[REDACTED]" : {"x":[]}}`},
		"taken names": {`{"` + esc + `":1,"[REDACTED] 2":2,"[REDACTED]":3}`,
			`{"[REDACTED] 3":1,"[REDACTED] 2":2,"[REDACTED]":3}`},
		"names that become the same": {`{"` + esc + `[REDACTED]":1,"[REDACTED]` + esc + `":2}`,
			`{"[REDACTED][REDACTED]":1,"[REDACTED][REDACTED] 2":2}`},
		"value like a name": {`["a",{"b":"` + esc + `"},"` + esc + `"]`,
			`["a",{"b":"[REDACTED]"},"[REDACTED]"]`},
	} {
		got, ok := up.redact([]byte(tt.in))
		if !ok || string(got) != tt.want {
			t.Errorf("%s: %t\n got %s\nwant %s", name, ok, got, tt.want)
		}
		if !jsontext.Value(got).IsValid() {
			t.Errorf("%s: invalid JSON: %s", name, got)
		}
	}
}

func TestAKeyThatCannotBeCutOutIsRefused(t *testing.T) {
	const digits = "8123456789"
	up := upstreamAt(t, newProvider(t, answerWith(`{"id":`+digits+`}`)).URL)
	up.APIKey = core.NewSecret(digits)
	a := newRig(t, up, Options{}).chat(signed(t, signingKey, runClaims()), hello)
	if a.status != http.StatusBadGateway || a.code() != "upstream_invalid_reply" ||
		strings.Contains(a.body, digits) {
		t.Errorf("%d %s", a.status, a.body)
	}
}

func TestStreamLines(t *testing.T) {
	const first, done = "data: {\"a\":1}\n\n", "data: [DONE]\n\n"
	for name, tt := range map[string]struct {
		line string
		ok   bool
	}{
		"comment":              {": keep-alive\n\n", true},
		"other fields":         {"event: chunk\nid: 7\nretry: 10\ndata: {}\n\n", true},
		"no space":             {"data:{\"a\":2}\n\n", true},
		"CRLF":                 {"data: {\"a\":2}\r\n\r\n", true},
		"empty data":           {"data:\n\n", true},
		"two values":           {"data: {\"a\":2}\ndata: {\"a\":3}\n\n", true},
		"half an emoji":        {"data: {\"a\":\"\\ud83d\"}\n\n", true},
		"plain text":           {"data: overloaded\n\n", false},
		"JSON over two lines":  {"data: {\"k\":\ndata: \"\\u0043anary\\/BillableKey\"}\n\n", false},
		"JSON without a field": {"{\"k\":\"\\u0043anary\\/BillableKey\"}\n\n", false},
		"lines ended by CR":    {": x\rdata: {\"k\":\"\\u0043anary\\/BillableKey\"}\r\r\n", false},
	} {
		h := streamOf(first + tt.line + done)
		r := newRig(t, upstreamAt(t, newProvider(t, h).URL), Options{})
		tok := signed(t, signingKey, runClaims())
		a := r.chat(tok, hello)
		if want := first + tt.line + done; tt.ok && (a.err != nil || a.body != want) {
			t.Errorf("%s: %q %v, want %q", name, a.body, a.err, want)
		}
		if !tt.ok && (a.err == nil || strings.Contains(a.body, "Canary")) {
			t.Errorf("%s: %q was not cut off", name, a.body)
		}
		if rep := r.settled(tok); rep.Unreported != rep.Used || rep.Used == 0 {
			t.Errorf("%s: %+v", name, rep)
		}
	}
}

func BenchmarkRedactLine(b *testing.B) {
	up := Upstream{APIKey: core.NewSecret(canaryKey)}
	for name, content := range map[string]string{"plain": "word", "escape": `a\nb`,
		"key": `\u0043anary\/BillableKey`} {
		line := `data: {"id":"chatcmpl-0123456789","object":"chat.completion.chunk",` +
			`"created":1700000000,"model":"m1","choices":[{"index":0,"delta":{"content":"` +
			content + `"},"finish_reason":null}]}` + "\n"
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := up.redactLine([]byte(line)); !ok {
					b.Fatal("refused")
				}
			}
		})
	}
}
