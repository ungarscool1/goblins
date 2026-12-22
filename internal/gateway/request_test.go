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
			`"json_schema":{"schema":{"$ref":"//e.test/x"}}}`), "remote_content"},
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
