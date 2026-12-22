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

var (
	cacheControl = fields{"type": isWord, "ttl": isWord}.shape

	messageFields = fields{"role": isWord, "name": isText, "tool_call_id": isText,
		"refusal": isText, "reasoning": isText, "reasoning_content": isText,
		"reasoning_details": listOf(reasoningDetail.shape), "cache_control": cacheControl,
		// Checked apart, for errors that say more.
		"content": anything, "tool_calls": anything}

	reasoningDetail = fields{"type": isWord, "text": isText, "summary": isText, "data": isText,
		"signature": isText, "id": isText, "format": isWord, "index": isNumber}

	imageFields = fields{"url": isInline, "detail": isWord}
	fileFields  = fields{"file_data": isInline, "filename": isText}

	toolFields = fields{"type": isWord, "cache_control": cacheControl, "function": fields{
		"name": isText, "description": isText, "strict": isFlag, "parameters": isObject}.shape}
	callFields = fields{"type": isWord, "id": isText, "index": isNumber,
		"function": fields{"name": isText, "arguments": isText}.shape}
	choiceFields = fields{"type": isWord, "function": fields{"name": isText}.shape}
)

func anything(jsontext.Value) bool { return true }

// isInline accepts an attachment that carries its data itself.
func isInline(v jsontext.Value) bool {
	s, ok := text(v)
	return ok && strings.HasPrefix(s, "data:")
}

func checkMessages(v jsontext.Value) *problem {
	var messages []object
	if len(v) == 0 || json.Unmarshal(v, &messages) != nil || len(messages) == 0 {
		return badRequest("invalid_messages", "messages must be a list of objects")
	}
	for _, m := range messages {
		if name, bad := messageFields.misfit(m); bad {
			return badRequest("message_not_allowed",
				"the message field "+quote(name)+" is not allowed, or not with that value")
		}
		if p := checkContent(m); p != nil {
			return p
		}
		if calls, set := given(m, "tool_calls"); set {
			if p := onlyFunctions(calls, callFields); p != nil {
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
	holds := isText
	switch kind {
	case "text", "refusal":
	case "image_url":
		holds = imageFields.shape
	case "file":
		holds = fileFields.shape
	default:
		return badRequest("content_not_allowed", "content of type "+quote(kind)+
			" is not allowed")
	}
	v := part[kind]
	switch {
	case len(v) > 0 && holds(v):
	case kind == "text" || kind == "refusal":
		return badRequest("invalid_messages", "a part of type "+kind+" must hold text")
	default:
		return badRequest("remote_content", "images and files must be sent inline, as "+
			"data: URLs, not as links")
	}
	// A server may look at a link beside the declared type, so nothing else is accepted.
	known := fields{"type": isWord, kind: holds, "cache_control": cacheControl}
	if name, bad := known.misfit(part); bad {
		return badRequest("content_not_allowed", "the content field "+quote(name)+
			" is not allowed")
	}
	return nil
}

func checkTools(req object) *problem {
	if v, set := given(req, "tools"); set {
		if p := onlyFunctions(v, toolFields); p != nil {
			return p
		}
		if p := checkSchemas(v); p != nil {
			return p
		}
	}
	v, set := given(req, "tool_choice")
	if !set {
		return nil
	}
	if s, ok := text(v); ok && slices.Contains([]string{"none", "auto", "required"}, s) {
		return nil
	}
	return onlyFunctions(append(append(jsontext.Value("["), v...), ']'), choiceFields)
}

// checkSchemas looks at the parameters of tools whose form is already known to be right.
func checkSchemas(v jsontext.Value) *problem {
	var tools []struct {
		Function struct {
			Parameters jsontext.Value `json:"parameters"`
		} `json:"function"`
	}
	if json.Unmarshal(v, &tools) != nil {
		return remoteSchema()
	}
	for _, t := range tools {
		p := t.Function.Parameters
		if len(p) > 0 && p.Kind() != 'n' && !isSchema(p) {
			return remoteSchema()
		}
	}
	return nil
}

func remoteSchema() *problem {
	return badRequest("remote_content",
		"a schema may not name another document, nor give itself an $id")
}

// onlyFunctions refuses any tool but functions, which the client runs itself.
func onlyFunctions(v jsontext.Value, known fields) *problem {
	refused := badRequest("tool_not_allowed",
		"only plain tools of type function are allowed, not those a provider runs")
	var tools []object
	if json.Unmarshal(v, &tools) != nil {
		return refused
	}
	for _, t := range tools {
		kind, _ := text(t["type"])
		if _, bad := known.misfit(t); bad || kind != "function" {
			return refused
		}
	}
	return nil
}
