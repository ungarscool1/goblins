package config

import (
	"strings"
	"testing"
)

func withSecurity(security, policy string) string {
	cfg := strings.Replace(valid, "agents: {a1",
		"validations: {v1: {type: fake}}\nreviews: {audit: {type: fake}}\nagents: {a1", 1)
	cfg = strings.Replace(cfg, "    repository: acme/demo",
		"    repository: acme/demo\n    validation: v1\n    security: {"+security+"}", 1)
	const last = "allow_skipped_review: true"
	return strings.Replace(cfg, last, last+policy, 1)
}

func TestSecurity(t *testing.T) {
	const ok = "provider: audit, capability: security-service, boundary_checks: [authz]"
	for name, tc := range map[string]struct{ security, policy, want string }{
		"off":            {"", "", ""},
		"optional":       {ok, "", ""},
		"required":       {ok + ", required: true, min_severity: medium", "", ""},
		"trusted access": {strings.Replace(ok, "security-service", "trusted-access", 1), "", ""},
		"extra rules": {ok + `, risk: [{area: pay, paths: ["pay/**"], patterns: ["Charge"]}]`,
			"", ""},
		"no provider":         {"required: true", "", "provider: required"},
		"an unknown provider": {strings.Replace(ok, "audit", "other", 1), "", "undefined instance"},
		"no capability": {"provider: audit, boundary_checks: [authz]", "",
			"must be security-service or trusted-access"},
		"a standard review": {strings.Replace(ok, "security-service", "standard-review", 1), "",
			"stages.reviewers"},
		"no boundary check": {"provider: audit, capability: security-service", "",
			"boundary_checks"},
		"an unknown severity":            {ok + ", min_severity: scary", "", "min_severity"},
		"a task that ends at its report": {ok, ", stop_at_report: true", "stop_at_report"},
		"a rule with no area":            {ok + `, risk: [{paths: ["x"]}]`, "", "area"},
		"a rule that matches nothing": {ok + ", risk: [{area: billing}]", "",
			"needs paths or patterns"},
		"a broken pattern": {ok + `, risk: [{area: billing, patterns: ["("]}]`, "",
			"invalid regular expression"},
		"a broken path": {ok + `, risk: [{area: billing, paths: ["a/[/**"]}]`, "",
			"invalid path pattern"},
		"turning a rule off": {ok + ", ignore: [network]", "", "ignore"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadBytes([]byte(withSecurity(tc.security, tc.policy)), noEnv, knownFake)
			if tc.want == "" && err != nil {
				t.Fatal(err)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}
