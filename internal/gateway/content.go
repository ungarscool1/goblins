package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strings"
)

// A provider fetches what a message links to, and runs the tools it hosts, from its own
// network. Either would carry data to an address of the attacker's choosing, past every
// network policy. So messages and tools are matched against what is known to be inert.

var messageFields = []string{"role", "content", "name", "tool_calls", "tool_call_id", "refusal",
	"reasoning", "reasoning_content", "reasoning_details", "cache_control"}

func checkMessages(v jsontext.Value) *problem {
	var messages []object
	if len(v) == 0 || json.Unmarshal(v, &messages) != nil || len(messages) == 0 {
		return badRequest("invalid_messages", "messages must be a list of objects")
	}
	for _, m := range messages {
		if name, ok := onlyKnown(m, messageFields); !ok {
			return badRequest("message_not_allowed",
				"the message field "+quote(name)+" is not allowed")
		}
		if p := checkContent(m); p != nil {
			return p
		}
		if calls, set := given(m, "tool_calls"); set {
			if p := onlyFunctions(calls, []string{"id", "index", "type", "function"}); p != nil {
				return p
			}
		}
	}
	return nil
}

func checkContent(m object) *problem {
	v, set := given(m, "content")
	if !set || v.Kind() == '"' {
		return nil
	}
	var parts []object
	if json.Unmarshal(v, &parts) != nil {
		return badRequest("invalid_messages", "content must be text or a list of parts")
	}
	for _, part := range parts {
		if p := checkPart(part); p != nil {
			return p
		}
	}
	return nil
}

func checkPart(part object) *problem {
	kind, _ := text(part["type"])
	inline := true
	switch kind {
	case "text", "refusal":
		if _, ok := text(part[kind]); !ok {
			return badRequest("invalid_messages", "a part of type "+kind+" must hold text")
		}
	case "image_url":
		inline = isInline(part[kind], "url", []string{"url", "detail"})
	case "file":
		inline = isInline(part[kind], "file_data", []string{"file_data", "filename"})
	default:
		return badRequest("content_not_allowed", "content of type "+quote(kind)+
			" is not allowed")
	}
	if !inline {
		return badRequest("remote_content",
			"images and files must be sent inline, as data: URLs, not as links")
	}
	// A server may look at a link beside the declared type, so nothing else is accepted.
	if name, ok := onlyKnown(part, []string{"type", kind, "cache_control"}); !ok {
		return badRequest("content_not_allowed", "the content field "+quote(name)+
			" is not allowed")
	}
	return nil
}

// isInline reports whether an attachment carries its data itself.
func isInline(v jsontext.Value, field string, known []string) bool {
	var o object
	if len(v) == 0 || json.Unmarshal(v, &o) != nil {
		return false
	}
	_, ok := onlyKnown(o, known)
	data, _ := text(o[field])
	return ok && strings.HasPrefix(data, "data:")
}

func checkTools(req object) *problem {
	if v, set := given(req, "tools"); set {
		if p := onlyFunctions(v, []string{"type", "function", "cache_control"}); p != nil {
			return p
		}
	}
	for _, name := range []string{"tools", "response_format"} {
		var schema any
		if v, set := given(req, name); set && (json.Unmarshal(v, &schema) != nil ||
			hasRemoteRef(schema)) {
			return badRequest("remote_content", "a schema may only refer to itself")
		}
	}
	v, set := given(req, "tool_choice")
	if !set {
		return nil
	}
	if s, ok := text(v); ok && slices.Contains([]string{"none", "auto", "required"}, s) {
		return nil
	}
	list := append(append(jsontext.Value("["), v...), ']')
	return onlyFunctions(list, []string{"type", "function"})
}

// onlyFunctions refuses any tool but functions, which the client runs itself.
func onlyFunctions(v jsontext.Value, known []string) *problem {
	refused := badRequest("tool_not_allowed",
		"only tools of type function are allowed, not those a provider runs")
	var tools []object
	if json.Unmarshal(v, &tools) != nil {
		return refused
	}
	for _, t := range tools {
		kind, _ := text(t["type"])
		if _, ok := onlyKnown(t, known); !ok || kind != "function" {
			return refused
		}
	}
	return nil
}

// hasRemoteRef finds JSON Schema references to another document, which some servers fetch.
func hasRemoteRef(v any) bool {
	switch v := v.(type) {
	case []any:
		return slices.ContainsFunc(v, hasRemoteRef)
	case map[string]any:
		for name, member := range v {
			ref, isText := member.(string)
			remote := isText && !strings.HasPrefix(ref, "#")
			if remote && (name == "$ref" || name == "$dynamicRef") || hasRemoteRef(member) {
				return true
			}
		}
	}
	return false
}
