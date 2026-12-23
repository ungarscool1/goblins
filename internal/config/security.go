package config

import (
	gopath "path"
	"regexp"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

// Security adds a security review to changes that Goblins' rules find high-risk. It is off
// without a provider, and never replaces the independent review. See docs/security-review.md.
type Security struct {
	// Provider names an entry of reviews that audits security.
	Provider string `yaml:"provider,omitempty"`
	// Capability is the only one that may be used: security-service or trusted-access.
	Capability string `yaml:"capability,omitempty"`
	// Required blocks a high-risk change that cannot be audited, instead of skipping the audit.
	Required bool `yaml:"required,omitempty"`
	// BoundaryChecks are the validation checks that have to pass, besides a person's sign-off,
	// before a change with a sensitive finding is ready.
	BoundaryChecks []string `yaml:"boundary_checks,omitempty"`
	// MinSeverity is from where a finding is sensitive. High by default.
	MinSeverity string `yaml:"min_severity,omitempty"`
	// Risk adds to the built-in rules, which cannot be removed.
	Risk []RiskRule `yaml:"risk,omitempty"`
}

// RiskRule says what else makes a change high-risk: a file, or a line its diff shows.
type RiskRule struct {
	Area     string   `yaml:"area"`
	Paths    []string `yaml:"paths,omitempty"`
	Patterns []string `yaml:"patterns,omitempty"`
}

var areaRE = regexp.MustCompile(`^[a-z][a-z0-9 -]{0,40}$`)

func (s Security) validate(path string, p Project, reviews ProviderSet, add func(string, ...any)) {
	path += ".security"
	if s.Provider == "" {
		if s.Capability != "" || s.Required || s.MinSeverity != "" || len(s.BoundaryChecks) > 0 ||
			len(s.Risk) > 0 {
			add("%s.provider: required when anything else is set", path)
		}
		return
	}
	if _, ok := reviews[s.Provider]; !ok {
		add("%s.provider: references undefined instance %q", path, s.Provider)
	}
	switch core.SecurityCapability(s.Capability) {
	case core.SecurityService, core.SecurityTrustedAccess:
	case core.SecurityStandardReview:
		add("%s.capability: a standard review is not a security review; use stages.reviewers", path)
	default:
		add("%s.capability: must be security-service or trusted-access", path)
	}
	switch core.ReviewSeverity(s.MinSeverity) {
	case "", core.ReviewCritical, core.ReviewHigh, core.ReviewMedium, core.ReviewLow:
	default:
		add("%s.min_severity: must be critical, high, medium or low", path)
	}
	if p.Validation == "" || len(s.BoundaryChecks) == 0 {
		add("%s.boundary_checks: name at least one check of the project's validation, as a "+
			"sensitive finding needs a test that does not depend on the reviewer", path)
	}
	if p.Policy.StopAtReport {
		add("%s: cannot be used with policy.stop_at_report, which ends a task before the merge "+
			"policy looks at its findings", path)
	}
	for i, r := range s.Risk {
		if why := r.problem(); why != "" {
			add("%s.risk[%d]: %s", path, i, why)
		}
	}
}

// problem reports a rule that could never match, as it would leave a change unaudited silently.
func (r RiskRule) problem() string {
	if !areaRE.MatchString(r.Area) {
		return "area must be a short lowercase name"
	}
	if len(r.Paths)+len(r.Patterns) == 0 {
		return "a rule needs paths or patterns"
	}
	for _, p := range r.Paths {
		if _, err := gopath.Match(strings.ReplaceAll(p, "**", "*"), "x"); err != nil || p == "" {
			return "invalid path pattern " + p
		}
	}
	for _, p := range r.Patterns {
		if _, err := regexp.Compile(p); err != nil || p == "" {
			return "invalid regular expression " + p
		}
	}
	return ""
}
