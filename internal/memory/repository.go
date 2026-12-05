package memory

import (
	"context"
	"path"
	"slices"
	"strings"
	"sync"

	"github.com/ungarscool1/goblins/internal/core"
)

// Bounds on what one search of a repository reads.
const (
	maxRepoFiles      = 500
	maxRepoFileBytes  = 256 << 10
	maxRepoFetches    = 100
	maxRepoCacheBytes = 16 << 20
)

// DefaultRepositoryDocs is what a repository source reads when its project names nothing.
var DefaultRepositoryDocs = []string{"README.md", "docs/**/*.md"}

// Repository is a project's own documentation, read through its SCM at the commit the task
// works from. Files are fetched once by content: a later run reads only what changed. A
// document's revision is its content's ID, so a memory citing it is flagged only when that
// document changed, not whenever the branch moved.
type Repository struct {
	Reader core.RepositoryReader
	Repo   core.RepoRef
	Ref    string
	// Resolve finds the commit when Ref is empty. Its error is the source's, which a source
	// not required skips with a warning.
	Resolve func(context.Context) (string, error)
	Globs   []string
	Cache   *BlobCache
}

// Info implements core.Provider.
func (r Repository) Info() core.ProviderInfo {
	return core.ProviderInfo{Kind: core.ProviderKnowledge, Type: "repository", Name: "repo",
		ContractVersion: core.ContractVersion}
}

// Search implements core.KnowledgeSource.
func (r Repository) Search(ctx context.Context, q core.KnowledgeQuery) ([]core.KnowledgeDoc,
	error) {
	ref := r.Ref
	if ref == "" && r.Resolve != nil {
		sha, err := r.Resolve(ctx)
		if err != nil {
			return nil, err
		}
		ref = sha
	}
	tree, err := r.Reader.Tree(ctx, r.Repo, ref)
	if err != nil {
		return nil, err
	}
	globs := r.Globs
	if len(globs) == 0 {
		globs = DefaultRepositoryDocs
	}
	type scored struct {
		doc   core.KnowledgeDoc
		score int
	}
	var found []scored
	seen, fetched := 0, 0
	for _, f := range tree.Files {
		if !MatchGlob(globs, f.Path) || f.Size > maxRepoFileBytes {
			continue
		}
		if seen++; seen > maxRepoFiles {
			break
		}
		body, ok := r.Cache.get(f.ID)
		if !ok {
			if fetched++; fetched > maxRepoFetches {
				continue // the rest is read by later runs, from the cache
			}
			raw, err := r.Reader.Blob(ctx, r.Repo, f.ID)
			if err != nil {
				return nil, err
			}
			body = strings.ToValidUTF8(string(raw), "")
			r.Cache.put(f.ID, body)
		}
		title := TitleOf(f.Path, body)
		if s := Score(title, body, q.Terms); s > 0 {
			found = append(found, scored{core.KnowledgeDoc{ID: f.Path, Title: title, Body: body,
				Revision: f.ID[:min(len(f.ID), 12)]}, s})
		}
	}
	slices.SortStableFunc(found, func(a, b scored) int { return b.score - a.score })
	out := make([]core.KnowledgeDoc, 0, min(len(found), max(q.Limit, 1)))
	for _, s := range found[:min(len(found), max(q.Limit, 1))] {
		out = append(out, s.doc)
	}
	return out, nil
}

// MatchGlob says whether a slash-separated path matches one of the patterns. Each part of a
// pattern matches one part of the path, as path.Match does, except **, which matches any
// number of folders, none included: docs/**/adr/*.md matches docs/adr/a.md and docs/x/adr/a.md.
func MatchGlob(globs []string, p string) bool {
	parts := strings.Split(p, "/")
	for _, g := range globs {
		if matchParts(strings.Split(g, "/"), parts) {
			return true
		}
	}
	return false
}

func matchParts(pattern, parts []string) bool {
	for len(pattern) > 0 {
		if pattern[0] == "**" {
			for i := range len(parts) + 1 {
				if matchParts(pattern[1:], parts[i:]) {
					return true
				}
			}
			return false
		}
		if len(parts) == 0 {
			return false
		}
		if m, _ := path.Match(pattern[0], parts[0]); !m {
			return false
		}
		pattern, parts = pattern[1:], parts[1:]
	}
	return len(parts) == 0
}

// TitleOf is a document's first heading, or its file name.
func TitleOf(p, body string) string {
	for _, l := range strings.SplitN(body, "\n", 40) {
		if t, ok := strings.CutPrefix(strings.TrimSpace(l), "# "); ok {
			return strings.TrimSpace(t)
		}
	}
	return strings.TrimSuffix(path.Base(p), path.Ext(p))
}

// BlobCache keeps file contents by their ID, which names the content, so an entry never goes
// stale. It is bounded, and forgets the oldest entries first.
type BlobCache struct {
	mu    sync.Mutex
	items map[string]string
	order []string
	size  int
}

func (c *BlobCache) get(id string) (string, bool) {
	if c == nil {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.items[id]
	return v, ok
}

func (c *BlobCache) put(id, body string) {
	if c == nil || len(body) > maxRepoCacheBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]string{}
	}
	if _, ok := c.items[id]; ok {
		return
	}
	for c.size+len(body) > maxRepoCacheBytes && len(c.order) > 0 {
		old := c.order[0]
		c.order = c.order[1:]
		c.size -= len(c.items[old])
		delete(c.items, old)
	}
	c.items[id] = body
	c.order = append(c.order, id)
	c.size += len(body)
}
