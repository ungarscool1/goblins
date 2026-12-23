package app

import (
	"context"
	"fmt"
	"regexp"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/pipeline"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// securityFor builds a project's security review, or nothing if it has none.
func securityFor(b *builder, cfg config.Config, pc config.Project) (*pipeline.Security, error) {
	c := pc.Security
	if c.Provider == "" {
		return nil, nil
	}
	reviewer, err := build[core.SecurityReviewer](b, providers.KindReview, cfg.Reviews, c.Provider)
	if err != nil {
		return nil, err
	}
	s := &pipeline.Security{Reviewer: reviewer, Required: c.Required,
		Capability: core.SecurityCapability(c.Capability)}
	for _, r := range c.Risk {
		rule := pipeline.RiskRule{Area: r.Area, Paths: r.Paths}
		for _, p := range r.Patterns {
			re, err := regexp.Compile(p)
			if err != nil {
				return nil, core.Wrap(core.KindInvalid, "app.security", err)
			}
			rule.Lines = append(rule.Lines, re)
		}
		s.Rules = append(s.Rules, rule)
	}
	return s, nil
}

func securityPolicy(c config.Security) workflow.SecurityPolicy {
	return workflow.SecurityPolicy{Required: c.Required, BoundaryChecks: c.BoundaryChecks,
		MinSeverity: core.ReviewSeverity(c.MinSeverity)}
}

// securityWarnings tells the operator when a change could edit its own boundary checks.
func securityWarnings(pc config.Project) []string {
	if pc.Security.Provider == "" || len(pc.Policy.TrustedPaths) > 0 {
		return nil
	}
	return []string{fmt.Sprintf("project %s: policy.trusted_paths is empty, so a change can edit "+
		"the boundary checks its security review relies on", pc.ID)}
}

// doctorSecurity says what the account behind a project's security review may do. Not being able
// to run a required one is a problem.
func doctorSecurity(ctx context.Context, pr *pipeline.Project,
	out func(format string, args ...any)) error {
	if pr.Security == nil {
		return nil
	}
	all, err := pr.Security.Reviewer.Entitlements(ctx, pr.Implementer.Runtime)
	if err != nil {
		return fmt.Errorf("project %s: security review: %s", pr.ID, core.UserMessage(err))
	}
	usable := false
	for _, e := range all {
		ok := e.State == core.EntitlementAvailable && e.Unattended
		how := ""
		if e.State == core.EntitlementAvailable && !ok {
			how = ", not unattended"
		}
		if e.Reason != "" {
			how += ": " + e.Reason
		}
		out("security review %s: %s %s%s\n", pr.Security.Reviewer.Info().Name, e.Capability,
			e.State, how)
		usable = usable || (ok && e.Capability == pr.Security.Capability)
	}
	if !usable && pr.Security.Required {
		return fmt.Errorf("project %s: the required security review cannot run, so high-risk "+
			"changes will be blocked", pr.ID)
	}
	return nil
}
