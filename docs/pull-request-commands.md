# Commands on other people's pull requests

Goblins can be asked for help on a pull request somebody else wrote, by a comment on it:

| Comment                                    | What happens                                          |
| ------------------------------------------ | ----------------------------------------------------- |
| `@<handle> review`                         | Reviews the pull request's current head and posts the review. Changes nothing |
| `@<handle> fix`, `@<handle> fix the review findings` | Corrects accepted review findings, runs the project's checks, and pushes to the pull request's own branch |

Both are off by default. This is the first part of
[#81](https://github.com/ungarscool1/goblins/issues/81); see [what is missing](#not-there-yet).

## Turning it on

```yaml
projects:
  - id: app
    validation: checks               # required by fix
    policy:
      pull_request_commands:
        handle: my-goblins-app       # the App's name in mentions, without [bot]
        review: true
        fix: false                   # writing has a gate of its own
        min_review_permission: write # the default, and the least allowed
        min_fix_permission: write
```

`review_pull_requests: true` is something else: it reviews every pull request a person with access
opens. It allows no command, and never writing. The SCM must be able to say what access people have,
as GitHub can; otherwise Goblins refuses to start with these commands on.

## Who can command, and how

- **The command is the whole comment**, addressed to the configured handle. Capitals and a final `.`
  or `!` do not matter. Anything else does nothing: a mention in a sentence, a quote, a code block, an
  extra line. An instruction Goblins would not follow, such as "fix, but not `a.go`", is therefore
  never half followed.
- **Only new comments in the pull request's conversation count**, not edits, reviews or remarks on a
  line. With polling only, a comment edited before it was read counts as an edit.
- **Only people with access**, as the SCM reports it when the comment is processed. Bots,
  `bot_logins`, and the operator channel (`goblins comment`, the console) cannot command. For `fix`,
  access is checked again before each agent run and before the push.
- **Refused comments get no answer**, so that a stranger cannot make Goblins post. The reason is in
  the debug log.

On a pull request Goblins opened itself, these commands do nothing: it follows that one already.

## Review

The command is pinned to the head at the moment Goblins looks. The review is the usual one, published
as a comment and never as an approval. The same commit is reviewed once, whoever asks and however
often; asking again says so. A pull request from a fork can be reviewed too.

## Fix

1. Goblins looks at the pull request, and pins its head.
2. It collects findings on that head: threads and change requests by people with access and by
   `trusted_review_bots`, and Goblins' own review. General conversation does not count.
3. They are judged as on Goblins' own pull requests ([review conversations](workflow.md#review-conversations)),
   with what the pull request already changes as the scope, since there is no approved design. A
   finding that asks for more is declined in its thread. `skip_review_triage` takes every open finding
   at or above `review_min_severity` instead.
4. The implementer corrects the accepted ones, starting from a fresh checkout of the pinned head.
5. The project's checks run on the commit, with the usual rounds if they fail. An untested commit is
   never pushed, whatever `allow_unvalidated_draft_pr` says, and nothing is deployed to an environment.
6. The commit is pushed on top of the pinned head. Goblins replies in the threads, says on the pull
   request what it pushed and who asked, and reviews the new head once.

One command makes at most one push. What the new review finds is for the author, or another `fix`.
Goblins never resolves a thread, approves or merges.

**When nothing is pushed.** Goblins blocks, and explains why on the pull request, when:

- the head moved since it was pinned. This is checked before each step, and last by asking the Git
  remote right before pushing. The push is a plain one, so Git itself refuses to drop commits. Asking
  again, or `/goblins resume`, starts over from the new head;
- the branch is in a fork, or in a repository that is gone. Goblins **never** pushes to forks;
- the branch is the base branch, a `goblins/` branch, or known to be protected. If the App may not read
  branch protection, that last check cannot help, and the forge's own refusal is what remains;
- whoever asked has lost the access it takes, or the gate was closed;
- the checks still fail after `max_implement_loops` rounds.

If findings wait for an answer, or none is accepted, it says so and stops there. An answer alone does
not make it go on: comment `fix` again.

## More than one command

There is one piece of work at a time per pull request. A command that arrives during another waits,
and waiting ones are merged into one: a `fix` ends with a review, so it stands for both. A delivery
that comes twice, a poll that sees the same comment, and a restart repeat nothing. A new command also
takes up a task that is blocked, failed, cancelled or completed, dropping what was unfinished. For a
blocked one that takes `min_approve_permission`, like `/goblins resume`.

`/goblins pause`, `resume`, `cancel` and `retry` work as on any task.
`goblins audit --task ID` shows the command being worked on, who gave it and on which commit.

## Not there yet

- `implement <request>`, with a design to approve first.
- Help for forks beyond a review, such as proposing the correction as a patch.
- A `help` command, and one status comment instead of separate ones.
- Branch names with characters other than letters, digits, `.`, `_`, `/` and `-` are refused.
- This has been tested with real Git and a fake GitHub, not on GitHub itself.
