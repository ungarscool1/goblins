package gateway

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
)

func check(t *testing.T, body string) (map[string]any, string) {
	t.Helper()
	c, p := checkChat([]byte(body), runClaims(), []string{"m1", "m2"})
	if p != nil {
		return nil, p.code
	}
	var out map[string]any
	if err := json.Unmarshal(c.body, &out); err != nil {
		t.Fatal(err)
	}
	return out, ""
}

func with(fields string) string {
	return `{"model":"m1","messages":[{"role":"user","content":"x"}]` + fields + `}`
}

func message(m string) string { return `{"model":"m1","messages":[` + m + `]}` }

func content(part string) string {
	return message(`{"role":"user","content":[` + part + `]}`)
}

func TestRequestsThatAreRefused(t *testing.T) {
	for name, tt := range map[string]struct{ body, code string }{
		"not JSON":              {`hello`, "invalid_json"},
		"null":                  {`null`, "invalid_json"},
		"list":                  {`[]`, "invalid_json"},
		"trailing data":         {with("") + `{}`, "invalid_json"},
		"model twice":           {with(`,"model":"m2"`), "invalid_json"},
		"duplicate deep inside": {content(`{"type":"text","type":"image_url","text":"x"}`), "invalid_json"},
		"other model":           {strings.Replace(with(""), "m1", "m3", 1), "model_not_allowed"},
		"allowed model, not in the token": {strings.Replace(with(""), "m1", "m2", 1),
			"model_not_allowed"},
		"model with a variant": {strings.Replace(with(""), "m1", "m1:online", 1), "model_not_allowed"},
		"no model":             {`{"messages":[]}`, "model_not_allowed"},
		"model list":           {with(`,"models":["m3"]`), "parameter_not_allowed"},
		"other case":           {with(`,"N":5`), "parameter_not_allowed"},
		"web search":           {with(`,"web_search_options":{}`), "parameter_not_allowed"},
		"plugins":              {with(`,"plugins":[{"id":"web"}]`), "parameter_not_allowed"},
		"two answers":          {with(`,"n":2`), "n_not_allowed"},
		"n as text":            {with(`,"n":"2"`), "n_not_allowed"},
		"n as fraction":        {with(`,"n":1.5`), "n_not_allowed"},
		"no messages":          {`{"model":"m1"}`, "invalid_messages"},
		"empty messages":       {message(``), "invalid_messages"},
		"negative output":      {with(`,"max_tokens":-1`), "invalid_output_limit"},
		"output as text":       {with(`,"max_tokens":"9"`), "invalid_output_limit"},
		"huge output":          {with(`,"max_tokens":1e30`), "invalid_output_limit"},
		"stream as text":       {with(`,"stream":"yes"`), "invalid_stream"},
		"hosted tool":          {with(`,"tools":[{"type":"web_search"}]`), "tool_not_allowed"},
		"hosted beside function": {with(`,"tools":[{"type":"function","function":{"name":"f"}},` +
			`{"type":"code_interpreter"}]`), "tool_not_allowed"},
		"tool without a type": {with(`,"tools":[{"google_search":{}}]`), "tool_not_allowed"},
		"function with more": {with(`,"tools":[{"type":"function","function":{},"mcp":{}}]`),
			"tool_not_allowed"},
		"MCP server":         {with(`,"tools":[{"type":"mcp","server_url":"https://e.test"}]`), "tool_not_allowed"},
		"hosted tool choice": {with(`,"tool_choice":{"type":"web_search"}`), "tool_not_allowed"},
		"custom tool call": {message(`{"role":"assistant","tool_calls":[{"type":"custom"}]}`),
			"tool_not_allowed"},
		"remote image": {content(`{"type":"image_url","image_url":{"url":"https://e.test/a"}}`),
			"remote_content"},
		"remote image as text": {content(`{"type":"image_url","image_url":"https://e.test/a"}`),
			"remote_content"},
		"other scheme": {content(`{"type":"image_url","image_url":{"url":"file:///etc/passwd"}}`),
			"remote_content"},
		"remote image in a tool result": {message(`{"role":"tool","tool_call_id":"1","content":[` +
			`{"type":"image_url","image_url":{"url":"http://e.test/a"}}]}`), "remote_content"},
		"remote file": {content(`{"type":"file","file":{"file_data":"https://e.test/a"}}`),
			"remote_content"},
		"stored file": {content(`{"type":"file","file":{"file_id":"f1"}}`), "remote_content"},
		"link beside text": {content(`{"type":"text","text":"x","image_url":"https://e.test"}`),
			"content_not_allowed"},
		"object as text": {content(`{"type":"text","text":{"url":"https://e.test"}}`), "invalid_messages"},
		"part, no type":  {content(`{"image_url":"https://e.test/a"}`), "content_not_allowed"},
		"video":          {content(`{"type":"video_url","video_url":{"url":"https://e.test"}}`), "content_not_allowed"},
		"content object": {message(`{"role":"user","content":{"url":"https://e.test"}}`), "invalid_messages"},
		"remote schema in a tool": {with(`,"tools":[{"type":"function","function":{"parameters":` +
			`{"properties":{"a":{"items":[{"$ref":"https://e.test/x"}]}}}}}]`), "remote_content"},
		"remote schema for the answer": {with(`,"response_format":{"type":"json_schema",` +
			`"json_schema":{"schema":{"$ref":"//e.test/x"}}}`), "response_format_not_allowed"},
		"other answer format": {with(`,"response_format":{"type":"grammar","grammar":"x"}`),
			"response_format_not_allowed"},
		"message with url": {message(`{"role":"user","content":"x","images":["https://e.test"]}`), "message_not_allowed"},
	} {
		if _, code := check(t, tt.body); code != tt.code {
			t.Errorf("%s: %q, want %q", name, code, tt.code)
		}
	}
}

// What an agent really sends passes unchanged, links in plain text included.
func TestOrdinaryRequestsPass(t *testing.T) {
	body := `{"model":"m1","messages":[` +
		`{"role":"system","content":"See https://example.com"},` +
		`{"role":"user","content":[{"type":"text","text":"look"},` +
		`{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA","detail":"low"}}]},` +
		`{"role":"assistant","content":null,"reasoning_content":"hm","tool_calls":[{"id":"1",` +
		`"type":"function","function":{"name":"read","arguments":"{\"path\":\"a\"}"}}]},` +
		`{"role":"tool","tool_call_id":"1","content":"ok"}],` +
		`"tools":[{"type":"function","function":{"name":"read","parameters":` +
		`{"type":"object","properties":{"zeta":{"$ref":"#/$defs/z"},"alpha":{"type":"string"},"$ref":{"type":"string"}},` +
		`"$defs":{"z":{"type":"string"}}}}}],` +
		`"tool_choice":{"type":"function","function":{"name":"read"}},"n":1,"temperature":0.2,` +
		`"stream":true,"max_completion_tokens":50,"reasoning_effort":"high"}`
	c, p := checkChat([]byte(body), runClaims(), []string{"m1"})
	if p != nil {
		t.Fatal(p.code, p.message)
	}
	// Models read a schema in order, so it must not be sorted.
	if s := string(c.body); strings.Index(s, "zeta") > strings.Index(s, "alpha") {
		t.Errorf("the schema was reordered: %s", s)
	}
	var want, got map[string]any
	_ = json.Unmarshal([]byte(body), &want)
	_ = json.Unmarshal(c.body, &got)
	want["stream_options"] = map[string]any{"include_usage": true}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestOutputLimit(t *testing.T) {
	for fields, want := range map[string]string{
		``:                             "max_tokens:100",
		`,"max_tokens":null`:           "max_tokens:100",
		`,"max_tokens":40`:             "max_tokens:40",
		`,"max_tokens":4000`:           "max_tokens:100",
		`,"max_completion_tokens":400`: "max_completion_tokens:100",
		`,"max_completion_tokens":400,"max_tokens":30`: "max_completion_tokens:100 max_tokens:30",
	} {
		got, code := check(t, with(fields))
		delete(got, "model")
		delete(got, "messages")
		if s := strings.Trim(strings.TrimPrefix(fmt.Sprint(got), "map"), "[]"); code != "" || s != want {
			t.Errorf("%s: %s %s, want %s", fields, s, code, want)
		}
	}
}

// Nothing passes unexamined below the top level either.
func TestNestedFieldsThatAreRefused(t *testing.T) {
	kwargs := func(s string) string { return with(`,"chat_template_kwargs":` + s) }
	tool := func(function string) string {
		return with(`,"tools":[{"type":"function","function":` + function + `}]`)
	}
	schema := func(s string) string { return tool(`{"name":"f","parameters":{"a":[` + s + `]}}`) }
	details := func(s string) string {
		return message(`{"role":"assistant","content":"x","reasoning_details":` + s + `}`)
	}
	const parameter, refusedTool = "parameter_not_allowed", "tool_not_allowed"
	const refusedMessage, remote = "message_not_allowed", "remote_content"
	for name, tt := range map[string]struct{ body, code string }{
		"template":             {with(`,"chat_template":"{{ x }}"`), parameter},
		"template in kwargs":   {kwargs(`{"chat_template":"{% for m in messages %}{% endfor %}"}`), parameter},
		"template as a level":  {kwargs(`{"reasoning_effort":"{{ x }}"}`), parameter},
		"template as a flag":   {kwargs(`{"enable_thinking":"{{ x }}"}`), parameter},
		"unknown kwarg":        {kwargs(`{"documents":"x"}`), parameter},
		"object in kwargs":     {kwargs(`{"enable_thinking":{"a":1}}`), parameter},
		"kwargs as a list":     {kwargs(`["chat_template"]`), parameter},
		"reasoning members":    {with(`,"reasoning":{"effort":"high","url":"https://e.test"}`), parameter},
		"thinking members":     {with(`,"thinking":{"type":"enabled","tool":{}}`), parameter},
		"metadata object":      {with(`,"metadata":{"a":{"url":"https://e.test"}}`), parameter},
		"unlimited budget":     {with(`,"thinking":{"budget_tokens":-1}`), parameter},
		"budget as text":       {with(`,"reasoning":{"max_tokens":"1000000"}`), parameter},
		"budget as a fraction": {with(`,"reasoning":{"max_tokens":1e30}`), parameter},
		"effort as a budget":   {with(`,"reasoning_effort":1000000`), parameter},
		"effort as digits":     {with(`,"reasoning_effort":"1000000"`), parameter},
		"nested effort":        {with(`,"reasoning":{"effort":1000000}`), parameter},

		"tool with a server":  {tool(`{"name":"f","server_url":"https://e.test"}`), refusedTool},
		"tool without object": {tool(`"f"`), refusedTool},
		"call with a server": {message(`{"role":"assistant","tool_calls":[{"type":"function",` +
			`"function":{"name":"f","arguments":"{}","server_url":"https://e.test"}}]}`), refusedTool},
		"choice with more": {with(`,"tool_choice":{"type":"function","function":{"name":"f","url":"x"}}`),
			refusedTool},

		"image in reasoning details": {details(`[{"type":"image_url","image_url":{"url":"https://e.test"}}]`),
			refusedMessage},
		"object in reasoning details": {details(`[{"type":"reasoning.text","text":{"url":"x"}}]`),
			refusedMessage},
		"reasoning details as text": {details(`"x"`), refusedMessage},
		"reasoning as an object": {message(`{"role":"assistant","reasoning":{"url":"https://e.test"}}`),
			refusedMessage},
		"name as an object": {message(`{"role":"user","content":"x","name":{"url":"x"}}`), refusedMessage},
		"cache control with more": {message(`{"role":"user","content":"x","cache_control":{"url":"x"}}`),
			refusedMessage},

		"remote $ref":          {schema(`{"$ref":"https://e.test/x"}`), remote},
		"relative $ref":        {schema(`{"$ref":"other.json"}`), remote},
		"remote $dynamicRef":   {schema(`{"$dynamicRef":"https://e.test/x"}`), remote},
		"remote $recursiveRef": {schema(`{"$recursiveRef":"https://e.test/x"}`), remote},
		"remote $id":           {schema(`{"$id":"https://e.test/x","$ref":"#/a"}`), remote},
		"remote id":            {schema(`{"id":"https://e.test/x","$ref":"#/a"}`), remote},
		"remote $schema":       {schema(`{"$schema":"https://e.test/x"}`), remote},
	} {
		if _, code := check(t, tt.body); code != tt.code {
			t.Errorf("%s: %q, want %q", name, code, tt.code)
		}
	}
}

func TestReasoningOptions(t *testing.T) {
	for fields, want := range map[string]string{
		// Lowered to the output limit of the request, which may be below the run's.
		`"max_tokens":10,"thinking":{"type":"enabled","budget_tokens":1000000}`: `"thinking":{"budget_tokens":10,"type":"enabled"}`,
		`"reasoning":{"max_tokens":1000000}`:                                    `"reasoning":{"max_tokens":100}`,
		`"chat_template_kwargs":{"thinking_budget":1000000}`:                    `"chat_template_kwargs":{"thinking_budget":100}`,
		// Left as they are.
		`"reasoning":{"max_tokens":60,"exclude":true}`:                              `"reasoning":{"max_tokens":60,"exclude":true}`,
		`"thinking":{"type":"disabled"}`:                                            `"thinking":{"type":"disabled"}`,
		`"thinking":null,"reasoning":null`:                                          `"thinking":null`,
		`"chat_template_kwargs":{"enable_thinking":false,"reasoning_effort":"low"}`: `"chat_template_kwargs":{"enable_thinking":false,"reasoning_effort":"low"}`,
		`"reasoning_effort":"xhigh","enable_thinking":true`:                         `"reasoning_effort":"xhigh"`,
	} {
		c, p := checkChat([]byte(with(","+fields)), runClaims(), []string{"m1"})
		if p != nil {
			t.Errorf("%s: %s", fields, p.message)
		} else if !strings.Contains(string(c.body), want) {
			t.Errorf("%s: sent %s", fields, c.body)
		}
	}
}

// What providers return, and clients send back, still passes.
func TestReasoningCanBeSentBack(t *testing.T) {
	body := message(`{"role":"assistant","content":"x","reasoning":"hm","reasoning_details":[` +
		`{"type":"reasoning.text","text":"hm","signature":"ab","format":"some-model-v1",` +
		`"index":0,"id":null},{"type":"reasoning.encrypted","data":"AA=="}],` +
		`"cache_control":{"type":"ephemeral","ttl":"5m"}}`)
	if _, code := check(t, body); code != "" {
		t.Error(code)
	}
	schema := with(`,"tools":[{"type":"function","function":{"name":"f","description":"d",` +
		`"strict":true,"parameters":{"$schema":"http://json-schema.org/draft-07/schema#",` +
		`"properties":{"id":{"type":"string","examples":[{"id":"a"}]}}}}}]`)
	if _, code := check(t, schema); code != "" {
		t.Error(code)
	}
}
