# ADR 0015: Optional security review, only where the account allows it

**Status:** proposed. Goblins' side is implemented and tested with a fake provider. **No real
provider can run a security review yet**, for the reasons below.

**Context.** #23 asks for a security review of high-risk changes with Codex Security or Daybreak,
without ever assuming that an account may use them. We read OpenAI's documentation and ran nothing:
no review, no scan, no login.

## What exists

Read on 2026-12-23. The `learn.chatgpt.com` pages show no date, and the help centre only a relative
one.

| Capability | How it starts | Unattended? | Needs |
| --- | --- | --- | --- |
| **Standard Codex review** | `@codex review` on GitHub, or `codex review` and `codex exec` ([1], [2]) | Yes, `codex exec` | A ChatGPT plan or an API key |
| **Codex Security**, CLI and SDK | `codex-security scan` from `@openai/codex-security` ([3], [4]) | Yes: `--headless`, `--json`, a CI guide | "Codex Security access". CI uses an API key ([5]) |
| **Codex Security**, on GitHub | `@codex security review`, a research preview ([6]) | Unknown for a comment by another App | Enterprise, Business, Edu or Pro. Not Plus |
| **Daybreak**, one person | `codex exec -c daybreak=true`, or `--cyber-access-program` on a scan ([7], [4]) | **No**: a physical security key "for each session" ([8]) | Identity check, a paid plan. "Doesn't include API access or access through API-key sign-in" ([12]) |
| **Daybreak**, an organization | The same, or the API ([8], [9]) | Yes, with a key of an approved project | Business verification and an approval |

How a missing capability shows:

- `codex-security login status --json` is offline and tells only whether, and how, one is signed in.
  `scan --dry-run` stays offline too ([13]). "Selecting a program does not grant access to that
  program" ([7]), and "a missing toggle alone doesn't tell you whether you have access" ([10]).
- **Unknown**: a way to check access without starting a scan, and the error or exit code when access
  is missing or a security key is wanted. The documented exit codes are 0, 1 for findings over a
  threshold and 2 for any failure. We treat unknown as unavailable.
- Automatic program selection can warn and ask for Standard instead ([13]). An exit code of 0
  "doesn't mean every file was reviewed" ([4]).

So an official unattended interface **does exist** for Codex Security. We still do not run it:

1. **It is a credentialed workload that may execute things.** Scans "run with your local
   operating-system permissions", approvals are "reviewed automatically", and scan processes "can
   inherit your environment" ([4]). OpenAI says to scan only repositories and changes you trust
   ([5]). [ADR 0004](0004-agent-credential-boundary.md) forbids command execution next to a
   credential, and here the code read is untrusted.
2. **Access cannot be established first**, as #23 requires.
3. **It wants an API key for automation**, billed apart from the plan. That is an owner's decision,
   as in [ADR 0011](0011-claude-api-key-opt-in.md).
4. **We could not try it**, and an adapter nobody ran would be a guess about its behaviour.

## Decision

1. **A contract, `core.SecurityReviewer`.** It says what the account may use, then audits. It tells
   apart `standard-review`, `security-service` and `trusted-access`, and for each whether it is
   available *and* whether it may run unattended. Only both together count.
2. **One capability per project, and no fallback.** A project names the one it wants. If the report
   comes from another one, it is refused.
3. **`codex-security` only detects.** It reports each capability as unavailable or unknown, with the
   reason, and never starts a process. It takes no options, so nobody can give it a key by mistake.
4. **Risk is decided by Go rules** on the pinned diff: paths and every line shown, added, removed or
   around a change. A project can add rules, not remove any. Nothing is read from the pull request's
   title, labels or files as settings. A diff that is cut off, binary or unreadable is high risk, so
   hiding a change (with `.gitattributes`, for example) raises its risk.
5. **It adds to the independent review**, like an adviser. Its findings can start a correction
   round.
6. **Statuses**: `completed`, `not-needed`, `skipped` (optional and unavailable), `blocked`
   (required and unavailable) and `needs-person`. The last two stop the task before the independent
   review is paid for, until someone resumes it. They are not limit pauses, which retry on their own
   and would hold an account that has nothing to do with it.
7. **A report is untrusted.** It has Goblins' own schema, is bounded and is about this exact commit.
   Each finding is checked alone. One that cannot be used is counted, never ignored: like a
   sensitive finding, it needs a person.
8. **The gate needs two things for a sensitive finding**, `high` or above by default: every
   configured boundary check passed on this commit, and a person approved this commit on the SCM
   after the audit. Neither `min_human_approvals` nor an automatic merge rule can lift that. It
   stays required for the rest of the pull request, even if a later audit is clean, skipped or no
   longer configured: a model not repeating itself proves nothing.

## Choices for the owner

| Choice | Now | Recommendation |
| --- | --- | --- |
| Build a real Codex Security adapter? | No | **Not yet.** First have the model gateway ([ADR 0010](0010-opencode-credential-gateway.md)) serve OpenAI, so that a scan holds no key and reaches nothing else. Then a PR of its own, tried on a paid key you provide |
| Use a personal Daybreak approval? | Never | **Keep.** Its terms exclude API keys, and it wants your security key each session. Reviews you start by hand on GitHub still work |
| What signs off? | An approval of that commit on the SCM | **Keep.** It is bound to a commit and a person, and can be dismissed. A `/goblins` command would be more explicit, and one more thing to learn |
| Does the need for a sign-off outlive a clean audit? | Yes | **Keep**, unless it proves tiresome |
| Post the findings on the pull request? | Yes, like other reviews | **Keep for private repositories.** Do not turn it on for a public one: a finding is public before it is fixed |
| Which severity is sensitive? | `high` | **Keep**; `min_severity` changes it |
| Broad rules, so more audits than needed? | Yes | **Keep** until a real provider gives numbers |

**Alternatives.** *Run the scan in a sandbox with a ChatGPT login*: the login would sit next to code
that runs, and the documentation rules it out for public repositories ([11]). *Ask for the review
with a GitHub comment*: whether it answers another App is unknown, the full report stays in Codex, and
a pull request without a comment does not tell a clean review from one that never finished ([6]). *Let an agent reviewer play the security reviewer*: it would present a
standard review as something else. `stages.reviewers` already does this under its own name.

**Consequences.**

- With `codex-security` today, `required: true` blocks every high-risk change. That is what it means.
- Goblins does not control who merges. A person can still merge on the SCM against the gate, unless
  branch protection stops them.
- A boundary check is only as independent as its files. List them in `policy.trusted_paths`, or the
  change under review can edit them.
- The rules find words, not meaning. A high-risk change that uses none of them is missed, unless a
  project's own rules name it.

[1]: https://learn.chatgpt.com/docs/third-party/github
[2]: https://learn.chatgpt.com/docs/non-interactive-mode
[3]: https://github.com/openai/codex-security/tree/46232456574ceaf6d387cc1f3163dc8e731e4bdf
[4]: https://learn.chatgpt.com/docs/security/cli/reference
[5]: https://learn.chatgpt.com/docs/security/cli/ci
[6]: https://learn.chatgpt.com/docs/security/security-review
[7]: https://help.openai.com/en/articles/20001607
[8]: https://help.openai.com/en/articles/20001734
[9]: https://help.openai.com/en/articles/20001261
[10]: https://help.openai.com/en/articles/20001259
[11]: https://learn.chatgpt.com/docs/auth/ci-cd-auth
[12]: https://help.openai.com/en/articles/20001258
[13]: https://github.com/openai/codex-security/blob/46232456574ceaf6d387cc1f3163dc8e731e4bdf/sdk/typescript/docs/cli.md

Dates: [1], [2], [4], [5], [6] and [11] show none. [3] is a commit of 2026-12-23, after release
`npm-v0.16.0` of 2026-12-22, and [13] last changed on 2026-12-22. [7] says "Updated: 3 days ago",
[10] "2 days ago", and [8], [9] and [12] "yesterday".
