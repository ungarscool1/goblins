package config

import (
	"strings"
	"testing"
)

func withCommands(commands string) string {
	cfg := strings.Replace(valid, "agents: {a1", "validations: {v1: {type: fake}}\nagents: {a1", 1)
	cfg = strings.Replace(cfg, "    repository: acme/demo",
		"    repository: acme/demo\n    validation: v1", 1)
	return strings.Replace(cfg, "allow_skipped_review: true",
		"allow_skipped_review: true, review_pull_requests: true, pull_request_commands: {"+
			commands+"}", 1)
}

func TestPullRequestCommands(t *testing.T) {
	for name, tc := range map[string]struct{ commands, want string }{
		"off":                  {"", ""},
		"review only":          {"handle: goblins-app, review: true", ""},
		"both, with an @":      {`handle: "@goblins-app", review: true, fix: true`, ""},
		"higher floors":        {"handle: g, fix: true, min_fix_permission: admin", ""},
		"no handle":            {"review: true", "handle: required"},
		"a handle with spaces": {`handle: "goblins app", review: true`, "invalid account name"},
		"a low review floor":   {"handle: g, review: true, min_review_permission: read", "write or admin"},
		"a low fix floor":      {"handle: g, fix: true, min_fix_permission: triage", "write or admin"},
		"an unknown floor":     {"handle: g, fix: true, min_fix_permission: owner", "write or admin"},
		"an unknown command":   {"handle: g, implement: true", "implement"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := LoadBytes([]byte(withCommands(tc.commands)), noEnv, knownFake)
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want containing %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			// Reviewing every pull request is on throughout, and never allows writing.
			c := cfg.Projects[0].Policy.PullRequestCommands
			if c.Fix != strings.Contains(tc.commands, "fix: true") {
				t.Fatalf("commands = %+v", c)
			}
		})
	}
	untested := strings.Replace(withCommands("handle: g, fix: true"), "    validation: v1\n", "", 1)
	if _, err := LoadBytes([]byte(untested), noEnv, knownFake); err == nil ||
		!strings.Contains(err.Error(), "needs validation") {
		t.Fatalf("fix without validation: %v", err)
	}
}
