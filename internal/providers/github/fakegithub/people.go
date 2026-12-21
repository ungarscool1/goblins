package fakegithub

import (
	"fmt"
	"hash/crc32"
	"time"
)

// refRepo is the repository a head or base branch is in.
type refRepo struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

func ref(repo, branch, sha string) gitRef {
	return gitRef{Ref: branch, SHA: sha, Repo: &refRepo{
		ID: int64(crc32.ChecksumIEEE([]byte(repo))), FullName: repo}}
}

// OpenPullRequest opens a pull request as a person would. The head is in headRepo, which is
// repo itself or a fork; an empty one is a fork that was deleted.
func (s *Server) OpenPullRequest(repo string, author User, title, headRepo, head, sha,
	base string) PullRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.repo(repo)
	st.nextNum++
	baseSHA, _ := s.branch(repo, st, base)
	p := &PullRequest{Number: st.nextNum, ID: s.nextID(), Title: title, State: "open",
		User: author, Head: ref(headRepo, head, sha), Base: ref(repo, base, baseSHA),
		HTMLURL:   fmt.Sprintf("https://github.example/%s/pull/%d", repo, st.nextNum),
		UpdatedAt: s.Now().UTC().Truncate(time.Second)}
	if headRepo == "" {
		p.Head.Repo = nil
	}
	st.pulls[p.Number] = p
	return *p
}
