package core

import (
	"cmp"
	"path"
	"slices"
	"strings"
	"time"
)

// Dependency is a task another one starts after, as an authorized person declared it.
type Dependency struct {
	TaskID string `json:"task_id"`
	// Ref is how people name it: a ticket, after its project's ID when that is another one.
	Ref string    `json:"ref"`
	By  string    `json:"by"`
	At  time.Time `json:"at"`
}

// WaitGraph maps a task to the tasks it waits for.
type WaitGraph map[string][]string

// Reaches reports whether from waits for to, directly or through others.
func (g WaitGraph) Reaches(from, to string) bool {
	seen := map[string]bool{}
	next := []string{from}
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if id == to {
			return true
		}
		if !seen[id] {
			seen[id] = true
			next = append(next, g[id]...)
		}
	}
	return false
}

// Behind returns, per task, how long the longest chain of tasks waiting for it is. The longest
// is the critical path: any delay there delays the end of everything.
func (g WaitGraph) Behind() map[string]int {
	waiting := map[string][]string{}
	for id, on := range g {
		for _, dep := range on {
			waiting[dep] = append(waiting[dep], id)
		}
	}
	out := map[string]int{}
	visiting := map[string]bool{}
	var depth func(string) int
	depth = func(id string) int {
		if n, done := out[id]; done || visiting[id] {
			return n
		}
		visiting[id] = true
		longest := 0
		for _, w := range waiting[id] {
			longest = max(longest, 1+depth(w))
		}
		delete(visiting, id)
		out[id] = longest
		return longest
	}
	for id := range waiting {
		depth(id)
	}
	return out
}

const (
	maxAreas = 200
	// WholeRepository is the area that overlaps with every other.
	WholeRepository = "."
)

// CleanAreas normalizes files and directories of a repository: a pattern stands for the
// directory it is in, and what is not a path inside the repository is dropped.
func CleanAreas(areas []string) []string {
	var out []string
	for _, a := range areas {
		a = strings.ToLower(strings.TrimSpace(a))
		if i := strings.IndexAny(a, "*?[{"); i >= 0 {
			a = a[:strings.LastIndex(a[:i], "/")+1]
			a = cmp.Or(a, WholeRepository)
		}
		if a == "" || strings.HasPrefix(a, "/") || strings.ContainsAny(a, "\n`") {
			continue
		}
		if a = path.Clean(a); a == ".." || strings.HasPrefix(a, "../") {
			continue
		}
		out = append(out, a)
	}
	slices.Sort(out)
	out = slices.Compact(out)
	if len(out) > maxAreas {
		return []string{WholeRepository}
	}
	return out
}

// SharedArea returns an area both lists cover, or nothing. A directory covers what is in it.
func SharedArea(a, b []string) string {
	for _, x := range a {
		for _, y := range b {
			switch {
			case x == y || y == WholeRepository || strings.HasPrefix(x, y+"/"):
				return x
			case x == WholeRepository || strings.HasPrefix(y, x+"/"):
				return y
			}
		}
	}
	return ""
}

// AreaClaim says that a task is changing areas of a repository, until it is finished.
type AreaClaim struct {
	TaskID     string
	Repository string
	Areas      []string
}

// ClaimRequest records a claim with the task that makes it. An exclusive one is refused when
// another task's claim overlaps. One that is not says what a task already changed. Without
// areas, it gives up the claim.
type ClaimRequest struct {
	Repository string
	Areas      []string
	Exclusive  bool
}
