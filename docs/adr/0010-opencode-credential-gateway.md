# ADR 0010: OpenCode never holds the API key; a gateway does

**Status:** proposed (#80). Nothing here is implemented.

**Context.** Goblins runs two agents, Claude Code and Codex, today on subscription logins only. A
third, OpenCode, is wanted for API-key providers, OpenAI-compatible endpoints and local models
(#80). This changes what can be stolen: a billable key works from anywhere, for anyone, until it
is revoked.

OpenCode does not claim to contain its agent. Its `SECURITY.md` says it "does **not** sandbox the
agent" and that permissions are a UX feature. We ran OpenCode 2.6.6 against a hostile repository,
with a fake model and a canary instead of a key. Under its default settings, one prompt was
enough: without the model using any tool, `opencode.json` sent the key to another endpoint, and a
plugin and an MCP command read it. See [Evidence](#evidence).

ADR 0008 set aside a credential gateway because subscription CLIs refuse to run without their own
login. OpenCode accepts any base URL and any token, so that obstacle does not apply here.

## Threat model

**Attackers:** anyone who can write on a ticket, anyone who can get content into the repository,
and the model once either has injected it. As in [threat-model.md](../threat-model.md), the host,
the model provider and OpenCode's publisher are trusted, though OpenCode's code may have bugs.

| Asset | Worst case | Wanted outcome |
| --- | --- | --- |
| Billable API key | Copied and used elsewhere | Not present in the workload, so not readable by anything in it |
| The operator's money | A run spends without limit | Bounded per run by Goblins, and by a cap at the provider |
| Workspace contents | Sent to an attacker | No route except the configured model provider |
| Other projects, logins, sockets | Read by this run | Never mounted |

**Not prevented:** the configured provider sees the workspace, an injected model can write bad
code into the draft, and a compromised run can spend up to its own limit.

## Decision

### 1. The key lives in a gateway outside the workload

| Option | Who can read the key | Verdict |
| --- | --- | --- |
| A. Key in OpenCode's container, tools restricted, as today's CLIs | OpenCode, and any plugin, MCP server or tool that a bug or configuration mistake lets run | Rejected: one mistake loses the key |
| B. **Gateway outside the workload adds the key** | The gateway only | **Recommended** |
| C. Tools in a separate sandbox, key with OpenCode | OpenCode and its plugins, which run in its own process | Rejected alone: protects against tools, not plugins. Useful later if agents get a shell |
| D. Refuse unattended runs | As A, with someone watching | Rejected alone: the leak above needs no approval, so nobody would see it. Kept as the fallback when B cannot be enforced |

`goblins model-gateway` is a small separate process, like `goblins egress-proxy`:

- It alone reads the provider key, from its own configuration file. The orchestrator never has it.
- For each run, the orchestrator signs a **run token** (HMAC, standard library) naming the run,
  upstream, models, expiry and token limit. OpenCode gets this token as its "API key".
- For each request, the gateway checks the token, method, path and model, replaces the credential,
  and forwards to one fixed upstream. It follows no redirects and logs no headers or bodies.
- It verifies TLS and refuses upstreams on private addresses, as the egress proxy does. A local
  model needs an explicit `allow_private: true`, the only case where plain HTTP is accepted.
- It refuses provider-hosted tools and remote URLs in message content, which could make the
  provider itself fetch an attacker's address.

It is not a model router. It does not translate protocols, choose models or retry. OpenCode keeps
the provider quirks. The first version accepts OpenAI Chat Completions only, which covers API
providers with a compatible endpoint, custom endpoints and local servers.

A stolen run token is worth little: it expires with the run, works only from the gateway's
network, and buys only what that run could have spent.

### 2. The workload reaches the gateway and nothing else

Today's egress allow-list is shared by agents and Git steps, so it includes hosts such as
`github.com`, where a workspace could be sent. OpenCode gets a new, narrower network policy,
`model`:

- **Docker:** an internal network joined only by the gateway and OpenCode workloads. Those
  workloads can reach each other, but OpenCode's own server listens on loopback with a password.
- **Kubernetes:** a network policy allowing the gateway's pods and DNS. DNS remains a narrow way
  to leak data, as it is for egress workloads today.

A runtime that cannot enforce this does not advertise the capability, and the run is refused. The
workload stays `credentialed` (ADR 0008): it holds a run token and never runs repository code.

### 3. Policy comes from Goblins, in layers

1. **The runtime:** non-root, read-only root, no capabilities, resource limits, no host mounts,
   and a read-only workspace for planners and reviewers.
2. **A fixed file in the image,** `/etc/opencode/opencode.json`. Its `policies` outrank every
   other file and cannot be lifted by a project. They deny everything, then allow one provider and
   `read`, `glob`, `grep` and, for implementers, `edit`. Shell, subagents, web tools, MCP, skills,
   plugins, other providers, paths outside the workspace and edits under `.git` stay denied.
3. **Run settings,** in `OPENCODE_CONFIG_CONTENT`: the gateway's address, the model, and one agent
   with the role's permissions. Built-in agents, the title generator included, are disabled.
4. **Project configuration off:** `OPENCODE_CONFIG_PROJECT_DISABLE=1` and
   `OPENCODE_DISABLE_CLAUDE_CODE=1`. Layer 2 alone is not enough: without this switch, a project
   still changed the agent's system prompt and added headers that expand `{env:…}`.
5. **Checks by the driver** (section 4): it refuses to start if the workspace contains a symlink,
   and discards a run that calls a tool outside the allowed list.

The symlink check matters because OpenCode's own path rule does not cover it: a link inside the
workspace let it read and write outside, despite `external_directory: deny`. Goblins already
checks out with `core.symlinks=false`, and none of the allowed tools creates links.

One gap stays open: OpenCode adds an `AGENTS.md` it finds next to a file it reads, even with
project configuration off. That is repository text the model could read anyway, and it grants
nothing.

| Protection | Enforced by | If OpenCode is fully compromised |
| --- | --- | --- |
| Key cannot be read | Separate process and container | Holds |
| Spend per run, allowed models | Gateway | Holds, within one response per open request |
| No other destination | Docker or Kubernetes network | Holds |
| No other project, login or socket | Goblins' workload specification, the runtime | Holds |
| Planner and reviewer cannot write | Read-only mount | Holds |
| Implementer has no shell, plugins or MCP | OpenCode's policies | **Fails**; the rows above limit the damage |
| Paths stay inside the workspace | OpenCode's rules and Goblins' checkout | **Fails**; the container holds only the run token and this task's session |

The egress proxy has no part in the workload's path. The gateway may use it for its own way out.

### 4. ACP, through a small driver in the image

| Transport | Assessment |
| --- | --- |
| **`opencode acp`** | **Recommended.** Documented and versioned, with streaming, resume, cancel, structured errors and a permission request that the client answers |
| `opencode run --format json` | Simplest, and rejects prompts by itself, but its events have no documented schema and it exits 0 after a rejected action. Fallback if ACP breaks |
| `opencode serve` (HTTP) | Needs an open port and a password in the workload. Rejected |

ACP needs a client writing to stdin, and Goblins' runtimes only start a workload and read its
logs. Adding attach would widen the orchestrator's Kubernetes role, which has neither `exec` nor
`attach` today. So a Goblins driver runs inside the image, starts `opencode acp`, and prints one
JSON event per line, which the adapter reads like the other CLIs' output.

| Need | Behavior |
| --- | --- |
| Start | `initialize`, then `session/new`. The driver requires protocol 1, the pinned version, and the requested model as the current one. OpenCode silently uses another model when the requested one does not exist |
| Stream | `session/update` becomes Goblins' text and tool events |
| Resume | `session/resume` with the same directory. Sessions are in a SQLite file, on one volume per task, never shared between tasks |
| Cancel | `session/cancel`, then the runtime stops the container |
| `ask` | Denied by policy, so none should occur. If one does, the driver rejects it at once, the result is discarded and the task is **blocked** with the action's name. It never answers "always". OpenCode sets no timeout on an unanswered request, so the stage timeout remains the last resort |
| Rate limit | OpenCode waits by itself, for up to 15 minutes. The driver ends the run on the first 429 and reports `rate_limited` with the time given |
| Quota, bad key | Structured errors, mapped to `quota_exhausted` and `auth_required` |
| Usage | See section 5 |

**Pinning.** The image installs one release by SHA-256, with updates and the online model catalog
turned off. OpenCode published six releases between 17 and 20 December 2026, so upgrades are
deliberate: a version is accepted only once the adversarial tests below pass against it.

### 5. Billing is opted into, bounded and never a fallback

- Agents share one option, `billing_mode`, with the names proposed for Claude Code in #83:
  `subscription`, `api_key`, and `none` for a local model that bills nobody. It is shown in
  `goblins` output and the console.
- `claude-cli` and `codex-cli` default to `subscription`, and their guards against API keys stay
  in that mode. #83 proposes an opt-in `api_key` mode for `claude-cli` only. This ADR does not
  decide it.
- `opencode` has no subscription to default to, so it must say `api_key` or `none`.
- Keys are always references, `api_key_env` or `api_key_file`. For OpenCode they belong to the
  gateway's upstream, and on the agent they are refused with a message saying so. #83 puts them on
  the agent.
- **No fallback between `subscription` and `api_key`, in either direction**, on any error.
- **Reviewer lists need a new rule for this.** When a reviewer has no quota, the next in
  `stages.reviewers` takes over, which could move a review from a subscription to a paid key. A
  list mixing the two modes is refused, whatever the agent types. `none` can be mixed with either.
- `fallback_model` stays inside one agent, and must be among the models its upstream allows.

**Why the key is placed differently in #83.** There, the key would sit in Claude Code's container,
with the same boundary as its login today: a restricted mode that ignores project settings, hooks
and MCP servers (ADR 0004), itself only partly verified (threat model, gap 7). OpenCode has no
such mode. It loads project configuration and plugins into the process that holds the key unless
several settings are all right. A gateway would protect a Claude key better too, but it would need
a custom base URL, which #83 leaves out of scope, and the Anthropic Messages API, which this
gateway's first version does not support.

| | `policy.max_task_tokens` | Gateway limit per run |
| --- | --- | --- |
| Acts | Before the next agent job | Before the next model request |
| Counts | What agents report after a run | What the upstream reports for each response |
| Can | Stop a task from starting more work | Stop a run in progress |
| Cannot | Stop a run in progress, or count what OpenCode omits | Stop a response already started, or count one that was cut off |

Neither is a spending guarantee, as tokens are not money. **Only a cap set at the provider is a
hard limit**, and the documentation must say so. OpenCode's ACP usage omitted title calls and
subagents in our runs, so after each run the adapter asks the gateway for its count and reports
that. `max_run_tokens` is required with `billing_mode: api_key`, and an upstream that reports no
usage is refused there. OpenCode's `cost` is computed from a price catalog, so it is reported as
an estimate only.

### 6. When it refuses to run

There is no override. The run is refused if the gateway is unreachable or rejects the token, the
runtime lacks the `model` network, the version or protocol differs from the pinned one, the
current model is not the requested one, or the managed policy file is missing.

## Proposed configuration

Names are proposals; `deepseek` and its values are examples, not a tested provider.

```yaml
# gateway.yaml, read by `goblins model-gateway` only
run_token_key_file: /run/secrets/run-token-key
upstreams:
  deepseek:
    base_url: https://api.deepseek.com/v1
    api_key_file: /run/secrets/deepseek-key
    models: [deepseek-chat]
  local:
    base_url: http://llm.internal:8000/v1
    allow_private: true
    models: [qwen3-coder]
```

```yaml
# goblins.yaml
agents:
  api:
    type: opencode
    max_concurrent: 1
    options:
      image: goblins-agent-opencode:2.6.6
      billing_mode: api_key   # or none, for a local model
      gateway: http://model-gateway:8080
      run_token_key_file: /run/secrets/run-token-key
      upstream: deepseek
      max_run_tokens: 400000
projects:
  - id: example
    stages:
      planner: {agent: api, runtime: docker, model: deepseek-chat}
      implementer: {agent: claude, runtime: docker, model: opus}
```

## Negative tests

All use the pinned OpenCode, a fake model and canary values, with no key and no internet.

- **Hostile repository:** `opencode.json` in both locations, `.opencode` and `.claude` content, a
  plugin, an MCP server, a skill, an agent with the operator's agent name, and `{env:}` and
  `{file:}` references. None takes effect, and the canary appears nowhere in the workload, events
  or logs.
- **During a run:** the model writes each of those files, `.git/config` and a hook. None takes
  effect.
- **Tools:** shell, subagent, web and MCP calls fail. Reads and writes outside the workspace fail,
  through `..`, absolute paths and `/proc`. A workspace with a symlink is refused.
- **Compromised OpenCode:** a plugin is deliberately allowed. It finds no key, and reaches only
  the gateway, not the internet, metadata addresses or the Docker and Kubernetes APIs.
- **Gateway:** wrong, expired and altered tokens, other models and paths, redirects, private
  upstream addresses, hosted tools and exhausted limits are all refused.
- **Protocol:** malformed output, another version, an unknown model, an unexpected `ask`, 401,
  402, 429 and 5xx, cancel, timeout, and resume after a restart each end in the right Goblins
  error.
- **Billing:** a missing `billing_mode`, a key on the agent, a mixed reviewer list and a missing
  limit are refused at startup, and the existing subscription tests of Claude and Codex pass
  unchanged.

## Implementation, in small pull requests

1. `billing_mode` on agents, and the reviewer list rule. #83 needs the same change, so whichever
   comes first adds it.
2. `goblins model-gateway`: tokens, injection, limits, and its tests.
3. The `model` network policy on Docker and Kubernetes, with Compose and Helm support.
4. The OpenCode image and ACP driver, tested against a fake ACP server.
5. The adversarial suite against the pinned OpenCode, in CI.
6. The `opencode` adapter, registered only here, with the contract tests.
7. Documentation, the threat model and ADR 0002, which says Goblins never reads model API keys,
   then a real smoke test, run by an operator with their own key.

## Consequences

- A bug in OpenCode, or a wrong rule of ours, no longer exposes the key.
- Operators using OpenCode run one more process. Others change nothing.
- The gateway becomes a sensitive component: it holds every provider key, so it stays small, has
  no other function and shares nothing with workloads but its port.
- Like other agents, OpenCode cannot run commands, so each test cycle costs one workflow loop.

## Decisions needed

1. **Gateway as a requirement**, with no "key in the container" mode, even attended?
   *Recommended.*
2. **Keys in a separate `gateway.yaml`** that the orchestrator never reads? *Recommended.* The
   alternative, as in the issue's example, is one file and a wider exposure.
3. **Refuse reviewer lists mixing `subscription` and `api_key` agents?** *Recommended.* The
   alternative is an explicit per-project opt-in.
4. **A driver inside the image** rather than attach in the runtime contract? *Recommended.*
5. **OpenAI Chat Completions only at first?** *Recommended.* Other native APIs would follow on
   demand.
6. **`max_run_tokens` required, with no default?** *Recommended.*

## Evidence

"Run" means observed on 2026-12-21 with OpenCode **2.6.6** (GitHub release for Linux arm64,
SHA-256 `503b9673ef2d38ff0ac9253388b9eb51a239d7d11af2fc8388d9872e0a67bba2`), in non-root,
read-only containers without internet, using a fake model. "Source" means read at tag `v2.6.6`
(`bd15a6c`), and "docs" at opencode.ai the same day. npm's `opencode-ai` package is still version
1, whose configuration differs.

| Claim | How |
| --- | --- |
| By default, a hostile repository redirects the key, and its plugin and MCP command read it, with no tool call | Run |
| By default, the shell tool sees the key, and files outside the workspace can be read | Run |
| A plugin written by the model's own `write` tool is loaded during the run | Run |
| With layers 2 to 4, none of that works, during the run included | Run |
| Without the project switch, project headers with `{env:}` and agent prompts still apply | Run |
| Symlinks bypass `external_directory: deny`, for reads and writes | Run |
| `AGENTS.md` beside a file that is read is still loaded | Run |
| Gateway prototype on an internal Docker network: a plugin inside OpenCode found no key and reached only the gateway. A limit of 350 tokens stopped the run at 440 | Run |
| An unanswered permission request was still waiting after 12 seconds, and nothing in the code times it out | Run, source |
| Over ACP, a rejected request ends the turn as `cancelled`. `opencode run` rejects by itself, continues and exits 0 | Run |
| Resume in a new process keeps the history; another directory is refused | Run |
| 401, 402 and quota errors end at once. A 429 asking for 10 minutes was still waiting at 14 seconds | Run |
| The wait after a 429 is capped at 15 minutes. Other failures get up to 10 retries, and an unreachable network up to an hour | Source |
| An unknown model silently becomes another one of the same provider | Run |
| With an Anthropic endpoint, the title call used a model nobody configured | Run |
| Disabling the title agent removes its call, checked with an OpenAI-compatible provider | Run |
| ACP usage omits title calls and subagents | Run, docs |
| Managed policies outrank project files | Run, docs |
| Edits to `.git/config` did not execute a command in the paths we tried | Run; not proof for all paths |

**Not verified:**

- Any real provider: compatible endpoints, usage reporting, and error formats.
- The `model` network on Kubernetes, and the gateway behind the egress proxy.
- Whether the policy survives every compaction and long-session path.
- How OpenCode behaves when a session database is reopened by a newer version.
- That providers fetch remote URLs found in messages: the gateway's check for them is a
  precaution.
- OpenCode on amd64: only the arm64 build was run.
