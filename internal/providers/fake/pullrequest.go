package fake

import "github.com/ungarscool1/goblins/internal/core"

// AddPullRequest seeds a pull request a person opened, and its head branch.
func (w *World) AddPullRequest(pr core.PullRequest) core.PullRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	pr.Number, pr.Open = w.next(), true
	w.prs[pr.Repo.Slug+"#"+pr.Number] = &pr
	w.branches[pr.Repo.Slug+"@"+pr.Head] = pr.HeadSHA
	return pr
}
