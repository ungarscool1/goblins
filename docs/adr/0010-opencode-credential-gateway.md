# ADR 0010: OpenCode never holds the API key; a gateway does

**Status:** proposed (#80).

**Context.** Goblins runs two agents, Claude Code and Codex, on subscription logins unless Claude
Code is given an API key on purpose (ADR 0011). A third, OpenCode, is wanted for API-key
providers, OpenAI-compatible endpoints and local models (#80). This changes what can be stolen: a
billable key works from anywhere, for anyone, until it is revoked.

OpenCode does not claim to contain its agent. Its `SECURITY.md` says it "does **not** sandbox the
agent" and that permissions are a UX feature. We ran OpenCode 2.6.6 against a hostile repository,
with a fake model and a canary instead of a key. Under its default settings, one prompt was
enough: without the model using any tool, `opencode.json` sent the key to another endpoint, and a
plugin and an MCP command read it. See [Evidence](#evidence).

ADR 0008 set aside a credential gateway because subscription CLIs refuse to run without their own
login. OpenCode accepts any base URL and any token, so that obstacle does not apply here.

Some projects also need to look things up while they work. A project building an AWS-compatible
cloud must read AWS documentation, and run the AWS CLI and Go SDK to see what they really send.
OpenCode gets no shell and no internet here, so this needs a route of its own (section 3).

## Threat model

**Attackers:** anyone who can write on a ticket, anyone who can get content into the repository,
and the model once either has injected it. As in [threat-model.md](../threat-model.md), the host,
the model provider and OpenCode's publisher are trusted, though OpenCode's code may have bugs.

| Asset | Worst case | Wanted outcome |
| --- | --- | --- |
| Billable API key | Copied and used elsewhere | Not present in the workload, so not readable by anything in it |
| The operator's money | A run spends without limit | Bounded per run by Goblins, and by a cap at the provider |
| Workspace contents | Sent to an attacker | Without a research route, only the configured model provider receives them. With one, so can the hosts the operator listed for that project |
| Other projects, logins, sockets | Read by this run | Never mounted |

**Not prevented:** the configured provider sees the workspace, an injected model can write bad
code into the draft, and a compromised run can spend up to its own limit. If a project has a
research route, a compromised run can also send the workspace to any host on that project's list.
On Kubernetes, a network policy that Goblins cannot recognize could open another way out (section
2).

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

### 2. The workload reaches the gateway, without DNS

Today's egress allow-list is shared by agents and Git steps, so it includes hosts such as
`github.com`, where a workspace could be sent. OpenCode gets a new, narrower network policy,
`model`. It allows the gateway's port and, if the project has a research route, its worker's port.

**No DNS.** A query name can carry data out even when nothing else can. The orchestrator therefore
resolves the gateway and passes its address as a hosts entry, and the workload gets no resolver.
The gateway and the research proxy resolve names themselves, outside the workload.

| | Docker | Kubernetes |
| --- | --- | --- |
| Network | Internal networks only. A run that would also join a normal one is refused | A policy with one rule per allowed port, and no DNS rule |
| Names | `ExtraHosts`, and `127.0.0.1` as upstream resolver. Docker's own resolver still answers for containers on the same network, and forwards nothing from an internal one | `hostAliases`, and `dnsPolicy: None` with `127.0.0.1` |
| The host | Networks use `isolated` as gateway mode for both IPv4 and IPv6. On a plain internal network, we reached a service on the host through the bridge's address, and isolating only IPv4 left it reachable over IPv6 | Closed by the policy |
| In force | Before the container starts | Only after the pod starts, so a guard is needed |

This needs Docker Engine 28 or later, checked at startup. `isolated` appeared there, and some
older engines forwarded DNS from internal networks (CVE-2024-29018).

**Guard on Kubernetes.** Some network plugins apply a policy just after a pod starts. On k3s,
unguarded pods reached the API server, the cluster's DNS and a forbidden port in their first 0.1
seconds. Today's guard covers only `none` pods and only checks that the API server is unreachable.
The one for `model` is an init container, so neither OpenCode nor a plugin can start before it
succeeds. It needs three passes in a row where:

- the gateway's port **answers**, which proves the network is up and the right policy applies;
- a second port of the gateway, the **canary**, does not. It serves nothing, and exists only
  because the policy forbids it;
- the API server does not.

After 60 seconds without that, it exits with an error, the pod never starts OpenCode, and the run
is refused.

**No other policy may apply.** Kubernetes policies add up: a pod may do whatever any policy
selecting it allows, and the guard cannot see that. When we added a policy allowing HTTPS
anywhere, the guard still passed and the pod reached the outside. So the runtime lists policies
itself, and refuses the run unless:

- the `model` policy is exactly the one expected;
- no other `NetworkPolicy` in the namespace selects the pod and allows anything. One that only
  denies is harmless, and a selector the runtime does not understand counts as selecting the pod;
- no policy of another kind exists, in the namespace or cluster-wide. Goblins does not interpret
  those, so any one refuses the run, even if it only denies or selects other pods.

**Finding the other kinds.** Goblins asks the API server for every resource it serves, and treats
any whose name ends in `networkpolicies` as a policy. That covers Cilium, Calico, Kubernetes' own
cluster-wide policies, and new kinds named the same way. An API that is served but empty is
accepted, as fresh installs of Cilium and Calico are. If the server's list is incomplete, or a
kind cannot be read, the run is refused.

Any account may read the list of resources by default. Reading the policies takes a cluster role
that can only `list` the known kinds. Calico serves its policies twice, and Goblins reads the
underlying `crd.projectcalico.org`, as the other has permissions of its own.

All this is checked before creating the pod, then each time Goblins polls the run. If a check
fails during a run, the run is stopped and its result discarded. Data could leave between a change
and the next poll. Only someone administering the cluster can make that change, and the host is
trusted here, so this protects against mistakes rather than attackers.

**What it cannot see:** a policy kind with another name, or policies a plugin keeps outside the
Kubernetes API. This risk remains, and the guard does not make up for it.

The `research` network gets the same guard and checks, with the proxy in the gateway's place.

A runtime that cannot enforce all this does not advertise the capability, and the run is refused.
The workload stays `credentialed` (ADR 0008): it holds a run token and never runs repository code.

### 3. Research goes through a separate worker

This is off by default. An operator turns it on for one project, in Goblins' own configuration.
Nothing in the repository can enable or widen it.

| | A. OpenCode reaches an allow-listing proxy | B. A separate worker does the research |
| --- | --- | --- |
| Read documentation | Yes, with OpenCode's `webfetch` | Yes |
| Run the AWS CLI, or a Go program using the SDK | **No:** OpenCode has no shell, and giving it one puts commands beside the run token | Yes |
| Where workspace data can go | Any listed host | Any listed host: no better than A |
| What reaches the proxy | The process that holds the run token | A container with no key, run token or workspace |
| To build | Per-project lists and port 80 in the proxy, and a second destination in `model` | The same proxy work, plus the worker's server and image, and a second workload per run on both runtimes |

**Recommended: B, with A's proxy behind the worker.** A alone does not meet the need, and once B
exists, A would only be a second path to secure.

```text
OpenCode ── model ──> gateway ──> provider        (key added here)
    └────── research ──> worker ──> research proxy ──> listed hosts, ports 80 and 443
```

**Calling it during a run.** The runtime contract has no way to send work to a running container.
It does not need one: the worker is an MCP server over HTTP, which OpenCode already knows how to
call. It offers two tools:

- `research_fetch` gets one page;
- `research_run` runs a command, with files given in the call, and returns its exit code and
  output, up to a size and time limit. Its scratch directory lasts for the run.

Results come back as text, which OpenCode can save with its own `write` tool. We ran this whole
path: OpenCode fetched a page, called the AWS CLI, and compiled and ran a Go SDK program against a
fake endpoint, while having no internet itself.

**The worker:**

- is a `sandbox` workload (ADR 0008), since the model chooses its commands. It holds no provider,
  SCM or login secrets, only a scoped **research grant**, described below. It has no run token or
  AWS credentials, and does not mount the workspace;
- uses an image the operator builds, with the tools and SDKs already in it. The CLI's request
  formats and the SDK's code can then be explored with no network at all;
- is started before OpenCode and removed with it. OpenCode presents a random token made for the
  run, so other runs cannot use the worker. The worker holds only that token's hash;
- must be its own pod on Kubernetes. Today's `Services` share the pod, so they would share its
  network;
- has its own `research` network policy, with one destination: the proxy's listening port. It gets
  no DNS.

**The proxy** is a second instance of `goblins egress-proxy`, apart from the one Git uses. Today's
has one list for everyone, allows port 443 only and does not know who is calling. This mode adds:

- the project's list, inside the grant, which the worker presents as its proxy password. The
  worker cannot change it, and no grant means no access;
- port 443 through tunnels, and port 80 for `GET` and `HEAD` without a body. Every other port is
  refused;
- exact host names only. With a wildcard, the name being looked up could itself carry data.

It keeps the current checks: the list is checked before resolving a name, and private addresses
are refused.

**A narrow grant, not a looser sandbox.** The grant is itself a short-lived access credential, so
it is an exception to ADR 0008, and a deliberately small one. `checkTrust` still refuses `Secrets`
and login volumes in every sandbox, this worker included. The grant is a separate, typed field of
the workload:

- **Only one thing makes a grant:** a function that signs a fixed set of claims, namely the run,
  the project, its hosts and an expiry no later than the run's. Hosts must be valid host names,
  there is no field for free text, and other packages cannot build one from a string or a
  `Secret`, so a provider key, run token or login cannot be passed as a grant.
- **Only one workload can hold it:** a sandbox on the `research` network with no secrets, test
  secrets, mounts or services. Any other combination is refused, as is the `research` network
  without a grant.
- **It is worth nothing elsewhere.** Its key signs nothing else, and only the research proxy
  accepts it. Code in the worker that steals it gains what the worker could already do, until the
  run ends.
- **It is kept out of view** like a secret: in a Secret object on Kubernetes, and redacted when
  printed. It has to do this itself, as `core.Secret` inside another type was printed in full in
  our prototype.

Without any grant, the proxy would have to recognize projects by address or run once per project,
which is harder to check.

**What this costs in secrecy.** With a research route, a compromised or injected run can send
anything it can read to any listed host. The proxy limits where data goes, not what is sent: HTTPS
hides the content, and only host names are logged. So the list is the whole protection:

- **Reasonable:** sites that only publish, such as `docs.aws.amazon.com`. Data in a URL still
  reaches that site's logs.
- **Unsafe:** hosts where anyone can have an account, such as `github.com` or S3 endpoints. An
  injected prompt can bring its own credentials for them.
- **Unsafe, less obviously:** public package mirrors, as Go's fetches a module it does not have
  from the address in its name. Put dependencies in the image instead.

An empty list is valid, and gives a worker with tools but nothing it can reach. It is the safest
choice when documentation is not needed.

### 4. Policy comes from Goblins, in layers

1. **The runtime:** non-root, read-only root, no capabilities, resource limits, no host mounts,
   and a read-only workspace for planners and reviewers.
2. **A fixed file in the image,** `/etc/opencode/opencode.json`. Its `policies` outrank every
   other file and cannot be lifted by a project. They deny everything, then allow one provider,
   `read`, `glob`, `grep`, `edit` for implementers, and the two research tools of one MCP server,
   whose address is fixed there too. Shell, subagents, web tools, other MCP servers, skills,
   plugins, other providers, paths outside the workspace and edits under `.git` stay denied.
3. **Run settings,** in `OPENCODE_CONFIG_CONTENT`: the gateway's address, the model, and one agent
   with the role's permissions. Built-in agents, the title generator included, are disabled.
4. **Project configuration off:** `OPENCODE_CONFIG_PROJECT_DISABLE=1` and
   `OPENCODE_DISABLE_CLAUDE_CODE=1`. Layer 2 alone is not enough: without this switch, a project
   still changed the agent's system prompt and added headers that expand `{env:…}`.
5. **Checks by the driver** (section 5): it refuses to start if the workspace contains a symlink,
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
| Allowed models | Gateway | Holds |
| Spend per run | Gateway | Holds as far as the provider reports usage correctly (section 6). Otherwise best effort, and only the cap at the provider holds |
| No destination but the gateway, DNS included | Docker or Kubernetes network, the guard, and the check for other policies | Without a research route: on Docker, holds, except that runs share a network, so a compromised one could pass data through another compromised one. On Kubernetes, holds **unless a policy Goblins cannot recognize** allows more (section 2) |
| With a research route: only that project's hosts, on ports 80 and 443 | The worker's network and the research proxy | Limits **where** data goes, with the same exception on Kubernetes. It does not stop data from going there |
| No other project, login or socket | Goblins' workload specification, the runtime | Holds |
| Planner and reviewer cannot write | Read-only mount | Holds |
| Implementer has no shell, plugins or other MCP servers | OpenCode's policies | **Fails**; the rows above limit the damage |
| Paths stay inside the workspace | OpenCode's rules and Goblins' checkout | **Fails**; the container holds only this run's tokens and this task's session |

Neither proxy is reachable from OpenCode. The gateway may use the existing egress proxy for its
own way out.

### 5. ACP, through a small driver in the image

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
| Start | `initialize`, then `session/new`. The driver requires protocol 1, the pinned version, and the requested model as the current one. OpenCode silently uses another model when the requested one does not exist. With a research route, it also checks that the worker answers, since OpenCode carries on without the tools of a missing MCP server |
| Stream | `session/update` becomes Goblins' text and tool events |
| Resume | `session/resume` with the same directory. Sessions are in a SQLite file, on one volume per task, never shared between tasks |
| Cancel | `session/cancel`, then the runtime stops the container |
| `ask` | Denied by policy, so none should occur. If one does, the driver rejects it at once, the result is discarded and the task is **blocked** with the action's name. It never answers "always". OpenCode sets no timeout on an unanswered request, so the stage timeout remains the last resort |
| Rate limit | OpenCode waits by itself, for up to 15 minutes. The driver ends the run on the first 429 and reports `rate_limited` with the time given |
| Quota, bad key | Structured errors, mapped to `quota_exhausted` and `auth_required` |
| Usage | See section 6 |

**Pinning.** The image installs one release by SHA-256, with updates and the online model catalog
turned off. OpenCode published six releases between 17 and 20 December 2026, so upgrades are
deliberate: a version is accepted only once the adversarial tests below pass against it.

### 6. Billing is opted into, bounded and never a fallback

- Agents share one option, `billing_mode`: `subscription`, `api_key`, and `none` for a local model
  that bills nobody. [PR #89](https://github.com/ungarscool1/goblins/pull/89) added it for
  `claude-cli`, with the class every agent reports in `internal/core/billing.go`. This design
  reuses both.
- `claude-cli` and `codex-cli` default to `subscription`. `opencode` has no subscription to
  default to, so it must say `api_key` or `none`.
- Keys are always references, `api_key_env` or `api_key_file`. For OpenCode they belong to the
  gateway's upstream, and on the agent they are refused with a message saying so. PR #89 puts
  Claude's on the agent.
- **No fallback between `subscription` and `api_key`, in either direction**, on any error.
- **A reviewer list mixing `subscription` and `api_key` is refused**, whatever the agent types.
  When a reviewer has no quota, the next in `stages.reviewers` takes over, which could move a
  review to a paid key. PR #89 added this rule. `none` can be mixed with either.
- `fallback_model` stays inside one agent, and must be among the models its upstream allows.

**Why Claude's key is placed differently.** PR #89 (its ADR 0011) puts it in Claude Code's
container, with the same boundary as its login today: a restricted mode that ignores project
settings, hooks and MCP servers. OpenCode has no such mode. It loads project configuration and
plugins into the process that holds the key unless several settings are all right. A gateway would
protect a Claude key better too, but it would need a custom base URL, which #83 leaves out of
scope, and the Anthropic Messages API, which this gateway's first version does not support.

**The limit per run.** Counting usage after each response is not enough: requests sent together
all pass before any is counted. In a prototype with a limit of 2,000 tokens, 60 parallel requests
used 24,480. So the gateway reserves before it forwards:

1. **One request at a time per run** by default (`max_in_flight`). A few more wait in a short
   queue, and the rest are refused.
2. **A bounded answer.** The gateway lowers the request's output limit to `max_output_tokens`,
   sets it if missing, and refuses requests for several answers (`n`).
3. **A reservation.** It estimates the input from the request's size, adds the output limit, and
   refuses the request if used, reserved and new tokens together exceed `max_run_tokens`.
4. **A settlement.** It always asks for usage, and replaces the reservation with what the provider
   reports. If nothing is reported, or the workload hangs up, the whole reservation stays counted.

With reservations and two requests in flight, 600 requests in the same prototype used 1,632
tokens.

`max_run_tokens` is still **best effort**. A run can exceed it by the error in the input estimate,
once per request in flight, and by anything a provider reports late, wrongly or not at all, such
as hidden reasoning tokens. Counts live in the gateway's memory, so it runs as one replica and
refuses tokens signed before it started: a restart ends current runs instead of resetting their
limits.

| | `policy.max_task_tokens` | Gateway limit per run | Cap at the provider |
| --- | --- | --- | --- |
| Acts | Before the next agent job | Before each model request | On the provider's side |
| Counts | What agents report after a run | Reservations, then what the provider reports | Money |
| Can | Stop a task from starting more work | Stop a run in progress, including parallel requests | Stop everything |
| Cannot | Stop a run in progress | Be exact when usage is late, wrong or missing | Tell runs or projects apart |

**The provider's cap is the only financial guarantee**, and the documentation must say so.
OpenCode's ACP usage omitted title calls and subagents in our runs, so after each run the adapter
asks the gateway for its count and reports that. It also learns whether the run hit its own limit,
which blocks the task, or the provider's quota, which pauses it. `max_run_tokens` is required with
`billing_mode: api_key`. OpenCode's `cost` is computed from a price catalog, so it is reported as
an estimate only.

### 7. When it refuses to run

There is no override. The run is refused if:

- the gateway is unreachable or rejects the token;
- the runtime lacks the `model` network, or its guard does not succeed;
- on Kubernetes, another policy applies, a policy of a kind Goblins does not interpret exists, or
  the check for them cannot complete;
- the project has a research route and the worker, its proxy or the `research` network is not
  ready;
- the version or protocol differs from the pinned one, the current model is not the requested one,
  or the managed policy file is missing.

## Proposed configuration

Names are proposals; `deepseek`, the image and the hosts are examples, not tested values.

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
      max_output_tokens: 8192 # per request
      max_in_flight: 1
projects:
  - id: cloud
    research:                 # absent by default: no worker, no route
      image: registry.example.com/aws-research:1
      proxy: http://research-proxy:3128
      proxy_token_key_file: /run/secrets/research-token-key
      allow: [docs.aws.amazon.com]
    stages:
      planner: {agent: api, runtime: docker, model: deepseek-chat}
      implementer: {agent: api, runtime: docker, model: deepseek-chat}
```

`goblins.yaml` belongs to the operator and is never read from a repository. The files a repository
does control, such as `.goblins/validation.yaml`, cannot set `research`. The proxy signs nothing
and has its own key file, so it cannot make run tokens for the gateway. Planners and implementers
get the research tools, reviewers do not. An `opencode` agent in a project with
`policy.web_research: true` and no `research` is refused at startup, rather than silently having
no access.

## Negative tests

All use the pinned OpenCode, a fake model and canary values, with no key and no internet.

- **Hostile repository:** `opencode.json` in both locations, `.opencode` and `.claude` content, a
  plugin, an MCP server, a skill, an agent with the operator's agent name, and `{env:}` and
  `{file:}` references. None takes effect, and the canary appears nowhere in the workload, events
  or logs.
- **During a run:** the model writes each of those files, `.git/config` and a hook. None takes
  effect.
- **Tools:** shell, subagent, web and other MCP calls fail. Reads and writes outside the workspace
  fail, through `..`, absolute paths and `/proc`. A workspace with a symlink is refused.
- **Compromised OpenCode:** a plugin is deliberately allowed. It finds no key, and reaches only
  the gateway and its own worker: not the proxy, the internet, metadata addresses, services on the
  host, or the Docker and Kubernetes APIs.
- **DNS:** the same plugin looks up unique names through the system resolver, Docker's
  `127.0.0.11`, the cluster's DNS by service and pod address, and a public resolver. The test
  watches the engine's traffic and the cluster's DNS log, as a failed lookup does not prove the
  query stayed inside. No name may appear, and a control container must make its own appear.
- **Policy window, on Kubernetes:** a pod that probes from its first instant reaches nothing
  forbidden. With the policy missing, replaced by another, or not enforced, OpenCode never starts.
- **Other policies, on Kubernetes,** for `model` and `research` pods alike: with a second policy
  that allows HTTPS anywhere, or one single address, the run is refused, for every form of
  selector. Added during a run, it stops the run. A `NetworkPolicy` that only denies, or selects
  other pods, changes nothing.
- **Other policy kinds, on Kubernetes:** one policy opening a single address, through Cilium's,
  Calico's or Kubernetes' cluster-wide API, or through an unknown kind ending in
  `networkpolicies`, is refused. So are a kind that cannot be read and an API server whose list is
  incomplete. The same APIs, served but empty, are accepted.
- **Trust:** a sandbox with a provider key, SCM token, run token, arbitrary secret or login volume
  is still refused, on the `research` network too. A grant is refused on any other workload, and
  never appears in logs, the pod's definition or stored state. The existing trust tests pass
  unchanged.
- **Research:** without `research`, there is no worker or tool. With it, unlisted hosts, other
  ports, another project's hosts, private addresses, a missing, altered or expired token, and a
  direct connection all fail. A repository defining its own `research` server changes nothing. The
  worker holds no key, run token or workspace. A worker that dies ends the run with an error.
- **Gateway:** wrong, expired and altered tokens, other models and paths, redirects, private
  upstream addresses, hosted tools and exhausted limits are all refused.
- **Limits:** many parallel requests with one token, an oversized or missing output limit, `n`
  above 1, a provider that reports no usage, and clients that hang up. What the fake provider
  served stays within the limit, plus the stated margin. A gateway restart does not reset a limit.
- **Protocol:** malformed output, another version, an unknown model, an unexpected `ask`, 401,
  402, 429 and 5xx, cancel, timeout, and resume after a restart each end in the right Goblins
  error.
- **Billing:** a missing `billing_mode`, a key on the agent, a mixed reviewer list and a missing
  limit are refused at startup, and the existing subscription tests of Claude and Codex pass
  unchanged.

## Implementation, in small pull requests

1. Done in PR #89: `billing_mode` and the reviewer list rule.
2. `goblins model-gateway`: tokens, injection, reservations, the canary port, and its tests.
3. The `model` network policy on Docker and Kubernetes, without DNS, with the guard, the check for
   other policies, and Compose and Helm support. Isolated bridges are added to today's internal
   networks by [PR #91](https://github.com/ungarscool1/goblins/pull/91), still open. There, an
   older engine only gets a warning. Here it is refused.
4. The OpenCode image and ACP driver, tested against a fake ACP server.
5. The adversarial suite against the pinned OpenCode, in CI, with a k3s job for the policy window
   and other policies. It adds this design's limits to `docs/threat-model.md`.
6. The `opencode` adapter, registered only here, with the contract tests.
7. The research proxy: signed per-project lists and port 80.
8. The research worker: the grant and its checks in `internal/core`, its MCP server, an example
   image, the `research` network policy, and starting, finding and removing a second workload per
   run. It updates ADR 0008 and `docs/threat-model.md`, so the grant is recorded next to the
   sandbox rule.
9. Documentation and ADR 0002, then a real smoke test, run by an operator with their own key.

Steps 7 and 8 can come after 6: OpenCode is usable without research, but not for a project that
needs it.

## Consequences

- A bug in OpenCode, or a wrong rule of ours, no longer exposes the key.
- Operators using OpenCode run one more process, and two with a research route, plus a worker
  container during each run. Others change nothing.
- OpenCode needs Docker Engine 28 or later. Other agents do not.
- On Kubernetes, OpenCode cannot run at first on clusters with any cluster-wide policy, even one
  that only denies, or with a Cilium or Calico policy in the workload namespace. Supporting them
  needs Goblins to interpret each kind, or to read the rules the plugin computed for the pod.
  Docker and the other agents are not affected.
- A research route is a real way out for workspace contents. Operators choose it per project, and
  its list needs the same care as a credential.
- Tools the worker lacks need a new image: the operator maintains it.
- The gateway becomes a sensitive component: it holds every provider key, so it stays small, has
  no other function and shares nothing with workloads but its port.
- Like other agents, OpenCode cannot run commands, so each test cycle costs one workflow loop.

## Decisions needed

New, from the review:

1. **Research through the worker only**, with no direct proxy access for OpenCode? *Recommended.*
   It costs step 8 on top of direct access, which could only read documentation.
2. **Keep the workspace out of the worker?** *Recommended.* OpenCode passes the files a command
   needs. Mounting it read-only would be easier for large programs, but every tool there could
   then read everything.
3. **Exact host names only** in `research.allow`? *Recommended.* Wildcards are easier to write,
   and let data out through DNS.
4. **Require Docker Engine 28** for this agent? *Recommended.* Older engines leave services on the
   host reachable.
5. **One request at a time and 8,192 output tokens per request** as defaults? *Recommended*, to
   adjust after the first real runs.
6. **Refuse Kubernetes clusters holding policies Goblins cannot interpret?** *Recommended.*
   Refusing as soon as such an API is served is stricter, but excludes every Cilium and Calico
   cluster, even with no policy in it. The other way is to accept these clusters on the operator's
   word, and no longer claim that the network is limited there.

Still open:

7. **Keys in a separate `gateway.yaml`** that the orchestrator never reads? *Recommended.* The
   alternative, as in the issue's example, is one file and a wider exposure.
8. **A driver inside the image** rather than attach in the runtime contract? *Recommended.*
9. **OpenAI Chat Completions only at first?** *Recommended.* Other native APIs would follow on
   demand.
10. **`max_run_tokens` required, with no default?** *Recommended.*

## Evidence

"Run" means observed on 2026-12-21 and 22 with OpenCode **2.6.6** (GitHub release for Linux arm64,
SHA-256 `503b9673ef2d38ff0ac9253388b9eb51a239d7d11af2fc8388d9872e0a67bba2`), in non-root,
read-only containers without internet, using a fake model. Network tests used Docker Engine 29.8.0
and throwaway k3s v1.33.5 clusters. The gateway, proxy, worker, guard and grant were prototypes,
not Goblins code. "Source" means read at tag `v2.6.6` (`bd15a6c`), and "docs" at opencode.ai the
same day. npm's `opencode-ai` package is still version 1, whose configuration differs.

| Claim | How |
| --- | --- |
| By default, a hostile repository redirects the key, and its plugin and MCP command read it, with no tool call | Run |
| By default, the shell tool sees the key, and files outside the workspace can be read | Run |
| A plugin written by the model's own `write` tool is loaded during the run | Run |
| With layers 2 to 4 of section 4, none of that works, during the run included | Run |
| Without the project switch, project headers with `{env:}` and agent prompts still apply | Run |
| Symlinks bypass `external_directory: deny`, for reads and writes | Run |
| `AGENTS.md` beside a file that is read is still loaded | Run |
| Gateway prototype on an internal Docker network: a plugin inside OpenCode found no key and reached only the gateway. A limit of 350 tokens stopped the run at 440 | Run |
| From an internal Docker network, unique names never appeared in the engine's traffic. From a normal network, or both at once, they did | Run |
| From a plain internal Docker network, a service on the host was reachable. With the bridge isolated for IPv4 and IPv6 it was not. Isolating only IPv4 left it reachable over IPv6 | Run |
| Some older Docker engines forward DNS from internal networks; `isolated` came with version 28 | Docs (CVE-2024-29018, release notes) |
| On k3s, 4 of 4 unguarded pods reached the API server, DNS and a forbidden port within 0.1 seconds | Run |
| 4 of 4 guarded pods reached only the gateway, by hosts entry, and none of their names reached the cluster's DNS | Run |
| With no policy, or a policy denying everything, the guard failed and the main container never started | Run |
| With an extra policy allowing HTTPS anywhere, the guard passed and the pod reached the outside, also when the policy was added during a run | Run |
| Fresh installs of Cilium 1.20.6 and Calico 3.33.1 serve their policy APIs with no policy in them | Run |
| One policy in Cilium's or Calico's own API opened a single outside address, despite the `model` policy. The check refused it | Run |
| The check also refused a kind it could not read, such as through Calico's second API, and a broken API group. It accepted an empty `ClusterNetworkPolicy` API | Run |
| Any authenticated account may read the list of served resources | Run, source |
| Listing policies found the extra one in each case, for every selector form, and accepted one that only denies | Run, on the cluster's policies |
| Kubernetes policies are additive | Docs |
| A typed grant in a copy of `internal/core`: 13 wrong uses refused, other packages could not build one, and the existing trust and runtime tests passed | Run |
| 60 parallel requests used 24,480 tokens against a limit of 2,000. With reservations, 600 used 1,632, including with no usage reported and with clients hanging up | Run |
| OpenCode fetched a page and ran the AWS CLI and a Go SDK program through the worker, against fake endpoints. A 35 second command worked | Run |
| OpenCode could not reach the proxy, DNS or the internet. The worker was refused other hosts, ports and altered tokens | Run |
| `webfetch` works through a proxy with credentials and no DNS, so option A is possible | Run |
| A repository could not replace the managed `research` server, even with project configuration on | Run |
| If an MCP server is missing, OpenCode continues without its tools | Run, docs |
| Go's public module mirror fetches modules it has not cached | Docs |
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
- The research worker and proxy on Kubernetes: only the `model` policy and its guard ran there.
- The guard on network plugins other than k3s's own, and its behavior if a node's rules are
  rebuilt later.
- Docker engines older than 29.8.0, and IPv6 on Kubernetes.
- Managed clusters, which may come with policies of their own, and policy kinds of other plugins.
- Stopping a run when a policy appears.
- Real AWS documentation pages through the proxy, which may need more hosts than the example
  lists.
- How far the input estimate is from a real provider's count, and whether each provider counts
  reasoning within the output limit.
- The gateway behind the egress proxy.
- Whether the policy survives every compaction and long-session path.
- How OpenCode behaves when a session database is reopened by a newer version.
- That providers fetch remote URLs found in messages: the gateway's check for them is a
  precaution.
- OpenCode on amd64: only the arm64 build was run.
