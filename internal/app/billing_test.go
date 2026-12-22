package app

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/builtin"
	"github.com/ungarscool1/goblins/internal/providers/fake"
)

// buildWith starts an installation up to the point where it would run, with these agents.
func buildWith(t *testing.T, stages string) (config.Config, *System, error) {
	t.Helper()
	t.Setenv("BILLING_TEST_KEY", "sk-ant-api03-not-a-real-key-0123456789abcdefghijklmnop")
	reg := builtin.Registry(fake.NewWorld())
	cfg, err := config.LoadBytes(fmt.Appendf(nil, `
version: 1
installation: {name: billing, data_dir: %s}
trackers: {m: {type: fake}}
scms: {m: {type: fake}}
runtimes: {m: {type: fake}}
agents:
  free: {type: fake}
  sub: {type: claude-cli, options: {image: i, config_volume: login}}
  codex: {type: codex-cli, options: {image: i}}
  key: {type: claude-cli, options: {image: i, billing_mode: api_key, api_key_env: BILLING_TEST_KEY}}
  key-on-login: {type: claude-cli, options: {image: i, billing_mode: api_key, api_key_env: BILLING_TEST_KEY, session_volume: login}}
projects:
  - id: demo
    tracker: m
    scm: m
    repository: example/demo
    policy: {allow_unvalidated_draft_pr: true, allow_skipped_review: true}
    stages:
%s`, t.TempDir(), stages), nil, reg.Known)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Storage.Path = filepath.Join(t.TempDir(), "db")
	store, err := OpenStore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sys, err := Build(cfg, store, slog.New(slog.DiscardHandler), Options{Registry: reg})
	return cfg, sys, err
}

func stagesOf(planner, implementer string, reviewers ...string) string {
	s := fmt.Sprintf("      planner: {agent: %s, runtime: m}\n      implementer: {agent: %s, runtime: m}\n",
		planner, implementer)
	if len(reviewers) > 0 {
		s += "      reviewers:\n"
	}
	for _, r := range reviewers {
		s += fmt.Sprintf("        - {agent: %s, runtime: m}\n", r)
	}
	return s
}

func TestReviewersNeverMixASubscriptionAndAKey(t *testing.T) {
	for _, list := range [][]string{{"sub", "key"}, {"key", "sub"}, {"codex", "key"},
		{"key", "free", "codex"}} {
		_, _, err := buildWith(t, stagesOf("sub", "sub", list...))
		if !core.IsKind(err, core.KindInvalid) || !strings.Contains(err.Error(), "demo") ||
			!strings.Contains(err.Error(), "stages.reviewers") {
			t.Errorf("%v: %v", list, err)
		}
	}
	for _, list := range [][]string{nil, {"sub", "codex"}, {"key"}, {"free", "key"},
		{"sub", "free"}} {
		// The other stages have no successor, so they are free to differ.
		if _, _, err := buildWith(t, stagesOf("sub", "key", list...)); err != nil {
			t.Errorf("%v: %v", list, err)
		}
	}
}

func TestKeyAgentNeverMountsALogin(t *testing.T) {
	_, _, err := buildWith(t, stagesOf("sub", "key-on-login"))
	if !core.IsKind(err, core.KindInvalid) || !strings.Contains(err.Error(), "subscription login") {
		t.Fatalf("err = %v", err)
	}
}

func TestAgentsMustSayHowTheyAreBilled(t *testing.T) {
	silent := fake.NewAgent("silent")
	silent.Billing = ""
	err := checkAgentBilling(map[string]core.AgentProvider{"silent": silent})
	if !core.IsKind(err, core.KindInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestBillingIsShown(t *testing.T) {
	cfg, sys, err := buildWith(t, stagesOf("sub", "key"))
	if err != nil {
		t.Fatal(err)
	}
	console := strings.Join(consoleAgents(cfg, sys.Agents)("demo"), "\n")
	if console != "planner: sub, billing subscription\nimplementer: key, billing api_key" {
		t.Errorf("console = %q", console)
	}
	var logs strings.Builder
	logBilling(slog.New(slog.NewTextHandler(&logs, nil)), sys.Agents)
	doctor := authLine(sys.Agents["key"].Info(), core.AuthStatus{State: core.AuthOK})
	for _, s := range []string{logs.String(), doctor} {
		if !strings.Contains(s, "key") || !strings.Contains(s, "billing_mode") ||
			!strings.Contains(s, "api_key") || strings.Contains(s, "sk-ant") {
			t.Errorf("output = %q", s)
		}
	}
	keys := apiBilledKeys(sys.Agents)
	if len(keys) != 1 || !keys[limitKey("key")] {
		t.Errorf("limit keys = %v", keys)
	}
}
