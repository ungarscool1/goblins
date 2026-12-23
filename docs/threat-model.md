# Threat model

Goblins runs agents on untrusted input while holding valuable credentials. This page says what
it protects, how, and what it does not.

## What is worth protecting

| Asset                    | Where it lives                     | Impact if taken                    |
| ------------------------ | ---------------------------------- | ---------------------------------- |
| Agent subscription login | Agent config volume, or env token  | Use of your account and its usage  |
| Model API key, only with `billing_mode: api_key` | Orchestrator; agent workloads as a secret variable | **Money, directly**: usable from anywhere until revoked, up to the limit set in the provider's console |
| API keys of the [model gateway](model-gateway.md), if you run it | The gateway's process, and the files or Secret it is given | As above. No agent uses the gateway yet |
| GitHub App private key   | Orchestrator only                  | Access to all installed repositories |
| Installation tokens      | Orchestrator; prepare and publish workloads | One repository, about an hour |
| Webhook secret           | Orchestrator                       | Forged events; still subject to permission checks |
| Console tokens           | Orchestrator, by reference         | Reading every task; with `operator`, approving designs |
| Docker API               | Orchestrator, through a proxy      | Root on the worker host            |
| Kubernetes service account | Control plane pod only           | Pods, Secrets and claims of the workloads namespace, nothing else ([kubernetes.md](kubernetes.md)) |
| Merge to default branch  | Nobody: Goblins never merges       |                                    |

## Who can attack

- **Anyone who can write on a ticket**, on public repositories: anyone. Comments may contain prompt
  injection.
- **Anyone who can get content into a repository**, including dependencies. Code, tests and
  files may be hostile.
- **The model itself**, once prompt-injected.
- **The network**, for forged or replayed webhooks.

Out of scope: someone with shell or Docker access to the host, who already controls everything; and
GitHub, Anthropic or Docker being compromised.

## Controls

| Threat                                | Control                                                      | Enforced by |
| ------------------------------------- | ------------------------------------------------------------ | ----------- |
| Model or comment approves a design    | Only a new comment by a permitted human, naming the exact revision. Rechecked before implementing and publishing | Go code     |
| Stranger spends your subscription     | Comments below `min_input_permission` trigger nothing; intake is permission-gated | Go code |
| Comment injection reaches the model   | Those same comments are withheld from prompts                | Go code     |
| Repository code reads agent login     | Agents have no command-running tools. Tests run elsewhere, without credentials | CLI restricted mode, separate containers |
| Agent file tools read the login       | File tools confined to the working directory; repository symlinks are not checked out | CLI restricted mode; Git config |
| Tests poison the agent's workspace    | Tests run on a scratch copy and never see the workspace      | Separate volumes |
| Hostile `.git` steals a token         | A token never coexists with a repository content could have touched | Workflow of workloads |
| Tampering between validation and push | The pushed commit must equal the validated hash              | Go code, Git |
| Container escape to the host          | Non-root, no capabilities, no new privileges, no host mounts, resource limits | Docker |
| Docker socket in a worker             | Only named volumes can be expressed                          | Go code     |
| A sandbox gets a secret or a login    | Trust is part of every workload: sandboxes with secrets or login volumes are refused by every runtime ([ADR 0008](adr/0008-runner-and-sandbox.md)) | Go code |
| Agent sends the workspace anywhere    | With `egress_proxy`: an internal network, and tunnels to listed hosts only, checked after resolving | Docker or Kubernetes network, proxy |
| Agent behind the proxy, or repository code in a check with services, reaches a service on the Docker host | Internal bridge networks leave the host without an address on them, over IPv4 and IPv6. Bridge networks on Docker Engine 28 or later only ([docker-runtime.md](docker-runtime.md#internal-networks-and-the-docker-host)) | Docker network |
| A run on the `model` network reaches anything but the model gateway, DNS included | An isolated bridge on Docker Engine 28 or later, or an exact policy and a guard that waits for it. What cannot be verified is refused. No agent uses it yet ([ADR 0010](adr/0010-opencode-credential-gateway.md)) | Docker or Kubernetes network, Go code |
| The orchestrator gets a provider key of the model gateway | The gateway has its own configuration and files. The chart keeps its Secrets in a namespace the orchestrator's role cannot read, and refuses to share them. On Docker, its access to the engine could still get at them (limitation 9 below) | Compose, chart, Kubernetes |
| Hooks or filters planted in the workspace | Never run where a token is: publishing reads a bundle into a fresh repository, hooks are off everywhere | Workflow of workloads, Git |
| Deploys onto a target another task uses | Exclusive leases in the database; a failed reset keeps the target reserved for a person | Go code, database |
| A ticket or agent adds an environment step or target | Steps, targets and their credentials come from the operator's configuration only | Go code |
| A commit is deployed to an environment without a person seeing it | With `approve: true`, each commit waits for `/goblins deploy <sha>` from a maintainer, written after the request, naming that commit | Go code |
| A ticket or model runs a sensitive change unattended | Unattended needs a person's label; scope is decided from the commit's paths; leaving it withdraws the approval before anything is published ([ADR 0009](adr/0009-blueprint-and-approval-profiles.md)) | Go code |
| A repository or ticket adds a tool    | Tools come from the agent's image and the operator's stage list only; repository MCP, hooks and skills are ignored | Go code, CLI flags |
| A ticket or model rewrites what agents are told | Memories reach agents only once a person accepts them; documents are data in a delimiter; only plain words reach wiki queries | Go code |
| A ticket, repository or agent runs a program as a provider | External programs come from the operator's configuration only, by absolute path, and one that anyone can replace is refused ([ADR 0012](adr/0012-out-of-process-providers.md)) | Go code |
| An external provider does more than intended | Capabilities it offers count only if the operator allowed them; calls and answers stay in its containers; it cannot report on pull requests | Go code |
| An external provider reads the orchestrator's credentials | It gets its own secrets only and inherits no environment; on Linux the orchestrator's memory and environment are closed to it | Go code, Linux |
| An external provider's output breaks or floods something | Sizes, identifiers, URLs and event types checked; logs and errors bounded and redacted; killed when it breaks the protocol | Go code |
| One project or installation reads another's memory | Namespaces per installation and project; imports land in the namespace given | Go code, database |
| Unattended re-login, security keys    | Never attempted: an expired login pauses the task for a person, and MFA is never bypassed | Go code |
| Cluster API from a worker pod         | No service account token, no service links, network policies deny the cluster's addresses | Go code, Kubernetes |
| A worker pod gets the control plane's secrets or secret provider identity | The chart's secrets, volumes, annotations and identity go to the control plane's pod only, in another namespace; it cannot read Secrets either ([kubernetes.md](kubernetes.md#secrets)) | Chart, Kubernetes |
| Secret values readable in pod specs   | Secrets are Secret objects referenced by key, owned by the pod | Go code, Kubernetes |
| Forged or replayed webhook            | HMAC checked first, repository allow-list, idempotent event identity | Go code |
| Comment loop with itself              | Automation's comments are ignored                            | Go code     |
| Paid API fallback                     | Billing variables unset, API key options refused without `billing_mode: api_key`, API-keyed sessions discarded, reviewers mixing subscriptions and keys refused at startup | Go code, wrapper |
| An API key agent uses or sends another credential | Only the configured key is passed; other credentials and custom endpoints are unset; a run reporting any other source is discarded | Go code, wrapper |
| A repository steals the API key through CLI settings, hooks or MCP | Restricted mode ignores them, and file tools cannot read the process environment. Checked with a canary key ([ADR 0011](adr/0011-claude-api-key-opt-in.md)) | CLI restricted mode |
| A security review is run without the right to, or replaced by a lesser one | What the account may do is checked before each audit, and unknown counts as no. A login or a person's approval is never taken as unattended use, and a report from another capability is refused ([ADR 0015](adr/0015-security-review-provider.md)) | Go code |
| A pull request avoids its security review | Risk comes from Goblins' and the operator's rules on the pinned diff. Nothing in the change can turn one off, and what cannot be read is high-risk | Go code |
| A sensitive security finding is merged unseen | Boundary checks passed on this commit, and a person's approval of it given after the audit. Neither a clean later audit, a missing provider nor an `auto_merge` rule lifts that. People can still merge on the SCM | Go code |
| Runaway cost                          | Concurrency limits, bounded loops, deadlines, pause on quota, a token budget per task (`max_task_tokens`) | Go code |
| Secrets in logs                       | `core.Secret`, redacting logger and transcript, no raw CLI output in messages | Go code |
| Secrets in check output on the ticket | Validation gets no credentials; output is redacted, bounded and fenced. Redaction only knows common shapes, so a secret a repository already holds can still be printed | Go code, separate containers |
| Console used by someone else          | A token per operator, 32 characters at least, compared in constant time; logins throttled; a port of its own, off by default | Go code |
| Another site acts through a logged-in browser | `SameSite=Strict` session cookie, a per-session form token, cross-site requests refused; the API takes bearer tokens only | Go code |
| Ticket or transcript text runs in the console | Everything escaped, no Markdown, a policy that allows no script, no framing | Go code, browser |
| Console bypasses the workflow         | Actions are operator comments: the workflow applies its usual rules and records who acted | Go code |
| Agent pushes to a protected branch    | Only `goblins/*`, or the branch of a pull request someone with access commanded a `fix` on; never forced; App lacks workflow permission | Go code, GitHub |
| Someone without access commands work on a pull request | Off by default, with a separate gate for writing; the whole comment must be the command; access read from the SCM, and again before each agent run and the push | Go code |
| A correction overwrites someone's commits, or lands in a fork | Pinned to one head, compared again right before a plain push; forks are never pushed to | Go code, Git |

### Review feedback

Reviewers' words go to a model, and a model's words go back into threads, in public. So remarks by
anyone below `min_input_permission`, and by automation not listed in `trusted_review_bots`, never
reach a prompt. Reviewer text is data inside a delimiter it cannot predict. A model picks among fixed
outcomes, none of which can approve, merge, resolve a thread or widen the design. Replies have markers
and mentions neutralized and are bounded. Automated reviews are only ever comments, so they cannot
satisfy branch protection. Goblins has no code path that dismisses a review or resolves a thread.

An analysis tool such as [PR Lens](pr-lens.md) reads hostile files, so its report is untrusted too. It
runs in a sandbox with no login, token or network. A report is refused whole if it is oversized,
departs from its schema, names a path outside the repository or is about another commit.

The report of a [security review](security-review.md) is untrusted in the same way, but one bad finding
does not lose the others: it is counted, and needs a person, since it may have been the worst one. The
audit is told to read code only, and never to touch a live system or write an exploit. That is an
instruction, not a boundary: whoever adds a real provider has to run it without credentials in reach
and without a way out of its container.

### Other people's pull requests

`fix` runs the implementer on code that someone other than Goblins wrote, and pushes what it makes to
their branch. The person commanding it vouches for that, as there is no design to approve. The author
of the branch can push to the repository already, since forks are refused, but what the code says is
still untrusted: it is data to the model, runs only in the checks' containers, and the files in
`trusted_paths` come from where the branch left its base, not from the branch. The pushed commit is not
a draft of its own, so read it before merging, like any other.

## Known gaps

These are real and accepted for P0. Read them before pointing Goblins at anything sensitive.

1. **The login or API key is in the same container as the agent process.** The boundary around it is the CLI's
   restricted mode, which is enforced by the CLI, not the kernel. A bug there, or in the agent, could
   expose it. A credential gateway does not work with today's subscription CLIs: see
   [ADR 0008](adr/0008-runner-and-sandbox.md). The [model gateway](model-gateway.md) is one for API
   keys, but no agent uses it yet, and it does not support Claude's API: see
   [ADR 0011](adr/0011-claude-api-key-opt-in.md). What is enforced is that no other workload can get
   it. For a key, use a Console workspace of its own with a spend limit, and the egress proxy.
2. **Agents reach the internet, unless the egress proxy is on.** Without it, a prompt-injected agent
   could send what it can read, the workspace, anywhere. With `egress_proxy`, it reaches the listed
   hosts only, enforced by the network; the agent's own provider is still one of them. Do not run an
   agent that reads untrusted tickets on a private repository whose contents must stay secret.
3. **Workspace contents can reach the pull request.** An injected agent could write anything into the
   code. That is why every change is a draft for a person to review, and why nothing merges.
4. **Prompt injection is reduced, not solved.** Delimiters and system prompts help; the hard boundaries
   above are what limit the damage.
5. **`goblins comment` trusts shell access.** Whoever has a shell can approve under any name. In the
   console, an operator acts under their configured name, and anyone holding their token is them.
6. **Tests with network access** can reach anything the bridge routes to, including your LAN, if you
   set `network: egress`. They still have no credentials.
7. **Restricted mode is only partly verified.** Offline, in the agent image with CLI 2.1.316, a fake
   API and canary credentials, it refused file tools every path we tried outside the workspace, the
   configuration volume and `/proc/*/environ` included, and ignored hostile project settings
   ([ADR 0011](adr/0011-claude-api-key-opt-in.md)). That is not proof for every path, tool or later
   version. Session resume across containers with a real login is untested.
8. **Named volumes have no size limit.** A hostile repository could fill the disk.
9. **A compromised orchestrator controls its Docker engine.** The proxy filters API paths, not what
   a created container asks for, so it could start a privileged container or mount host paths. Run
   on a dedicated, disposable host or VM, and do not share the engine with anything important. On
   Kubernetes, the orchestrator's role is confined to the workloads namespace, and the namespace's
   `restricted` Pod Security admission refuses privileged pods whoever asks
   ([kubernetes.md](kubernetes.md)).
10. **An external provider is not sandboxed.** It runs as the orchestrator's user, and can read that
   user's files, such as the database and key files. Install only programs you trust, or run them
   through a sandboxing wrapper ([external-providers.md](external-providers.md)).
11. **Before Docker Engine 28, internal bridge networks reach the host.** So does an egress network created
    before Goblins asked for isolation, until you recreate it. Agents behind the proxy and checks with
    services can then connect to whatever listens on all of the host's addresses. If you point
    `egress_network` at a network that is not a bridge, such as macvlan or overlay, Goblins cannot tell
    whether it reaches the host, on any engine. In each case it logs a warning rather than refusing, so
    as not to stop installations that work
    ([docker-runtime.md](docker-runtime.md#internal-networks-and-the-docker-host)).
12. **On Kubernetes, another network policy can open the `model` network.** Policies add up. Goblins
    makes sure that its own is exact and in force, and only warns about other `NetworkPolicy` objects
    in the namespace. It does not look at cluster-wide policies, or at those of Cilium or Calico. The
    operator is responsible for them ([kubernetes.md](kubernetes.md#the-model-network)).
13. **The risk rules find words, not meaning.** A change that weakens security without using any of them
    is not audited, unless a rule of the project names it. The independent review still sees it.
14. **Findings of a security review are public on a public repository**, before they are fixed.
15. **On Docker, runs on the `model` network share it.** Two compromised runs could pass data to each
    other, though neither has another way out
    ([docker-runtime.md](docker-runtime.md#the-model-network)).
