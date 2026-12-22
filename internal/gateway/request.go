package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"slices"
	"strconv"

	"github.com/ungarscool1/goblins/internal/runtoken"
)

// Only parameters known to be harmless pass. A provider may offer others that search the web,
// change the model or price, or ask for more output than the gateway counted.
var parameters = []string{
	"model", "messages", "tools", "tool_choice", "parallel_tool_calls", "stream",
	"stream_options", "max_tokens", "max_completion_tokens", "n", "temperature", "top_p",
	"top_k", "min_p", "stop", "seed", "presence_penalty", "frequency_penalty",
	"repetition_penalty", "logit_bias", "logprobs", "top_logprobs", "response_format",
	"reasoning_effort", "reasoning", "thinking", "enable_thinking", "chat_template_kwargs",
	"verbosity", "store", "metadata", "user", "prompt_cache_key", "safety_identifier",
}

// The two names of the output limit. Servers know one, the other, or both.
var outputLimits = []string{"max_tokens", "max_completion_tokens"}

// bytesPerToken is a low estimate, so that the input is rather counted too high than too low.
const bytesPerToken = 3

type object = map[string]jsontext.Value

// chat is a request that passed every check, as it will be sent.
type chat struct {
	model  string
	body   []byte
	tokens int64
}

// checkChat validates a request body and rewrites its limits. It decodes with a parser that
// refuses duplicate names at any depth, since the provider's could pick the other one.
func checkChat(body []byte, c runtoken.Claims, allowed []string) (chat, *problem) {
	var req object
	if err := json.Unmarshal(body, &req); err != nil || req == nil {
		return chat{}, badRequest("invalid_json",
			"the body must be a JSON object, without duplicate names")
	}
	if name, ok := onlyKnown(req, parameters); !ok {
		return chat{}, badRequest("parameter_not_allowed",
			"the parameter "+quote(name)+" is not allowed")
	}
	model, ok := text(req["model"])
	if !ok || !slices.Contains(c.Models, model) || !slices.Contains(allowed, model) {
		return chat{}, refuse(403, "model_not_allowed", "this run may not use that model")
	}
	if p := checkMessages(req["messages"]); p != nil {
		return chat{}, p
	}
	if p := checkTools(req); p != nil {
		return chat{}, p
	}
	if v, set := given(req, "n"); set {
		if n, ok := integer(v); !ok || n != 1 {
			return chat{}, badRequest("n_not_allowed", "only one answer per request is allowed")
		}
	}
	output, p := limitOutput(req, c.MaxOutputTokens)
	if p != nil {
		return chat{}, p
	}
	if p := askForUsage(req); p != nil {
		return chat{}, p
	}
	out, err := json.Marshal(req, json.Deterministic(true))
	if err != nil {
		return chat{}, badRequest("invalid_json", "the body cannot be encoded again")
	}
	input := (int64(len(out)) + bytesPerToken - 1) / bytesPerToken
	return chat{model: model, body: out, tokens: input + output}, nil
}

// limitOutput lowers the output limit the client chose, or sets one, and returns it.
func limitOutput(req object, limit int64) (int64, *problem) {
	var highest int64
	for _, name := range outputLimits {
		v, set := given(req, name)
		if !set {
			delete(req, name)
			continue
		}
		n, ok := integer(v)
		if !ok || n < 1 {
			return 0, badRequest("invalid_output_limit", name+" must be a positive integer")
		}
		n = min(n, limit)
		req[name] = number(n)
		highest = max(highest, n)
	}
	if highest == 0 {
		// Nearly every compatible server knows this name, and those that dropped it answer
		// with an error rather than without a limit.
		req["max_tokens"] = number(limit)
		return limit, nil
	}
	return highest, nil
}

// askForUsage makes the provider report usage, which streams leave out by default.
func askForUsage(req object) *problem {
	delete(req, "stream_options")
	v, set := given(req, "stream")
	if !set || v.Kind() == 'f' {
		return nil
	}
	if v.Kind() != 't' {
		return badRequest("invalid_stream", "stream must be true or false")
	}
	req["stream_options"] = jsontext.Value(`{"include_usage":true}`)
	return nil
}

// given returns a member that is present and not null.
func given(o object, name string) (jsontext.Value, bool) {
	v, ok := o[name]
	return v, ok && v.Kind() != 'n'
}

func onlyKnown(o object, known []string) (string, bool) {
	for name := range o {
		if !slices.Contains(known, name) {
			return name, false
		}
	}
	return "", true
}

func text(v jsontext.Value) (string, bool) {
	var s string
	if len(v) == 0 || v.Kind() != '"' || json.Unmarshal(v, &s) != nil {
		return "", false
	}
	return s, true
}

func integer(v jsontext.Value) (int64, bool) {
	var n int64
	if v.Kind() != '0' || json.Unmarshal(v, &n) != nil {
		return 0, false
	}
	return n, true
}

func number(n int64) jsontext.Value { return jsontext.Value(strconv.FormatInt(n, 10)) }

// quote shows a name the client sent, shortened, back to that client.
func quote(s string) string {
	if len(s) > 64 {
		s = s[:64] + "..."
	}
	return strconv.Quote(s)
}
