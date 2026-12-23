package app

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/builtin"
	"github.com/ungarscool1/goblins/internal/providers/fake"
)

func securityConfig(t *testing.T, security string) config.Config {
	t.Helper()
	cfg, err := config.LoadBytes(fmt.Appendf(nil, `
version: 1
installation: {name: security, data_dir: %s}
trackers: {m: {type: fake}}
scms: {m: {type: fake}}
runtimes: {m: {type: fake}}
agents: {m: {type: fake}}
validations: {m: {type: fake}}
reviews: {audit: {type: codex-security}}
projects:
  - id: demo
    tracker: m
    scm: m
    repository: example/demo
    validation: m
    security: {%s}
    policy: {allow_skipped_review: true}
    stages:
      planner: {agent: m, runtime: m}
      implementer: {agent: m, runtime: m}
`, t.TempDir(), security), nil, builtin.Registry(fake.NewWorld()).Known)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func systemOf(t *testing.T, cfg config.Config) *System {
	t.Helper()
	world := fake.NewWorld()
	world.SetBranch("example/demo", "main", strings.Repeat("1", 40))
	store, err := OpenStore(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	sys, err := Build(cfg, store, nil, Options{Registry: builtin.Registry(world)})
	if err != nil {
		t.Fatal(err)
	}
	return sys
}

func TestDoctorSaysWhichSecurityReviewsThereAre(t *testing.T) {
	const on = "provider: audit, capability: trusted-access, boundary_checks: [authz]"
	for security, want := range map[string]struct {
		lines   int
		problem bool
	}{"": {0, false}, on: {3, false}, on + ", required: true": {3, true}} {
		sys := systemOf(t, securityConfig(t, security))
		var out strings.Builder
		err := Doctor(context.Background(), sys, func(f string, a ...any) {
			_, _ = fmt.Fprintf(&out, f, a...)
		})
		if got := strings.Count(out.String(), "security review audit: "); got != want.lines {
			t.Errorf("%q: %d lines in:\n%s", security, got, out.String())
		}
		if want.problem != (err != nil && strings.Contains(err.Error(), "will be blocked")) {
			t.Errorf("%q: %v", security, err)
		}
		if want.lines > 0 && !strings.Contains(out.String(), "policy.trusted_paths is empty") {
			t.Errorf("%q: no warning in:\n%s", security, out.String())
		}
	}
}

func TestSecurityPolicyComesFromTheProject(t *testing.T) {
	cfg := securityConfig(t, "provider: audit, capability: security-service, required: true, "+
		"boundary_checks: [authz], min_severity: medium, "+
		`risk: [{area: billing, paths: ["billing/**"], patterns: ["Charge"]}]`)
	p := policyFor(cfg.Projects[0]).Merge.Security
	if !p.Required || len(p.BoundaryChecks) != 1 || p.MinSeverity != core.ReviewMedium {
		t.Fatalf("policy = %+v", p)
	}
	s := systemOf(t, cfg).Projects["demo"].Security
	if !s.Required || s.Capability != core.SecurityService || len(s.Rules) != 1 ||
		len(s.Rules[0].Lines) != 1 {
		t.Fatalf("security = %+v", s)
	}
}
