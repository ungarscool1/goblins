//go:build smoke

// Opt-in smoke test of the Claude adapter with a real API key. IT COSTS MONEY: every run is
// billed to the key's Anthropic Console workspace, probably a few cents. It needs a Docker
// engine and the agent image, and reads the key from a file so that it stays out of the
// shell's history:
//
//	GOBLINS_SMOKE_CLAUDE_API=spend-money GOBLINS_SMOKE_API_KEY_FILE=/path/to/key \
//	  go test -tags smoke -run ClaudeAPISmoke -v ./test/integration/
package integration

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/claude"
	"github.com/ungarscool1/goblins/internal/runtime/docker"
)

func TestClaudeAPISmoke(t *testing.T) {
	keyFile := os.Getenv("GOBLINS_SMOKE_API_KEY_FILE")
	if os.Getenv("GOBLINS_SMOKE_CLAUDE_API") != "spend-money" || keyFile == "" {
		t.Skip("set GOBLINS_SMOKE_CLAUDE_API=spend-money and GOBLINS_SMOKE_API_KEY_FILE; this test is billed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	stamp := fmt.Sprint(time.Now().UnixNano())
	network, volume := "goblins-smoke-"+stamp, "goblins-smoke-sessions-"+stamp
	rt, err := docker.New("docker", docker.Options{Host: os.Getenv("DOCKER_HOST"), Network: network})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = rt.RemoveVolume(context.Background(), volume)
		_ = exec.Command("docker", "network", "rm", network).Run()
	})
	reg := providers.NewRegistry()
	claude.Register(reg)
	agent, err := providers.As[core.AgentProvider](reg, providers.KindAgent, "claude-cli", "smoke",
		providers.Deps{}, providers.Options{"billing_mode": "api_key", "api_key_file": keyFile,
			"session_volume": volume,
			"image":          cmp.Or(os.Getenv("GOBLINS_SMOKE_AGENT_IMAGE"), "goblins-agent-claude:dev")})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := agent.AuthStatus(ctx, rt); err != nil || st.State != core.AuthOK {
		t.Fatalf("auth = %+v, %v", st, err)
	}
	ask := func(name, prompt, session string) core.AgentResult {
		t.Helper()
		res, err := agent.Run(ctx, core.AgentRequest{IdempotencyKey: name + stamp,
			WorkloadName: "goblins-smoke-" + name + "-" + stamp, Role: core.RolePlanner,
			Prompt: prompt, Model: cmp.Or(os.Getenv("GOBLINS_SMOKE_MODEL"), "haiku"),
			ResumeSessionID: session, Runtime: rt, WorkDir: "/workspace",
			Timeout: 2 * time.Minute}, func(core.AgentEvent) {})
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: %d input and %d output tokens, about $%.4f by the CLI's estimate", name,
			res.Usage.InputTokens, res.Usage.OutputTokens, res.EstimatedCostUSD)
		return res
	}
	first := ask("first", "Remember the word heron. Reply with exactly: ok", "")
	if first.Usage.InputTokens == 0 || first.EstimatedCostUSD == 0 {
		t.Errorf("nothing reported: %+v", first)
	}
	again := ask("resume", "Which word did I ask you to remember? Reply with that word only.",
		first.SessionID)
	if !strings.Contains(strings.ToLower(again.Output), "heron") {
		t.Errorf("the session was not resumed: %q", again.Output)
	}
}
