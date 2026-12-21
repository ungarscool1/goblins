# Claude Code adapter

The `claude-cli` agent runs the Claude Code CLI in an isolated workload, under a **subscription
login** by default. An agent can [opt in to an API key](#using-an-api-key) instead. Neither ever
falls back to the other.

## Logging in

Subscription logins belong to one installation and are never shared between
installations. Keep work and personal accounts in separate Compose projects.

Either log in interactively; the result lives in the installation's config volume:

```bash
docker compose run --rm -it agent-login
```

Or create a long-lived token with `claude setup-token` and pass it by reference:

```yaml
agents:
  claude:
    type: claude-cli
    options:
      image: goblins-agent-claude:dev
      oauth_token_env: CLAUDE_CODE_OAUTH_TOKEN
```

On macOS the host's login is held in the Keychain, so it cannot be mounted into a
container. Use one of the two options above.

Goblins cannot log in unattended. When a login expires, tasks move to `quota-paused`,
an operator is notified, the ticket says so, and work resumes after logging in again.

## Using an API key

**This costs money for every token.** It suits heavy automation: Anthropic's terms are clearest
about automated use with a key, and there are no subscription pauses. The reasons and limits are in
[ADR 0011](adr/0011-claude-api-key-opt-in.md).

```yaml
agents:
  claude-api:
    type: claude-cli
    max_concurrent: 1
    options:
      image: goblins-agent-claude:dev
      billing_mode: api_key
      api_key_file: /run/secrets/anthropic-key   # or api_key_env: MY_VARIABLE
      session_volume: goblins-personal-claude-sessions
```

1. In the [Console](https://platform.claude.com), create a workspace only for Goblins, and **set a
   spend limit on it**. Goblins cannot guarantee a cap: this limit is the only hard one.
2. Create a key in that workspace and use it for nothing else, so that revoking it is easy.
3. Put it in a file the orchestrator can read, such as `secrets/anthropic-key` with Compose, or in the
   chart's `existingSecret` on Kubernetes. Never in `goblins.yaml`.
4. Set `policy.max_task_tokens` to bound each task, and consider the
   [egress proxy](docker-runtime.md).
5. Run `goblins doctor`. It says `billing_mode: api_key`, and that the key is configured. It
   cannot say whether Anthropic accepts the key, as only a paid call can.

`billing_mode` and one key reference are both required. Goblins refuses to start with a key but no
`billing_mode: api_key`, `billing_mode: api_key` but no key, both key references, or a key next to
`oauth_token_*` or `config_volume`. It also refuses `billing_mode: none`, which is for local models.

- **No fallback.** An invalid key, exhausted credit or a rate limit pauses the task, and nothing moves
  to another agent. A `stages.reviewers` list cannot mix subscription and API agents, as each reviewer
  takes over from the one before. Other stages can use different agents.
- **Cost.** Transcripts and the `goblins_agent_estimated_cost_usd_total` metric show the CLI's own
  estimate. The bill can differ.
- **Changing the key** needs a restart. Sessions survive it.
- **Plan credits.** Some plans include monthly API credits. Anthropic's pages disagreed on 2026-12-21
  about whether they cover this: the
  [help center](https://support.claude.com/en/articles/15036540-use-the-claude-agent-sdk-with-your-claude-plan)
  includes `claude -p` with a key from the linked organization, and the
  [platform documentation](https://platform.claude.com/docs/en/about-claude/api-credits-for-subscribers)
  excludes Claude Code. Do not count on them.

## Configuration

| Option             | Meaning                                                        |
| ------------------ | -------------------------------------------------------------- |
| `image`            | Required. Agent image; see `deploy/images/agent-claude`        |
| `config_volume`    | Volume with the login and session data; give each installation its own |
| `oauth_token_env`, `oauth_token_file` | Optional subscription token from `claude setup-token` |
| `billing_mode`     | `subscription`, the default, or `api_key`                      |
| `api_key_env`, `api_key_file` | Where the API key is. One of them, only with `billing_mode: api_key` |
| `session_volume`   | With `billing_mode: api_key`, the volume for sessions. `goblins-claude-sessions` by default |
| `memory_mb`, `cpus`, `pids` | Resource limits                                       |

Choose model and effort per stage in the project, using an alias the installed CLI
understands. Nothing is hardcoded, and no fallback model is configured:

```yaml
stages:
  implementer: {agent: claude, runtime: docker, model: opus, effort: high}
```

Verified against CLI 2.1.310 and 2.1.316: `--effort` accepts `low`, `medium`, `high`,
`xhigh` and `max`, and `--model` accepts aliases such as `opus` or a full model name.

## How a run is restricted

Each run uses:

```text
claude -p --output-format stream-json --verbose --restricted --strict-mcp-config
  --disable-slash-commands --tools <list> --allowedTools <list> --permission-mode dontAsk
```

- `--restricted` removes tools that run commands or code, ignores user, project and
  local settings files (so repository hooks do not load), and confines file tools to the
  working directories. Credentials in the config volume are outside those directories.
- `--strict-mcp-config` ignores MCP servers configured by the repository.
- The tool list derives from the role's policy only: `Read, Glob, Grep`, plus `Edit,
  Write` for implementers, plus `WebFetch, WebSearch` where research is allowed. There is
  no way to add a command-running tool. See [ADR 0004](adr/0004-agent-credential-boundary.md).
- Planners get the workspace mounted read-only.

The first run on each image checks `claude --help` for these options. If any is
missing, the adapter refuses to run and the task becomes `blocked`.

### Not billing an API account

Unless an agent says `billing_mode: api_key`:

- The wrapper unsets `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`, `ANTHROPIC_BASE_URL`,
  and the Bedrock, Vertex and Foundry switches before starting the CLI, whatever the image
  sets. Workloads inherit nothing from the orchestrator's environment.
- The configuration refuses `api_key*` options without `billing_mode: api_key`.
- If the CLI's init event reports an API key source, the run is discarded and the task
  pauses for a person.
- `AuthStatus` calls `claude auth status`, which costs no usage, and reports anything other
  than a first-party subscription login as unusable.

With `billing_mode: api_key`, the same guards protect the configured key instead: it is the only credential the
run gets, every other one and every custom endpoint is unset, and a run that does not report
`ANTHROPIC_API_KEY` as its source is discarded.

## Session durability

- The session ID is checkpointed as soon as it appears, so a crash can resume.
- Sessions are stored in the config volume, or `session_volume` with an API key, keyed by working directory, and the working
  directory is fixed, so resume works across containers.
- Losing the config volume loses resumability and the login. The next run starts a new
  session from the durable design and ticket conversation; no approval is lost.
- If the CLI no longer knows a session, the job starts a new one.
- Quota errors keep the session for resuming after the pause.

## Tests

`internal/providers/claude/testdata/claude` is a fake executable with the same flags and
stream format, so CI uses no tokens. To check the real CLI's stream format and restricted
mode, run the opt-in smoke test. **It spends a small amount of subscription usage.**

```bash
GOBLINS_SMOKE_CLAUDE=1 go test -tags smoke -run ClaudeSmoke -v ./test/integration/
```

To check `billing_mode: api_key` with a real key and the agent image, including resume. **It costs
money**: expect a few cents, and the test prints the CLI's estimate. It has not been run yet.

```bash
GOBLINS_SMOKE_CLAUDE_API=spend-money GOBLINS_SMOKE_API_KEY_FILE=/path/to/key go test -tags smoke -run ClaudeAPISmoke -v ./test/integration/
```
