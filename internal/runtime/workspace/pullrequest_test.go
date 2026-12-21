package workspace_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime"
	"github.com/ungarscool1/goblins/internal/runtime/workspace"
)

const theirs = "feature/theirs"

// author is the person who wrote a pull request, with a clone of their own.
type author struct {
	w     *world
	clone string
}

// theirPullRequest pushes a branch with one commit, and moves main on since.
func (w *world) theirPullRequest() (author, string) {
	w.t.Helper()
	a := author{w: w, clone: filepath.Join(w.t.TempDir(), "clone")}
	gitOut(w.t, filepath.Dir(a.clone), "clone", "-q", w.remote, a.clone)
	gitOut(w.t, a.clone, "checkout", "-q", "-b", theirs)
	head := a.push("a.txt", "theirs\n")
	gitOut(w.t, a.clone, "checkout", "-q", "main")
	a.commit("main.txt", "moved on\n")
	gitOut(w.t, a.clone, "push", "-q", "origin", "main")
	gitOut(w.t, a.clone, "checkout", "-q", theirs)
	return a, head
}

func (a author) commit(name, body string) string {
	a.w.t.Helper()
	if err := os.WriteFile(filepath.Join(a.clone, name), []byte(body), 0o600); err != nil {
		a.w.t.Fatal(err)
	}
	gitOut(a.w.t, a.clone, "add", "-A")
	gitOut(a.w.t, a.clone, "commit", "-qm", "edit "+name)
	return gitOut(a.w.t, a.clone, "rev-parse", "HEAD")
}

func (a author) push(name, body string) string {
	a.w.t.Helper()
	sha := a.commit(name, body)
	gitOut(a.w.t, a.clone, "push", "-q", "origin", theirs)
	return sha
}

func (w *world) theirBranch() string {
	return gitOut(w.t, w.remote, "rev-parse", "refs/heads/"+theirs)
}

// correct checks the head out and commits a correction on it.
func (w *world) correct(head string) workspace.ForeignPush {
	w.t.Helper()
	got := w.run(workspace.ForeignPrepareSpec("prep", "img", "ws", nil, w.access,
		workspace.ReviewTarget{BaseBranch: "main", HeadBranch: theirs, SHA: head}, "goblins/t1"))
	if !got.Prepared || got.HeadSHA != head || got.BaseSHA != w.base {
		w.t.Fatalf("prepare = %+v, want the merge base %s", got, w.base)
	}
	file := filepath.Join(w.rt.VolumePath("ws"), "repo", "fix.txt")
	if err := os.WriteFile(file, []byte("fixed\n"), 0o600); err != nil {
		w.t.Fatal(err)
	}
	c := w.run(workspace.CommitSpec("commit", "img", "ws", nil, id, "goblins/t1", "fix: it"))
	if !c.Changed || c.ChangedFiles != 1 {
		w.t.Fatalf("commit = %+v, want only the correction counted", c)
	}
	return workspace.ForeignPush{WorkBranch: "goblins/t1", BaseBranch: "main", HeadBranch: theirs,
		Expected: head, SHA: c.HeadSHA}
}

// push runs the push step and returns how it failed, if it did.
func (w *world) push(f workspace.ForeignPush) error {
	w.t.Helper()
	spec, err := workspace.ForeignPushSpec("push", "img", "ws", nil, w.access, f)
	if err != nil {
		return err
	}
	w.n++
	spec.Name += "-" + string(rune('a'+w.n))
	res, err := runtime.RunToCompletion(ctx, w.rt, spec)
	if err != nil {
		w.t.Fatal(err)
	}
	if res.Status.Phase == core.WorkloadSucceeded {
		return nil
	}
	return workspace.ClassifyForeignPush(res.Stderr)
}

func TestCorrectionLandsOnTheirBranchOnly(t *testing.T) {
	w := setup(t)
	_, head := w.theirPullRequest()
	main := gitOut(t, w.remote, "rev-parse", "refs/heads/main")
	f := w.correct(head)
	for range 2 { // the second is a retry whose first attempt's outcome was lost
		if err := w.push(f); err != nil {
			t.Fatal(err)
		}
	}
	if w.theirBranch() != f.SHA || gitOut(t, w.remote, "rev-parse", f.SHA+"^") != head {
		t.Fatal("not one commit on top of their head")
	}
	if got := gitOut(t, w.remote, "branch", "--format=%(refname:short)"); got != theirs+"\nmain" {
		t.Fatalf("branches = %q", got)
	}
	if gitOut(t, w.remote, "rev-parse", "refs/heads/main") != main {
		t.Fatal("main moved")
	}
}

func TestMovedHeadIsNeverOverwritten(t *testing.T) {
	for name, move := range map[string]func(author) string{
		"a new commit": func(a author) string { return a.push("b.txt", "more\n") },
		"rewound": func(a author) string {
			// A push would be a fast-forward here, and bring back what they took out.
			gitOut(a.w.t, a.clone, "reset", "-q", "--hard", "HEAD^")
			gitOut(a.w.t, a.clone, "push", "-qf", "origin", theirs)
			return gitOut(a.w.t, a.clone, "rev-parse", "HEAD")
		},
		"rewritten": func(a author) string {
			gitOut(a.w.t, a.clone, "commit", "-q", "--amend", "-m", "reworded")
			gitOut(a.w.t, a.clone, "push", "-qf", "origin", theirs)
			return gitOut(a.w.t, a.clone, "rev-parse", "HEAD")
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := setup(t)
			a, head := w.theirPullRequest()
			f := w.correct(head)
			moved := move(a)
			if err := w.push(f); !core.IsKind(err, core.KindConflict) ||
				!strings.Contains(err.Error(), "moved") {
				t.Fatalf("err = %v", err)
			}
			if got := w.theirBranch(); got != moved {
				t.Fatalf("their branch is at %s, they left it at %s", got, moved)
			}
		})
	}
	t.Run("deleted", func(t *testing.T) {
		w := setup(t)
		a, head := w.theirPullRequest()
		f := w.correct(head)
		gitOut(t, a.clone, "push", "-q", "origin", ":"+theirs)
		if err := w.push(f); !core.IsKind(err, core.KindConflict) {
			t.Fatalf("err = %v", err)
		}
		if got := gitOut(t, w.remote, "branch", "--format=%(refname:short)"); got != "main" {
			t.Fatalf("the branch came back: %q", got)
		}
	})
}

func TestPushTargetsThatAreNobodysPullRequest(t *testing.T) {
	w := setup(t)
	good := workspace.ForeignPush{WorkBranch: "goblins/t1", BaseBranch: "main", HeadBranch: theirs,
		Expected: w.base, SHA: w.base}
	for name, change := range map[string]func(*workspace.ForeignPush){
		"the base branch": func(f *workspace.ForeignPush) { f.HeadBranch = "main" },
		"goblins' own":    func(f *workspace.ForeignPush) { f.HeadBranch = "goblins/t2" },
		"an option":       func(f *workspace.ForeignPush) { f.HeadBranch = "--force" },
		"a refspec":       func(f *workspace.ForeignPush) { f.HeadBranch = "a:refs/heads/main" },
		"a forced one":    func(f *workspace.ForeignPush) { f.HeadBranch = "+x" },
		"no expectation":  func(f *workspace.ForeignPush) { f.Expected = "" },
		"no commit":       func(f *workspace.ForeignPush) { f.SHA = "HEAD" },
	} {
		f := good
		change(&f)
		if _, err := workspace.ForeignPushSpec("n", "i", "v", nil, w.access, f); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	spec, err := workspace.ForeignPushSpec("n", "i", "v", nil, w.access, good)
	if err != nil {
		t.Fatal(err)
	}
	if script := strings.Join(spec.Command, "\n"); strings.Contains(script, "--force") ||
		strings.Contains(script, "push -f") || strings.Contains(script, `"+$`) {
		t.Fatalf("the push can force:\n%s", script)
	}
}

func TestForgedCorrectionIsRefused(t *testing.T) {
	w := setup(t)
	_, head := w.theirPullRequest()
	f := w.correct(head)
	// A bundle whose commit is not on top of the expected head.
	repo := filepath.Join(w.rt.VolumePath("ws"), "repo")
	gitOut(t, repo, "checkout", "-q", "--orphan", "x")
	gitOut(t, repo, "commit", "-qm", "unrelated")
	gitOut(t, repo, "branch", "-qf", "goblins/t1", "HEAD")
	f.SHA = gitOut(t, repo, "rev-parse", "HEAD")
	gitOut(t, repo, "bundle", "create", "-q",
		filepath.Join(w.rt.VolumePath("ws"), "out", f.SHA+".bundle"), "refs/heads/goblins/t1")
	if err := w.push(f); err == nil {
		t.Fatal("pushed a commit that drops their work")
	}
	if w.theirBranch() != head {
		t.Fatal("their branch moved")
	}
}
