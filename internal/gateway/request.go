package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"slices"
	"strconv"

	"github.com/ungarscool1/goblins/internal/runtoken"
)

// Only parameters known to be harmless pass, with values of the expected form. A provider may
// offer others that search the web, change the model or price, or ask for more output than the
// gateway counted.
var parameters = fields{
	// These have checks of their own, whose errors say more.
	"model": anything, "messages": anything, "tools": anything, "tool_choice": anything,
	"stream": anything, "stream_options": anything, "n": anything, "max_tokens": anything,
	"max_completion_tokens": anything, "response_format": anything,

	"temperature": isNumber, "top_p": isNumber, "top_k": isNumber, "min_p": isNumber,
	"presence_penalty": isNumber, "frequency_penalty": isNumber, "repetition_penalty": isNumber,
	"seed": isNumber, "stop": either(isText, listOf(isText)), "logit_bias": mapOf(isNumber),
	"logprobs": isFlag, "top_logprobs": isNumber, "parallel_tool_calls": isFlag,
	"store": isFlag, "metadata": mapOf(isText), "user": isText, "prompt_cache_key": isText,
	"safety_identifier": isText, "verbosity": isWord,

	// Some servers take a number here, as a budget. Only names of levels are accepted.
	"reasoning_effort": isLevel, "enable_thinking": isFlag,
	"thinking": fields{"type": isWord, "budget_tokens": isBudget,
		"clear_thinking": isFlag}.shape,
	"reasoning": fields{"effort": isLevel, "max_tokens": isBudget, "enabled": isFlag,
		"exclude": isFlag, "summary": isWord}.shape,
	// These are variables of a local server's prompt template. The server also takes the
	// template itself here, so names are matched as well.
	"chat_template_kwargs": fields{"enable_thinking": isFlag, "thinking": isFlag,
		"preserve_thinking": isFlag, "clear_thinking": isFlag, "reasoning_effort": isLevel,
		"thinking_budget": isBudget}.shape,
}

var responseFormat = fields{"type": isWord, "json_schema": fields{"name": isText,
	"description": isText, "strict": isFlag, "schema": isSchema}.shape}

// budgets are the places where a request can say how much to reason. A provider that counts
// reasoning apart from the answer does not hold it to the output limit.
var budgets = map[string]string{
	"thinking": "budget_tokens", "reasoning": "max_tokens",
	"chat_template_kwargs": "thinking_budget",
}

var levelRE = regexp.MustCompile(`^[a-z]{1,16}$`)

func isLevel(v jsontext.Value) bool {
	s, ok := text(v)
	return ok && levelRE.MatchString(s)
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
	if name, bad := parameters.misfit(req); bad {
		return chat{}, badRequest("parameter_not_allowed",
			"the parameter "+quote(name)+" is not allowed, or not with that value")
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
	if v, set := given(req, "response_format"); set && !responseFormat.shape(v) {
		return chat{}, badRequest("response_format_not_allowed", "response_format must be a "+
			"known type, with a schema that names no other document")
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
	if err := limitBudgets(req, output); err != nil {
		return chat{}, badRequest("invalid_json", "the body cannot be encoded again")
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

// limitBudgets lowers reasoning budgets to the output limit of the request.
func limitBudgets(req object, output int64) error {
	for parameter, member := range budgets {
		v, set := given(req, parameter)
		if !set {
			continue
		}
		var o object
		if err := json.Unmarshal(v, &o); err != nil {
			return err
		}
		budget, set := given(o, member)
		if n, _ := integer(budget); !set || n <= output {
			continue
		}
		o[member] = number(output)
		lowered, err := json.Marshal(o, json.Deterministic(true))
		if err != nil {
			return err
		}
		req[parameter] = lowered
	}
	return nil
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

func text(v jsontext.Value) (string, bool) {
	var s string
	if len(v) == 0 || v.Kind() != '"' || json.Unmarshal(v, &s) != nil {
		return "", false
	}
	return s, true
}

func integer(v jsontext.Value) (int64, bool) {
	var n int64
	if len(v) == 0 || v.Kind() != '0' || json.Unmarshal(v, &n) != nil {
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
