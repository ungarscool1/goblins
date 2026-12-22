package app

import (
	"strings"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/pipeline"
	"github.com/ungarscool1/goblins/internal/workflow"
)

// commandsFor maps what people may ask for on pull requests somebody else wrote. A permission
// left out is unknown, which the policy raises to write.
func commandsFor(c config.PullRequestCommands) workflow.PullRequestCommands {
	return workflow.PullRequestCommands{Handle: strings.TrimPrefix(c.Handle, "@"),
		Review: c.Review, Fix: c.Fix,
		ReviewPermission: core.ParsePermission(c.MinReviewPermission),
		FixPermission:    core.ParsePermission(c.MinFixPermission)}
}

// checkCommands refuses commands where nobody could be authorized to give them: on a pull
// request, only the SCM can say what access its accounts have.
func checkCommands(pr *pipeline.Project) error {
	if pr.Commands.Enabled() && pr.Reviewers == nil {
		return core.Errorf(core.KindInvalid, "app.commands", "project %s: pull_request_commands "+
			"needs an SCM that can say what access people have", pr.ID)
	}
	return nil
}
