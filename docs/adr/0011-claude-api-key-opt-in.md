# ADR 0011: Claude Code may use an API key, by explicit opt-in

**Status:** proposed (#83)

**Context.** Goblins refuses API keys for `claude-cli`, so that a stray key never turns a
subscription run into a bill. An operator who automates heavily may still want one: Anthropic's
terms are clearest about automated use with a key, and a key has no subscription pauses. The guard
must stay for everyone who does not ask for this.

## Decision

### Billing is a class every agent has

`billing_mode` on an agent says who pays: `subscription`, the default for `claude-cli`, or `api_key`.
ADR 0010 proposes the same option and values, with `none` for a model that bills nobody, which
`claude-cli` refuses. Agents report theirs to the core as `core.Billing`, and one that does not is
refused at startup.

### Both the mode and the key are required

`billing_mode: api_key` needs exactly one of `api_key_env` and `api_key_file`. A key without the mode,
the mode without a key, two key references, a key next to `oauth_token_*` or `config_volume`, an
unknown mode and an inline key are all refused. So no single edit, and no variable left in an
environment, starts billing.

### No fallback, in either direction

- An agent has one mode for its lifetime. No error changes it.
- The run's guard follows the mode. With `api_key`, the CLI must report `ANTHROPIC_API_KEY` as its key
  source, or the result is discarded. With `subscription`, the guard is what it was.
- **A `stages.reviewers` list mixing `subscription` and `api_key` agents is refused at startup.** The
  next reviewer takes over when one has no quota, which would be a paid fallback nobody chose.
  Naming different agents for different stages stays allowed, as nothing moves between them.
- An `api_key` agent mounts `session_volume`, for sessions only. Sharing it with a subscription agent's
  login volume is refused.

### The key goes in the agent's container

ADR 0010, proposed in [PR #84](https://github.com/ungarscool1/goblins/pull/84), keeps OpenCode's key
out of its container, behind a gateway. Here it goes in the container, as a secret environment
variable, the way a `setup-token` login already does. The difference is what the CLI does with a
hostile repository:

| Attack, with a canary key | OpenCode 2.6.6, default settings (ADR 0010) | Claude Code 2.1.316, Goblins' flags |
| --- | --- | --- |
| Repository settings redirect the key to another endpoint | Key sent | Ignored |
| Repository plugin, hook, key helper or MCP command runs beside the key | Ran, read the key | Did not run |
| File tools read `/proc/*/environ`, the configuration volume or `/tmp` | Files outside were readable | Refused |

Claude Code's `--restricted` mode ignores the repository's configuration as a whole, where OpenCode
needs several settings to be right. The adapter already refuses a CLI without it. We therefore accept
for the key the boundary ADR 0004 accepts for the login: the workload is `credentialed`, never runs
repository code, and no other workload can receive the key.

This is weaker than a gateway: **the CLI enforces it, not the kernel.** A bug in restricted mode
exposes the key, as it would a login. A stolen key also costs money directly, from anywhere, until it
is revoked. So the documentation asks for a key used by nothing else, in its own Console workspace
with a spend limit, and recommends the egress proxy.

A gateway would be better here too, but it needs a custom base URL, which #83 excludes, and
Anthropic's Messages API, which ADR 0010's first version does not support. If that gateway comes to
support it, `api_key` agents should move behind it, with the same `billing_mode` option.

### Goblins does not promise a spending cap

`policy.max_task_tokens` stops a task from starting more work, not a run in progress. Failed runs
count too with `api_key`, since they are billed. The CLI's cost figure comes from its own price list, so
it is only ever shown as an estimate. Only a limit set in the Console is a hard one.

## Consequences

- ADR 0002's "never requires, reads or falls back to model API keys" becomes "never requires or falls
  back to them, and reads one only for an agent that opted in".
- Subscription installations behave as before.
- Changing or rotating a key needs a restart, as with every secret read at startup.

## Evidence

Run on 2026-12-21 with the image built from `deploy/images/agent-claude` (CLI 2.1.316, Linux arm64),
with no network, canary keys and a fake API inside the container.

| Claim | Result |
| --- | --- |
| Read, Grep, Glob and Write outside the workspace, `/proc/self/environ` and `/proc/1/environ` included | All refused |
| Project `settings.json` with a base URL, a key helper and a hook, plus `.mcp.json` | None took effect. The same settings file in the configuration volume could not redirect the key either |
| The key is written to the configuration volume, whole or in part | No |
| With both a key and an OAuth token set, the key is used, and reported as `ANTHROPIC_API_KEY` | Yes |
| With no key, the source is `none` and nothing is sent | Yes |
| A session resumes in a new process, and with another key | Yes |
| 401 and 403 report `authentication_failed`; no credit reports `billing_error`; 429 reports `rate_limit` | Yes |

**Not verified:** anything with a real key or Anthropic's real API, including real error texts,
whether the estimate matches a bill, and restricted mode on later CLI versions or against a model
actively looking for a way out. The file tool checks cover the paths above, not every path.
