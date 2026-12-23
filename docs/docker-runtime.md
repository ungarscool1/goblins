# Docker runtime

`internal/runtime/docker` implements `ExecutionRuntime` on the Docker Engine HTTP API,
with no CLI in the orchestrator and no assumption that the engine is local.

```yaml
runtimes:
  docker:
    type: docker
    options:
      host: unix:///var/run/docker.sock   # or tcp://socket-proxy:2375; DOCKER_HOST also works
      network: goblins-workers            # bridge for workloads that need egress
      user: "10001:10001"                 # root is refused
      pull_missing: true
      # model_gateway, model_network: see "The model network"
      disk_limits: false                  # true only if the storage driver supports size limits
      memory_mb: 4096
      cpus: 2
      pids: 512
```

## What every worker gets

| Setting            | Value                                                        |
| ------------------ | ------------------------------------------------------------ |
| User               | Non-root; root is refused at configuration time              |
| Capabilities       | All dropped, and `no-new-privileges`                         |
| Privileged mode    | Never. A workload asking for it, GPUs or KVM is refused      |
| Mounts             | Named volumes only: a host path, including the Docker socket, cannot be expressed |
| Root filesystem    | Read-only for all Goblins workloads, with a memory-backed `/tmp` that allows execution, since test runners such as `go test` run binaries from it |
| Network            | `none`, a bridge with inter-container traffic disabled, an internal network [isolated from the host](#internal-networks-and-the-docker-host), or [the model network](#the-model-network) |
| Limits             | Memory (no swap on top), CPU, PIDs; per-container deadline   |

Deadlines are stored as a container label, so they still apply after the orchestrator
restarts. Orphans are found by label and removed by the scheduler.

Disk limits depend on the storage driver (overlay2 on XFS with project quotas, for
example). A workload requesting one is refused unless `disk_limits: true` is set. Named
volumes have no size limit in P0, so a workspace can consume host disk.

## Workspaces

Each task has its own volumes: `plan` for the planner, `impl` for the implementer and
`scratch` for tests. Work state lives on volumes and survives container deletion.

| Step              | Image        | Credentials    | Network | Workspace         |
| ----------------- | ------------ | -------------- | ------- | ----------------- |
| Inspect           | git helper   | None           | None    | Read-only         |
| Prepare           | git helper   | SCM read       | Egress  | Wiped, then writable |
| Agent (planner)   | agent        | Subscription   | Egress  | Read-only         |
| Agent (implementer) | agent      | Subscription   | Egress  | Writable          |
| Commit and bundle | git helper   | None           | None    | Writable          |
| Copy to scratch   | git helper   | None           | None    | Read-only, scratch writable |
| Tests             | project's    | None           | None by default | Scratch only |
| Publish           | git helper   | SCM write      | Egress  | Read-only         |

Checkouts pin the base commit and use a deterministic branch, `goblins/<task-id>`, so
retries update the same branch. See [ADR 0004](adr/0004-agent-credential-boundary.md) for
why the steps are separated.

Pushes are never forced and only target `goblins/*` branches. A diverged branch or a
protected target stops the task rather than overwriting anything.

## Exposing the engine to the orchestrator

Access to the Docker API is root-equivalent on that host. The orchestrator needs it, but
workers never get it. The Compose distribution puts a filtering proxy in between, on an
internal network, which refuses unrelated API areas such as image builds, swarm, secrets and
starting an exec. It filters by path and not by request body, so it reduces what a compromised
orchestrator can do but does not contain it: it could still create a privileged container or
mount host paths. So **do not share this engine with anything important**: run on a dedicated,
disposable host or VM, or point the runtime at a remote engine dedicated to workers. Enforcing
this rather than documenting it is tracked in #16.

## Limiting egress to listed hosts

Agents and Git steps need the internet. By default they get the workers bridge, which reaches
anything. To limit them to an allow-list, run the egress proxy (`COMPOSE_PROFILES=egress` in
Compose) and set:

```yaml
runtimes:
  docker:
    type: docker
    options:
      egress_proxy: http://egress-proxy:3128
      egress_network: goblins-personal-egress   # internal; Compose creates it
```

Egress workloads then join that network, which has no route out, and get the proxy as
`HTTPS_PROXY`. The proxy joins both that network and one with a route out, and opens HTTPS tunnels
only to the hosts in `GOBLINS_EGRESS_ALLOW`. It refuses names that resolve to private, loopback or
link-local addresses, and refuses plain HTTP. If `egress_network` exists and isn't internal,
Goblins refuses to use it, since the proxy could then be bypassed. Denials are logged as
`egress denied` with the host. Start from the list in `compose.real.yaml` and add what your
agents, tools and Git remotes need. See [ADR 0008](adr/0008-runner-and-sandbox.md).

## Internal networks and the Docker host

Two kinds of network are internal: the one behind the egress proxy, and the one a check shares with
its services. Internal only means no route out. By default the host still has an address on the
bridge, so anything listening on all of the host's addresses, such as SSH or a database, can be
reached from it. Goblins and Compose therefore create these networks with
`com.docker.network.bridge.gateway_mode_ipv4=isolated`, and the same for IPv6, which leaves the host
without an address there. The guarantee covers **bridge networks on Docker Engine 28 or later**, and
nothing else.

Goblins keeps working where it cannot have this, with the protection it had before, and logs
`workloads on this network can reach services on the Docker host` with the network's name:

| Situation | What happens |
| --------- | ------------ |
| Engine before 28 | Goblins creates its networks without the option and logs the warning each time. |
| Engine 27, `egress` network from Compose | Compose fails with `unknown gateway mode isolated`. Upgrade the engine, or set `GOBLINS_EGRESS_GATEWAY_MODE=nat` in `.env`. |
| Engine 26 or earlier, `egress` network from Compose | The engine ignores the option. Goblins checks the version, so it still warns. |
| Existing egress network without the option | Goblins uses it and warns once per start. It never recreates it, as your proxy is attached to it. |
| Existing egress network that is not a bridge, such as macvlan or overlay | Goblins uses it, on any engine, and logs `cannot verify that this network is isolated from the Docker host` with its driver instead. The option does not apply to other drivers: check yourself what the network reaches, or use a bridge. |
| A proxy in front of the engine refuses `/version` | Treated as an engine before 28. The one in `compose.real.yaml` allows it. |

Networks for services are created for each check, so they need nothing after an upgrade. To recreate
an existing egress network with Compose:

```sh
docker compose stop goblins
docker compose rm -sf egress-proxy
docker network rm goblins-personal-egress   # your GOBLINS_EGRESS_NETWORK
docker compose up -d
```

If the network still has active endpoints, a worker is running on it: wait for it to end and repeat
the last two commands. Do not run `docker compose up` for the proxy while workers are attached: it
stops the proxy, fails to replace the network, and has to be recovered with the steps above.

This does not cover `network`, the bridge for egress without a proxy, which reaches the host by
design.

## The model network

A workload on the `model` network reaches the [model gateway](model-gateway.md) and nothing else: no
internet, no host, no DNS. **No agent uses it yet**: it is for OpenCode
([ADR 0010](adr/0010-opencode-credential-gateway.md)). Start the gateway with
`COMPOSE_PROFILES=model`, and set:

```yaml
runtimes:
  docker:
    type: docker
    options:
      model_gateway: http://model-gateway:8080
      model_network: goblins-personal-model   # Compose creates it; goblins-model by default
```

`model_gateway` is a host name and a port. Goblins asks the engine for the address of the one
container with that name on `model_network`, and gives it to the workload as a hosts entry. The
workload's DNS server is `127.0.0.1`, so Docker's own resolver answers for containers on the same
network and has nowhere to send other names.

Before every run, Goblins checks the network. **Unlike the networks above, it refuses what it cannot
verify**, and there is no setting to accept it:

| Refused | What to do |
| ------- | ---------- |
| An engine before 28, or one that hides its version | Upgrade it, or let the proxy in front of it allow `/version`. |
| No network of that name | Start the gateway. Goblins does not create the network, as the gateway has to be on it. |
| A network that is not an internal bridge with gateway mode `isolated`, for both IPv4 and IPv6 | Remove it and let Compose create it again. |
| No container with the gateway's name on it, or several | Start the gateway, once. |
| A network that could give the gateway's address to a run | See [below](#the-gateways-address). |
| `model_network` is also `network` or `egress_network` | Give it a name of its own. |
| A container that is on another network too | Remove it, if it is left from an earlier attempt. |

`goblins doctor` makes the same checks, and so does the log at startup.

Two limits remain. Runs share this network, so two compromised runs could talk to each other. And
Docker does not filter ports, so a run also reaches the gateway's canary port, which serves nothing.
Attach nothing else to this network: runs could reach it.

#### The gateway's address

A run gets the gateway's address once, when it starts. If the gateway then stopped and another
container took its address, the run would send its prompts to that container and believe its answers.
So the gateway needs a fixed address, outside the range the engine gives out by itself. Compose sets
all three from one prefix, `GOBLINS_MODEL_PREFIX`, which is `10.213.80` by default:

| | Default |
| --- | --- |
| Subnet | `10.213.80.0/24` |
| Given to runs | `10.213.80.128/25` |
| Gateway | `10.213.80.2` |

Set another prefix in `.env` if Docker says that the pool overlaps with another network, if your own
network uses these addresses, or for a second installation on the same host.

Goblins refuses runs, rather than warn, when the network has no such range or the gateway's address is
in it. On your own network, use `--subnet` and `--ip-range` with `docker network create`, and `--ip`
for the gateway. Goblins cannot stop someone from giving another container that address by hand.

**If you already have a `model` network**, it has no range. Wait until no run uses it, then run
`docker compose up -d`: Compose replaces the network and the gateway. If it says that the network has
active endpoints, a run is still attached. Once it has ended, do this, with your own name for the
network:

```bash
docker compose rm -sf model-gateway
```

```bash
docker network rm goblins-personal-model
```

```bash
docker compose up -d
```

## Known limitations

- Without the egress proxy, workers with egress can reach anything their bridge can route to,
  including the host and its LAN. Per-destination filtering is tracked in #16.
- Workers share the host kernel. For stronger isolation use a dedicated engine host, or a
  runtime such as gVisor configured as the engine default.
- `core.symlinks=false` means repository symlinks appear as small text files in the agent's
  workspace. Test runs happen on a normal clone, where symlinks work.
