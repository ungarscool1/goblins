# OpenCode image and driver

> **No agent uses this yet.** `type: opencode` does not exist, and `goblins.yaml` cannot name it. This
> is step 4 of [ADR 0010](adr/0010-opencode-credential-gateway.md): the image, and the program in it
> that the adapter will start. It has only been tested with a fake provider.

The image `goblins-agent-opencode` holds [OpenCode](https://github.com/anomalyco/opencode) 2.6.6 and
`goblins-opencode`, a driver that runs one session and prints what happens. OpenCode never gets a
provider's key: it reaches the [model gateway](model-gateway.md) with a run token, on the
[`model` network](docker-runtime.md#the-model-network).

```bash
docker compose --profile images build image-agent-opencode
```

The build downloads one release for arm64 or amd64 and checks its SHA-256. It fails for any other
architecture.

## What restricts a run

| Layer | Where |
| --- | --- |
| Policies no other settings can lift: one provider, the tools `read`, `glob`, `grep` and `edit`, no path outside the workspace, no edit under `.git` | `/etc/opencode/opencode.json` in the image, from `internal/opencode/driver/policy.json` |
| The role's permissions, the model, the gateway and the instructions | `OPENCODE_CONFIG_CONTENT`, from the driver |
| Nothing from the repository is loaded: settings, plugins, agents, skills, MCP servers | `OPENCODE_CONFIG_PROJECT_DISABLE`, `OPENCODE_DISABLE_CLAUDE_CODE` |
| Checks before and during the run | The driver |

The managed file is the same for every role, so it allows edits. What stops a planner or reviewer
is its own permissions, the driver's list of tools, and above all the read-only workspace.

The driver refuses to start if the managed file is missing or altered, the workspace contains a
symbolic link, the gateway is unreachable or refuses the token, or OpenCode reports another version,
protocol, model or agent than expected. It gives OpenCode a fresh home directory and none of its own
environment.

OpenCode still adds an `AGENTS.md` it finds next to a file it reads, even so.

## Starting it

The working directory is the workspace. OpenCode needs a `/tmp` that allows execution, and runs with a
read-only root.

| Input | Meaning |
| --- | --- |
| `GOBLINS_PROMPT`, `GOBLINS_SYSTEM_PROMPT` | The request, and the instructions of the role |
| `GOBLINS_RUN_TOKEN` | The [run token](model-gateway.md#run-tokens) |
| `--gateway` | Such as `http://model-gateway:8080` |
| `--model` | As `gateway.yaml` names it |
| `--write` | Let the run edit files |
| `--resume` | The session to continue, in the same working directory |
| `--data` | Where sessions are kept, `/opencode-data` by default. Give each task its own volume |
| `--timeout` | When to give up, `1h` by default |
| `--context-tokens`, `--output-tokens` | The model's sizes, 128000 and 8192 by default. OpenCode uses them to shorten long conversations. The gateway has its own limits |

On `SIGTERM`, the driver cancels the session, waits up to 3 seconds, and ends.

## Events

Standard output has one JSON object per line, and nothing else. Standard error stays empty.

```json
{"type":"session","session_id":"ses_d5ca58278ffe"}
{"type":"text","text":"Let me look."}
{"type":"tool","tool":"read"}
{"type":"text","text":"Done."}
{"type":"result","text":"Done."}
```

| Type | When |
| --- | --- |
| `session` | Once, before the model is asked anything. Keep `session_id` to resume, even if the run fails |
| `text` | A whole message of the model |
| `tool` | The model called a tool of the list |
| `result` | Last, exit code 0. `text` is the last message |
| `error` | Last, exit code 1. Discard the run, whatever came before |

The output ends with exactly one `result` or `error`. Without one, the driver was killed. Ignore types
and fields you do not know.

An `error` has a `message` for people and a `kind`, one of the kinds of `internal/core`:

| Kind | Cause |
| --- | --- |
| `forbidden` | OpenCode asked for a permission, which was rejected, or called a tool outside the list. `action` names it. Without `action`, the run reached `max_run_tokens`, or the gateway does not allow the request |
| `unsupported` | Another version, protocol, model or agent, or no valid managed file |
| `invalid` | Wrong inputs, or a symbolic link in the workspace |
| `unauthorized` | The gateway refuses the token from the start |
| `auth_required` | The provider refuses the gateway's key |
| `quota_exhausted`, `rate_limited` | The provider's quota or first 429. `retry_at` is there if the provider gave a time |
| `transient` | The gateway or the provider fails, or the gateway restarted during the run |
| `not_found` | `--resume` names a session this volume does not have |
| `cancelled`, `timeout` | `SIGTERM`, or `--timeout` |
| `internal` | OpenCode crashed, stopped early, or printed something that is not valid |

Everything OpenCode prints is untrusted. A line above 16 MiB, or more than 32 MiB of text in all, ends
the run. The run token is replaced by `[REDACTED]`, including where JSON escapes it. A token that is
encoded otherwise, or cut over several messages, is not recognized.

What a run used is not here: ask the gateway for its [report](model-gateway.md#usage-of-a-run).

## Tests

`go test ./internal/opencode/...` runs the driver against a fake ACP server. `make opencode-test`
builds the image, and runs the real OpenCode through the real gateway to a fake provider. It needs
Docker Engine 28, but no key, and CI runs it on amd64.

## Upgrading OpenCode

Change the version and both digests in `deploy/images/agent-opencode/Dockerfile`, and `Version` in
`internal/opencode/event.go`. Check the digests against the release's `SHA256SUMS` and its
attestation:

```bash
gh attestation verify opencode-linux-arm64.tar.gz --repo anomalyco/opencode
```

Then look for new built-in tools, plugins and agents: the test compares the tools offered to each
role with a fixed list.
