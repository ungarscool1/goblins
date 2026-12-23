// Command fakeprovider is an OpenAI-compatible model that does what the prompt says, for tests
// of agents that run in containers. The last user message holds a line "SCRIPT " and a JSON list
// of steps. Each request plays the next one, and after the last the answer is "done".
//
// It prints every request it gets as one JSON line.
package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

type step struct {
	Tool string         `json:"tool"`
	Args map[string]any `json:"args"`
	Text string         `json:"text"`
	// Status refuses the request with Error.
	Status     int    `json:"status"`
	Error      string `json:"error"`
	RetryAfter string `json:"retry_after"`
	// Sleep starts an answer and does not end it.
	Sleep int `json:"sleep"`
}

type chat struct {
	Model    string `json:"model"`
	Messages []struct {
		Role    string `json:"role"`
		Content any    `json:"content"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	} `json:"tools"`
}

func main() {
	srv := &http.Server{Addr: ":9000", Handler: http.HandlerFunc(serve),
		ReadHeaderTimeout: 10 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// next finds the script in the last user message, and which step the conversation is at.
func next(c chat) step {
	var steps []step
	played := 0
	for _, m := range c.Messages {
		switch m.Role {
		case "user":
			_, script, _ := strings.Cut(plain(m.Content), "SCRIPT ")
			line, _, _ := strings.Cut(script, "\n")
			steps, played = nil, 0
			_ = json.Unmarshal([]byte(line), &steps)
		case "tool":
			played++
		}
	}
	if played < len(steps) {
		return steps[played]
	}
	return step{Text: "done"}
}

// plain is a message's text, which comes as a string or in parts.
func plain(content any) string {
	if s, ok := content.(string); ok {
		return s
	}
	var out strings.Builder
	parts, _ := content.([]any)
	for _, p := range parts {
		if part, ok := p.(map[string]any); ok {
			_, _ = fmt.Fprintln(&out, part["text"])
		}
	}
	return out.String()
}

func serve(w http.ResponseWriter, r *http.Request) {
	var c chat
	_ = json.NewDecoder(r.Body).Decode(&c)
	tools := []string{}
	for _, t := range c.Tools {
		tools = append(tools, t.Function.Name)
	}
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"path": r.URL.Path, "headers": r.Header,
		"model": c.Model, "messages": c.Messages, "tools": tools})

	s := next(c)
	if s.Status != 0 {
		if s.RetryAfter != "" {
			w.Header().Set("Retry-After", s.RetryAfter)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.Status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{
			"message": "refused by the fake provider", "type": s.Error, "code": s.Error}})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	delta, reason := map[string]any{"role": "assistant", "content": s.Text}, "stop"
	if s.Tool != "" {
		args, _ := json.Marshal(s.Args)
		delta, reason = map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
			"index": 0, "id": fmt.Sprintf("call_%d", time.Now().UnixNano()), "type": "function",
			"function": map[string]string{"name": s.Tool, "arguments": string(args)}}}}, "tool_calls"
	}
	send := func(fields map[string]any) {
		fields["id"], fields["object"], fields["created"] = "c", "chat.completion.chunk", 1
		fields["model"] = c.Model
		b, _ := json.Marshal(fields)
		_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		_ = http.NewResponseController(w).Flush()
	}
	send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": delta}}})
	if s.Sleep > 0 {
		select {
		case <-r.Context().Done():
		case <-time.After(time.Duration(s.Sleep) * time.Second):
		}
		return
	}
	send(map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{},
		"finish_reason": reason}}})
	send(map[string]any{"choices": []any{}, "usage": map[string]int{"prompt_tokens": 100,
		"completion_tokens": 10, "total_tokens": 110}})
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
