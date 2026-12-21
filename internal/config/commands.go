package config

import (
	"regexp"

	"github.com/ungarscool1/goblins/internal/core"
)

// PullRequestCommands says what people may ask Goblins to do on a pull request somebody else
// wrote, by commenting on it. Everything is off by default, and each command has a gate of its
// own: reviewing never implies writing. See docs/pull-request-commands.md.
type PullRequestCommands struct {
	// Handle is the account commands are addressed to, such as the slug of the App.
	Handle string `yaml:"handle,omitempty"`
	Review bool   `yaml:"review,omitempty"`
	// Fix lets Goblins push corrections to the pull request's own branch.
	Fix bool `yaml:"fix,omitempty"`
	// The least access a person needs for each command. Write by default, and never less.
	MinReviewPermission string `yaml:"min_review_permission,omitempty"`
	MinFixPermission    string `yaml:"min_fix_permission,omitempty"`
}

var handleRE = regexp.MustCompile(`^@?[A-Za-z0-9]([A-Za-z0-9-]*[A-Za-z0-9])?$`)

func (c PullRequestCommands) validate(path string, p Project, add func(string, ...any)) {
	path += ".policy.pull_request_commands"
	if (c.Review || c.Fix) && c.Handle == "" {
		add("%s.handle: required, as commands are addressed to it", path)
	}
	if c.Handle != "" && !handleRE.MatchString(c.Handle) {
		add("%s.handle: invalid account name %q", path, c.Handle)
	}
	if c.Fix && p.Validation == "" {
		add("%s.fix: needs validation, as nothing untested is pushed to someone's branch", path)
	}
	for _, perm := range []struct{ field, value string }{
		{"min_review_permission", c.MinReviewPermission}, {"min_fix_permission", c.MinFixPermission},
	} {
		if perm.value != "" && core.ParsePermission(perm.value) < core.PermissionWrite {
			add("%s.%s: must be write or admin", path, perm.field)
		}
	}
}
