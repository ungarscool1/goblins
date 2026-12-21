# ADR 0013: PR Lens as an optional, deterministic adviser

**Status:** proposed. The Goblins side is implemented. The PR Lens side is a tested prototype that
its owner has yet to accept, so no released command prints this report today.

**Context.** [PR Lens](https://github.com/ungarscool1/pr-lens) is a desktop review tool with diff
parsing, line anchors, chunking, a cache by commit, secret redaction, ranking and an impact map.
#22 asks to reuse them for Goblins' reviews without depending on an Electron app or copying the
engine. We read its code at `18fd307`.

*What already works without Electron.* Nearly everything: only `src/main/index.ts` and
`src/main/ipc/register.ts` import `electron`, and services get what they need as arguments.
Its unit tests run in plain Node.

| Part | Without Electron | Note |
| --- | --- | --- |
| `main/diff/parse.ts`, `main/review/{chunker,plan,rank,validate,secrets}.ts` | Yes | Pure functions |
| `main/impact/{analysis,terraform,github-actions}.ts` | Yes | In-memory; TypeScript is bundled by the app's build |
| `main/impact/service.ts` | Yes | Its Git, cache and target are injected, but typed as the whole services |
| `main/impact/run-worker.ts` | No | Imports a worker the way `electron-vite` builds it; a command does not need it |
| `main/impact/lsp` (Go, Python) | Yes | Needs a language server and a checkout it may change |
| `main/git/git.ts` | Partly | Always fetches from GitHub with `gh` credentials |
| `main/review/{service,pipeline,claude}.ts` | Yes | Calls a model, see below |

*What calls a model.* The review itself does. PR Lens' findings are all written by Claude: one
`claude -p` run per chunk of the diff (at most 8), then one to merge them, each tried twice if its
output is malformed. Release summaries and the "Ask Claude" sessions use it too. It runs the user's
local Claude Code CLI with that CLI's own subscription login, or a `claude setup-token` token kept
by the desktop app, and never passes an API key. Reading a pull request uses the local `gh` login.
The impact map, redaction, chunk plan and ranking call no model and need no login.

So the deterministic part has data to reuse, but **no findings of its own** until something derives
them. That derivation belongs in PR Lens, next to the ranking it uses.

**Decision.**

1. **PR Lens gets a command; Goblins runs it.** There is no fork, shared package or merged
   repository. The contract between them is the JSON report below, so each keeps its own releases.
2. **The first version is deterministic only.** It reports likely secrets on added lines, and
   changed declarations with callers outside the change that no test calls, or that have many. A
   report from any other mode is refused.
3. **It advises, and is never the review.** Its provider advertises `review.advisory`: its findings
   are added to those of the independent reviewer, which still runs. A project whose only reviewer
   advises is refused at startup unless `policy.allow_skipped_review` is set, and its review is
   then still recorded as skipped. An adviser that fails is logged and changes nothing.
4. **It runs in a sandbox** ([ADR 0008](0008-runner-and-sandbox.md)): no login, no token, no
   network, a read-only root and a read-only checkout, started outside the checkout. The command
   reads Git objects with hooks, file system monitor, external diffs and text conversions off. It
   starts no MCP server, and runs nothing from the repository.
5. **A commit range is analyzed once.** Goblins keeps the last 200 reports in its data directory, by
   image, command, repository, base and head. A kept report is checked again like a new one.

### Command

```
pr-lens-review --repo <dir> --base <sha> --head <sha> --max-findings <1-50>
```

It compares `head` with where it left `base`, as a pull request does. The report is **the last line
of standard output**, as one JSON object on one line, since some runtimes merge the two streams.
Exit code 0 means usable, 1 failed with a report, 2 wrong arguments.

### Report, schema `pr-lens.review/v1`

```json
{
  "schema": "pr-lens.review/v1",
  "tool": {"name": "pr-lens", "version": "0.1.0", "ruleset": "deterministic.v1"},
  "mode": "deterministic",
  "base_sha": "<40 or 64 hex>",
  "head_sha": "<40 or 64 hex>",
  "status": "complete | partial | failed",
  "summary": "3 files changed. …",
  "files": [{"path": "src/config.ts", "risk": "high | medium | low | none", "reason": "secret-in-diff"}],
  "findings": [{
    "id": "det-FxhtTIi1tzM16QFR",
    "rule": "secret-in-diff",
    "rank": 1,
    "score": 3.24,
    "severity": "high | medium | low",
    "confidence": 0.9,
    "category": "security",
    "path": "src/config.ts",
    "anchor": {"side": "RIGHT | LEFT", "start_line": 2, "end_line": 2, "line_id": "F2-002"},
    "title": "…",
    "body": "…"
  }],
  "omitted_findings": 0,
  "errors": [{"code": "LANGUAGE_NOT_MAPPED", "message": "…"}]
}
```

- **Version.** Every field is required and no other is allowed. Any change is a new `schema` value,
  and a reader refuses one it does not know.
- **Commits.** Both are what the command resolved and read, not an echo of its arguments. They are
  `null` only when `status` is `failed`.
- **Anchors.** `RIGHT` lines are those of the head commit, `LEFT` lines those of the merge base.
  `line_id` is PR Lens' own anchor, stable for one diff. `id` hashes the path, rule and text of the
  line, so it survives a push that moves the line, and is unique in a report.
- **Ranking.** Findings are listed by `rank`, from 1 without gaps. `score` is severity times
  confidence times a weight per category. `files` is ordered by risk. `omitted_findings` counts
  what the cap cut.
- **Errors.** `partial` is usable, and `errors` says what is missing. `failed` has no findings, and
  `errors` says why. Codes are PR Lens' own, plus `LANGUAGE_NOT_MAPPED`.
- **Secrets.** Only the kind of a secret and its line are reported, never its text.

### What Goblins does with it

A report is untrusted, as the tool reads hostile files. Goblins refuses it whole, with no findings
used, if it is over 512 KiB, is not exactly this schema, has a path leading outside the repository,
is not in rank order, has more than 50 findings, or is about any other base or head. Text loses
control characters, mentions, links and markup, and is cut to length. Severities keep their names.
Confidence is `high` from 0.8, `medium` from 0.5 and `low` below, and a finding of low confidence
never starts a correction round. Those from the call graph have 0.4, as they show where to look and
not that anything is wrong. A `LEFT` finding keeps its file and names the removed line in its text.

**What PR Lens needs**, for its owner to decide:

- New: `src/headless/` (arguments, a reader of local Git objects, the derived findings, the report's
  schema, tests; about 560 lines) and `vite.headless.config.ts`, which bundles it into one file
  for Node with a `build:headless` script. Git has to be installed next to it.
- Changed: types only in `main/impact/service.ts`, narrowed to the methods it calls, and three
  `export` keywords in `main/git/git.ts`. No code the app runs changes; its tests and build pass.
- Then a way to get it: an image, or a release with the bundled file.

**Alternatives.**

- *Run PR Lens' model review too.* It would be a second way to a subscription login besides the
  agent adapters, outside their quota pauses, token budget and egress list, and
  [ADR 0004](0004-agent-credential-boundary.md) would make it a credentialed workload. Goblins'
  agent reviewers already do this job. If PR Lens' prompts prove better, it could print them for
  Goblins to run through an `AgentProvider`, as a `model` mode with an ADR of its own.
- *Port the analysis to Go.* That is the duplicate engine #22 rules out.
- *Drive the desktop app.* It needs a display, a login and a person.

**Consequences.**

- Goblins works the same without PR Lens: nothing refers to it unless a project names it.
- **Go and Python changes are not mapped yet**, and a report says so. PR Lens needs a language server
  for them and clears execute bits in a checkout of its own, which a read-only mount does not
  allow. For such a repository, Goblins' own included, only the secret rule applies today.
- Secret detection knows common formats only. It does not replace a secret scanner.
- The rules are new and have been tried on few repositories. Their thresholds are PR Lens' to tune,
  under a new `ruleset`.
