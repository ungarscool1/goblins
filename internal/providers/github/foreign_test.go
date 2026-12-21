package github_test

import (
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// Where a head lives decides whether anything may ever be pushed to it, so it has to be right
// both when asked and when told.
func TestHeadRepository(t *testing.T) {
	mine := map[string]any{"id": 1, "full_name": repo}
	for name, tc := range map[string]struct {
		head any
		base any
		want string
		same bool
	}{
		"a branch":                 {mine, mine, repo, true},
		"a renamed repository":     {map[string]any{"id": 1, "full_name": "acme/new"}, map[string]any{"id": 1, "full_name": "acme/new"}, repo, true},
		"a fork":                   {map[string]any{"id": 2, "full_name": "mallory/app"}, mine, "mallory/app", false},
		"a deleted fork":           {nil, mine, "", false},
		"a payload that says less": {map[string]any{"full_name": "mallory/app"}, map[string]any{}, "mallory/app", false},
	} {
		t.Run(name, func(t *testing.T) {
			evs, err := newSource(nil).HandleWebhook(ctx, delivery(t, "pull_request", map[string]any{
				"action": "opened", "repository": repoField(repo),
				"installation": map[string]any{"id": 77},
				"sender":       map[string]any{"login": "alice", "type": "User"},
				"pull_request": map[string]any{"number": 9, "title": "P", "state": "open",
					"user": map[string]any{"login": "alice", "type": "User"},
					"head": map[string]any{"ref": "feat", "sha": "abc", "repo": tc.head},
					"base": map[string]any{"ref": "main", "repo": tc.base}}}))
			if err != nil || len(evs) != 1 {
				t.Fatalf("events = %+v, %v", evs, err)
			}
			if pr := evs[0].PullRequest; pr.HeadRepo != tc.want || pr.SameRepo() != tc.same {
				t.Fatalf("head repo = %q, same = %v", pr.HeadRepo, pr.SameRepo())
			}
		})
	}
}

// A comment on a pull request arrives as one on an issue. It must not be taken for one there.
func TestPullRequestCommentsAreAboutThePullRequest(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p := issuePayload("created", map[string]any{"comment": map[string]any{"id": 3,
		"body": "@goblins-app review", "user": map[string]any{"login": "alice", "type": "User"},
		"created_at": now, "updated_at": now}})
	p["issue"].(map[string]any)["pull_request"] = map[string]any{"url": "x"}
	evs, err := newSource(nil).HandleWebhook(ctx, delivery(t, "issue_comment", p))
	if err != nil || len(evs) != 1 {
		t.Fatalf("events = %+v, %v", evs, err)
	}
	ev := evs[0]
	if ev.Subject.Kind != core.SubjectPullRequest || ev.Type != core.EventCommentCreated ||
		ev.Actor.Login != ev.Comment.Author.Login || ev.Comment.ID != "3" {
		t.Fatalf("event = %+v", ev)
	}
}
