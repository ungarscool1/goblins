package workspace

import (
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

// headMoved is what the push step prints when the branch is not where the work started.
const headMoved = "goblins: the head of the pull request moved"

// ForeignPrepareSpec checks out the exact head of somebody else's pull request on a local work
// branch, to correct it. Like Prepare, it holds a read token, wipes the directory first, and
// executes nothing from the repository. The base commit it reports is where the pull request
// left its base branch, so trusted files never come from the pull request itself.
func ForeignPrepareSpec(name, image, volume string, labels map[string]string,
	access core.GitAccess, t ReviewTarget, branch string) (core.WorkloadSpec, error) {
	if err := t.valid(); err != nil {
		return core.WorkloadSpec{}, err
	}
	if err := validBranch(branch); err != nil {
		return core.WorkloadSpec{}, err
	}
	script := preamble + askpass + `
cd /workspace
find . -mindepth 1 -maxdepth 1 -exec rm -rf {} +
mkdir repo out
cd repo
git init -q
` + git + ` config core.symlinks false
` + git + ` fetch -q --no-tags "$GOBLINS_REMOTE" "refs/heads/$GOBLINS_BASE_BRANCH"
base=$(` + git + ` rev-parse FETCH_HEAD)
` + git + ` fetch -q --no-tags "$GOBLINS_REMOTE" "refs/heads/$GOBLINS_HEAD_BRANCH"
` + git + ` checkout -q -b "$GOBLINS_BRANCH" "$GOBLINS_SHA"
base=$(` + git + ` merge-base "$base" "$GOBLINS_SHA")
printf '%s' "$GOBLINS_SHA" > /workspace/.goblins-from
printf '%s' "$base" > /workspace/.goblins-base
result "{\"prepared\":true,\"base_sha\":\"$base\",\"head_sha\":\"$GOBLINS_SHA\"}"
`
	s := base(name, image, volume, labels, core.NetworkEgress, script, false)
	s.Env["GOBLINS_REMOTE"] = access.RemoteURL
	s.Env["GOBLINS_BASE_BRANCH"] = t.BaseBranch
	s.Env["GOBLINS_HEAD_BRANCH"] = t.HeadBranch
	s.Env["GOBLINS_SHA"] = t.SHA
	s.Env["GOBLINS_BRANCH"] = branch
	s.Env["GIT_USERNAME"] = access.Username
	s.Secrets = map[string]core.Secret{"GIT_PASSWORD": access.Password}
	s.Trust = core.TrustCredentialed
	return s, nil
}

// ForeignPush is one correction to push to somebody else's pull request.
type ForeignPush struct {
	WorkBranch string // the local branch the bundle holds
	BaseBranch string // what the pull request merges into, which is never pushed to
	HeadBranch string // the pull request's own branch
	Expected   string // the head the correction was made on
	SHA        string // the validated commit
}

func (f ForeignPush) valid() error {
	for _, b := range []string{f.WorkBranch, f.HeadBranch} {
		if err := validBranch(b); err != nil {
			return err
		}
	}
	if !shaRE.MatchString(f.SHA) || !shaRE.MatchString(f.Expected) {
		return core.Errorf(core.KindInvalid, "workspace.push", "invalid commit")
	}
	if f.HeadBranch == f.BaseBranch || strings.HasPrefix(f.HeadBranch, "goblins/") {
		return core.Errorf(core.KindForbidden, "workspace.push",
			"refusing to push to %s: it is not a branch of somebody else's work", f.HeadBranch)
	}
	return nil
}

// ForeignPushSpec pushes a verified commit to a pull request's own branch, from a fresh
// repository as Publish does. It asks the remote where the branch is right before pushing, and
// does nothing unless that is the commit the work started from. The push is a plain one, so
// anything that still gets in between makes Git refuse it rather than lose someone's commits.
// Finding the commit already there is success: an earlier attempt pushed it.
func ForeignPushSpec(name, image, volume string, labels map[string]string, access core.GitAccess,
	f ForeignPush) (core.WorkloadSpec, error) {
	if err := f.valid(); err != nil {
		return core.WorkloadSpec{}, err
	}
	script := preamble + askpass + `
mkdir "$tmp/clean"
cd "$tmp/clean"
git init -q
# As in Publish, the bundle is untrusted data, parsed before the token is in scope.
env -u GIT_PASSWORD -u GIT_USERNAME git -c transfer.fsckObjects=true fetch -q --no-tags "/workspace/out/$GOBLINS_SHA.bundle" "refs/heads/$GOBLINS_BRANCH"
got=$(git rev-parse FETCH_HEAD)
if [ "$got" != "$GOBLINS_SHA" ] || ! git merge-base --is-ancestor "$GOBLINS_EXPECTED" "$got"; then
  echo "bundle does not contain the expected commit" >&2
  exit 4
fi
current=$(git ls-remote "$GOBLINS_REMOTE" "refs/heads/$GOBLINS_HEAD_BRANCH" | cut -f1)
if [ "$current" != "$GOBLINS_SHA" ]; then
  if [ "$current" != "$GOBLINS_EXPECTED" ]; then
    echo "` + headMoved + `" >&2
    exit 5
  fi
  git -c core.hooksPath=/dev/null push -q "$GOBLINS_REMOTE" "$GOBLINS_SHA:refs/heads/$GOBLINS_HEAD_BRANCH"
fi
result "{\"head_sha\":\"$GOBLINS_SHA\"}"
`
	s := base(name, image, volume, labels, core.NetworkEgress, script, true)
	s.Env["GOBLINS_REMOTE"] = access.RemoteURL
	s.Env["GOBLINS_SHA"] = f.SHA
	s.Env["GOBLINS_EXPECTED"] = f.Expected
	s.Env["GOBLINS_BRANCH"] = f.WorkBranch
	s.Env["GOBLINS_HEAD_BRANCH"] = f.HeadBranch
	s.Env["GIT_USERNAME"] = access.Username
	s.Secrets = map[string]core.Secret{"GIT_PASSWORD": access.Password}
	s.Trust = core.TrustCredentialed
	return s, nil
}

// ClassifyForeignPush is ClassifyPush, plus the head having moved.
func ClassifyForeignPush(stderr string) error {
	if strings.Contains(stderr, headMoved) {
		return core.Errorf(core.KindConflict, "workspace.push",
			"the head of the pull request moved just before pushing, so nothing was pushed")
	}
	return ClassifyPush(stderr)
}
