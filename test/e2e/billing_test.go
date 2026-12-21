package e2e

import (
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
)

// apiTestKey has the shape of a key and is not one.
const apiTestKey = "sk-ant-api03-not-a-real-key-0123456789abcdefghijklmnop"

const subscriptionAgent = "{type: claude-cli, max_concurrent: 1, options: {image: agent, config_volume: claude-config}}"

// useAgents replaces the agent every stage uses, and appends other agents and stages.
func (e *env) useAgents(claude, others, stages string) {
	e.t.Helper()
	e.t.Setenv("E2E_API_KEY", apiTestKey)
	e.cfgYAML = bytes.Replace(e.cfgYAML, []byte(subscriptionAgent), []byte(claude+others), 1)
	e.cfgYAML = append(e.cfgYAML, stages...)
	e.boot()
}

const keyAgent = "{type: claude-cli, max_concurrent: 1, options: {image: agent, billing_mode: api_key, api_key_env: E2E_API_KEY, session_volume: claude-config}}"

// everyFile is all a process left on disk under a directory, the database included.
func everyFile(t *testing.T, dir string) string {
	t.Helper()
	var all strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := os.ReadFile(p)
		all.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all.String()
}

func TestAPIKeyAgentTakesATicketToADraftPullRequest(t *testing.T) {
	e := setup(t)
	var logs strings.Builder
	e.logs = &logs
	e.useAgents(keyAgent, "", "      reviewers: [{agent: claude, runtime: local, model: review-model}]\n")
	e.approve()
	task := e.wantState(core.StateCompleted)

	if !strings.Contains(e.invocations(), "--resume "+task.Sessions[core.RolePlanner]) {
		t.Fatalf("the planner did not resume:\n%s", e.invocations())
	}
	if e.agentRuns(implementerTools) == 0 || !strings.Contains(e.invocations(), "review-model") {
		t.Fatalf("not every role ran:\n%s", e.invocations())
	}
	if strings.Contains(e.invocations(), "ENV API_KEY=[]") {
		t.Fatal("a run had no key")
	}

	// Only agent workloads get the key, and they get nothing else.
	agents := 0
	for _, s := range e.rt.Specs {
		_, has := s.Secrets["ANTHROPIC_API_KEY"]
		if isAgent := s.Image == "agent"; has != isAgent {
			t.Errorf("%s: has the key = %v", s.Name, has)
		} else if isAgent {
			agents++
			if len(s.Secrets) != 1 || s.Trust != core.TrustCredentialed {
				t.Errorf("%s: secrets %v, trust %q", s.Name, s.Secrets, s.Trust)
			}
		}
		if strings.Contains(fmt.Sprintf("%v %v %+v", s.Env, s.Command, s), apiTestKey) {
			t.Errorf("%s shows the key", s.Name)
		}
	}
	if agents == 0 {
		t.Fatal("no agent workload was seen")
	}

	cfg, err := config.LoadBytes(e.cfgYAML, os.LookupEnv, e.registry().Known)
	if err != nil {
		t.Fatal(err)
	}
	rendered, err := cfg.Render()
	if err != nil {
		t.Fatal(err)
	}
	pr := e.gh.PullRequests(repo)[0]
	for where, text := range map[string]string{
		"logs": logs.String(), "database": everyFile(t, filepath.Join(e.root, "data")),
		"comments": e.botComments(), "prompts": e.prompts(), "pull request": pr.Title + pr.Body,
		"rendered configuration": string(rendered),
	} {
		if text == "" {
			t.Errorf("%s: nothing to check", where)
		}
		if strings.Contains(text, apiTestKey) {
			t.Errorf("the key is in the %s", where)
		}
	}
}

// Whatever stops one agent, its work waits: the other one, billed another way and ready to
// run, is not asked.
func TestNoErrorMovesWorkBetweenASubscriptionAndAKey(t *testing.T) {
	const otherSub = "\n  other: {type: claude-cli, options: {image: agent, config_volume: other}}"
	const otherKey = "\n  other: {type: claude-cli, options: {image: agent, billing_mode: api_key, api_key_env: E2E_API_KEY, session_volume: other}}"
	const describer = "      describer: {agent: other, runtime: local}\n"
	for _, tc := range []struct {
		name, scenario, agent, other, reason, comment string
	}{
		{"key refused", "key_refused", keyAgent, otherSub, "API key was refused", "API key needs"},
		{"key out of credit", "quota", keyAgent, otherSub, "credit or spending limit", ""},
		{"key rate limited", "rate_limited", keyAgent, otherSub, "rate limited", ""},
		{"login lost", "login_expired", subscriptionAgent, otherKey, "login is required", "log in again"},
		{"plan used up", "quota", subscriptionAgent, otherKey, "subscription usage limit", ""},
		{"plan rate limited", "rate_limited", subscriptionAgent, otherKey, "rate limited", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			e.useAgents(tc.agent, tc.other, describer)
			e.scenario(tc.scenario)
			e.openIssue()
			e.settle()
			e.boot()
			e.settle()
			task := e.wantState(core.StateQuotaPaused)
			if !strings.Contains(task.Reason, tc.reason) {
				t.Errorf("reason = %q", task.Reason)
			}
			if !strings.Contains(e.botComments(), tc.comment) {
				t.Errorf("comments:\n%s", e.botComments())
			}
			if tc.agent == keyAgent && strings.Contains(e.botComments()+task.Reason, "log in") {
				t.Errorf("told to log in: %s\n%s", task.Reason, e.botComments())
			}
			if _, err := os.Stat(e.rt.VolumePath("other")); err == nil {
				t.Error("the other agent ran")
			}
		})
	}
}
