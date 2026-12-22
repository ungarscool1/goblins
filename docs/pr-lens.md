# PR Lens adviser

The `pr-lens` review provider adds the deterministic analysis of
[PR Lens](https://github.com/ungarscool1/pr-lens) to a project's reviews: likely secrets on added
lines, and changed code whose callers are outside the change. It is optional, and Goblins neither
ships nor needs it.

> PR Lens has no command-line build yet. [ADR 0013](adr/0013-pr-lens-headless-review.md) describes the
> change it needs. Until its owner accepts one, there is no image to configure here.

**It calls no model and holds no login.** PR Lens' desktop app asks Claude for its review; this uses
only the parts that do not. The command runs with no network, no secrets and a read-only checkout.

## Configuration

```yaml
reviews:
  lens:
    type: pr-lens
    options:
      image: registry.example.com/pr-lens-review@sha256:…
projects:
  - id: app
    review: lens
    stages:
      reviewers:
        - {agent: claude, runtime: docker}
```

| Option | Default | Effect |
| --- | --- | --- |
| `image` | required | Holds the command and Git. Pin it by digest: reports are kept per image name |
| `command` | `[pr-lens-review]` | What to run, such as `[node, /app/pr-lens-review.cjs]`. The commits are added to it |
| `timeout` | `10m` | Longest one analysis may take |
| `max_findings` | 20 | How many findings to ask for, the highest ranked first, 50 at most |

## What it does to a review

- Its findings are added to the review of the first available `stages.reviewers`, which still runs. It is
  not an independent review: naming it alone is refused at startup, unless
  `policy.allow_skipped_review` is set, and the review is then reported as skipped.
- Findings are handled like any other: at or above `review_min_severity` and not of low confidence, they
  start a correction round. A secret in a known format does. Hints from the call graph have low
  confidence, so they are only published.
- If it fails, is not in the image, or prints a report that is malformed, too large or about another
  commit, the task's log says so and the review goes on without it.
- One pair of base and head commits is analyzed once. Reports are kept in `cache/pr-lens` of the
  data directory, the last 200 of them, and can be deleted at any time.

It maps TypeScript, JavaScript, Terraform and GitHub Actions. Changes in Go and Python are not mapped,
which the review says; for those, only the secret rule applies.
