# Security review

A project can have high-risk changes audited for security, on top of its independent review. It is
off by default, and Goblins works the same without it.

> **No real provider can run an audit yet.** `codex-security` reports what is known about Codex
> Security and Daybreak, and never starts either. With it, a high-risk change is reported as skipped,
> or blocked if you require the audit. [ADR 0015](adr/0015-security-review-provider.md) says why, and
> what would change that.

## Configuration

```yaml
reviews:
  audit: {type: codex-security}
projects:
  - id: app
    validation: checks
    security:
      provider: audit
      capability: security-service
      required: false
      boundary_checks: [authz-boundary]
      risk:
        - {area: billing, paths: ["internal/billing/**"], patterns: ["ChargeCustomer"]}
    policy:
      trusted_paths: [test/boundary]
```

| Key | Default | Meaning |
| --- | --- | --- |
| `provider` | none | An entry of `reviews`. Nothing is audited without it |
| `capability` | required | `security-service` (Codex Security) or `trusted-access` (Daybreak). Only this one is ever used |
| `required` | `false` | Block a high-risk change that cannot be audited, instead of skipping the audit |
| `boundary_checks` | required | Checks of the project's `validation` that must pass before a sensitive finding can be signed off |
| `min_severity` | `high` | From where a finding is sensitive: `critical`, `high`, `medium` or `low` |
| `risk` | none | Rules added to the built-in ones: an `area`, with `paths`, or `patterns` that are regular expressions |

It cannot be combined with `policy.stop_at_report`, which ends a task before the merge policy looks.
`goblins doctor` lists what the account may use, and fails if a required audit cannot run.

**A standard Codex review is not a security review.** To have one, list a `codex-cli` agent under
`stages.reviewers` ([codex.md](codex.md)).

## Which changes are high-risk

Go code decides, from the diff that Goblins read itself: authentication, authorization boundaries,
identity federation, instance metadata, remote execution, cryptography and network. It looks at file
names, old and new, and at every line the diff shows, removed ones included. The rules look for words,
so they match more than they need to, and miss what uses none of them: add your own for what matters
in your project.

A pull request cannot lower its own risk. Its title, text, labels and files are never settings, no
rule can be turned off, and what cannot be read counts as high-risk: a diff over 60 KiB, a binary
file, or one that `.gitattributes` hides.

## How it ends

| Status | When | Then |
| --- | --- | --- |
| `completed` | The audit gave a usable report | Findings are posted, and can start a correction round |
| `not-needed` | No high-risk area is touched | Nothing |
| `skipped` | It is optional and could not be done | The task goes on, and says why |
| `blocked` | It is required and could not be done | The task waits for `/goblins resume` |
| `needs-person` | Someone has to authenticate, with a security key for example | The task waits for `/goblins resume`, even if the audit is optional |

The status and its reason are on the pull request (except `not-needed`), in the status comment and in
the console. What the account may use is checked before each audit: a login, or an approval given to a
person, never counts as permission to run unattended. Another capability is never used instead.

**Goblins never answers a request to authenticate.** Do it yourself on the installation, then resume.
To go on without the audit, remove `security` from the project, restart, and resume.

## Sensitive findings

When an audit raises a finding at `min_severity` or above, whatever its confidence, the
[merge policy](workflow.md#merge-policy) also needs:

1. **Every boundary check** passed on this commit, and is not `optional`.
2. **A person approved this exact commit** on the pull request, after the audit. They need
   `min_approve_permission`, must be in `approvers` if there is a list, and cannot be the author.

A finding that could not be used needs the same, and so does an audit that did not cover the whole
change. No setting lowers this, and no `auto_merge` rule applies to such a pull request. A new commit
needs both again. So does a commit whose own audit finds nothing, or was skipped: a model not repeating
itself is no proof that the problem is gone.

List what the boundary checks run in `trusted_paths`, or the change can edit its own tests. Goblins
warns when that list is empty. The merge policy binds Goblins only: to stop people from merging against
it, protect the branch.

## What a provider returns

A provider implements `core.SecurityReviewer`: `Entitlements` says what the account may use, without
starting anything, and `Audit` reads one commit from a read-only checkout. The audit is defensive. It
contacts no live system and writes no working exploit. Its report is one JSON object:

```json
{
  "schema": "goblins.security-report/v1",
  "head_sha": "<the audited commit>",
  "complete": true,
  "findings": [{
    "title": "Any user can read any invoice",
    "severity": "critical | high | medium | low | info",
    "confidence": "high | medium | low",
    "path": "internal/billing/invoice.go",
    "line": 42,
    "impact": "…",
    "evidence": "…",
    "test": "Request another user's invoice, and expect 403"
  }]
}
```

The report is untrusted. It is refused whole if it is over 1 MiB, is not in this shape, is about another
commit or was made with another capability than the one asked for. Otherwise each finding is checked by
itself: one with a missing field, or a path outside the repository, is counted and left out, and the
others stay. At most 20 are kept, the most severe first. Text is cut to length, and loses markup,
mentions and anything shaped like a credential.

**Findings are posted on the pull request**, as other reviews are. On a public repository, that
publishes a weakness before it is fixed.
