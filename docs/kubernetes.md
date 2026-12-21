# Kubernetes

Goblins can run its workloads as Kubernetes pods (`type: kubernetes` runtime), and its control
plane can be installed with the Helm chart in `deploy/helm/goblins`. The two are independent:

| Control plane | Workloads | How |
| --- | --- | --- |
| Helm, in a cluster | Pods in the same cluster | The chart; the runtime uses the pod's service account |
| Docker Compose | Pods in a cluster | `api_url`, a token and `ca_file` for a service account the chart created |
| Helm, in a cluster | A Docker engine | The `docker` runtime with `host: tcp://...`, behind a filtering proxy |

The workflow, the scheduler and the agents see only the runtime contract: nothing in the core
knows which runtime it uses, and both run the same contract suite.

## The runtime

```yaml
runtimes:
  k8s:
    type: kubernetes
    options:
      namespace: goblins-workloads     # required outside a cluster
      service_account: goblins-workload
      network_policies: true           # the cluster enforces NetworkPolicy
      storage_class: ""                # for workspace and login claims
      volume_size: 10Gi
      memory_mb: 4096
      cpus: 2
      # Outside the cluster only:
      # api_url: https://cluster.example:6443
      # token_env: GOBLINS_K8S_TOKEN    # or token_file, read again for every request
      # ca_file: /run/secrets/k8s-ca.crt
```

| Option | Meaning |
| --- | --- |
| `network_policies` | Must be true for workloads that need no network, such as checks. Without it they are refused, since isolation could not be promised |
| `egress_except` | CIDRs agents may not reach. By default private ranges, carrier-grade NAT and the metadata address |
| `disk_limits` | Sets `ephemeral-storage` limits. On by default |
| `gpu_resource`, `kvm_resource` | Extended resource names offered by device plugins, such as `devices.kubevirt.io/kvm`. Without them, GPU and KVM workloads are refused |
| `split_streams` | Asks for stdout and stderr apart, which needs the `PodLogsQuerySplitStreams` feature. Without it, both get the merged log |
| `pull_policy`, `tmp_size`, `uid` | Image pull policy, size of `/tmp`, user ID (never 0) |
| `guard_image` | Image of the network guard of no-network pods, with `sh` and `nc` |

### What every pod gets

- One container, `restartPolicy: Never`, and `activeDeadlineSeconds` from the job's timeout.
- No service account token (`automountServiceAccountToken: false`), no service links, and the
  workload service account, which has nothing bound to it.
- Non-root, user 10001, no privilege escalation, every capability dropped, the runtime's
  seccomp profile, a read-only root filesystem when asked, and `/tmp` as a sized `emptyDir`.
  This passes the `restricted` Pod Security Standard, which the chart enforces on the namespace.
- CPU and memory limits, and an ephemeral storage limit when the workload has one.
- A label for its network: `none` pods may reach nothing, `egress` pods only DNS and addresses
  outside `egress_except`.
- Secrets in a Secret object of its own, referenced by key, owned by the pod and deleted with it.
  Their values are never in the pod, where anyone allowed to read pods would see them.

**Policies take effect a moment after a pod starts on some clusters.** On k3s, whose kube-router
programs a new pod's rules a second or two after it starts, a pod's first second had the network.
Pods with no network, where a change's code runs, therefore start with a `network-guard` init
container (image `guard_image`, `alpine:3.22` by default, which needs `sh` and `nc`). It waits until
the API server is unreachable from the pod, which proves the policy is in force, and fails the pod
if that never happens. Egress pods have no guard, as an API server may be legitimately reachable
from them; they run the agent's CLI or Git first, not a change's code. Network plugins that apply
policy before a pod starts, such as Calico or Cilium, pass the guard at once.

Privileged pods are never offered. Pod IDs per pod cannot be limited through the API: set
`podPidsLimit` on the kubelet.

### Limiting egress to listed hosts

With `egressProxy.enabled` in the chart, the runtime gets `egress_proxy`, and the egress policy
allows DNS and the proxy's pods only. The proxy opens HTTPS tunnels to `egressProxy.allow`, and
checks resolved addresses itself, as on Docker ([ADR 0008](adr/0008-runner-and-sandbox.md)).

Only the policy enforces this, so `egress_proxy` without `network_policies: true` is refused, and
the chart won't render the proxy without `workloads.networkPolicies`. An egress policy that already
exists and still lets workloads out directly, such as one made before the proxy was configured, is
refused too: workloads don't start until it's replaced, by applying the chart or deleting it.

### Workspaces and restarts

Durable volumes are PersistentVolumeClaims, created when first used, so a workspace survives a pod
being replaced, a node draining and a control plane restart. Nothing assumes a directory on a node.
Workloads are found again by label after a restart: those no live job owns are removed, and the
claims of finished tasks are reclaimed. A `helm upgrade` or `kubectl rollout restart` loses nothing,
as all state is in the database.

### Logs

The API server gives one log for both streams, so without `split_streams` the merged log goes to
both readers. Agents' parsers skip lines that are not theirs, and error checks see everything.

## The chart

```bash
helm install goblins deploy/helm/goblins --namespace goblins --create-namespace \
  --set existingSecret=goblins-env --set-file config=goblins.yaml
```

It creates:

- the control plane, as a Deployment with one replica on SQLite (a claim kept on uninstall), or
  several on PostgreSQL, external (`storage.postgres.dsnSecret`) or inside the chart
  (`postgresql.enabled`). It is non-root with a read-only root filesystem.
- a **workloads namespace** labeled `pod-security.kubernetes.io/enforce: restricted`;
- a **Role in that namespace only**, bound to the control plane: pods (create, get, list,
  watch, patch, delete), their logs, Secrets (create, patch, delete), claims (create, get, list,
  delete) and reading network policies. No cluster-wide permission, no `exec`, no `attach`, nothing
  in the control plane's own namespace;
- a **default-deny** network policy for the workloads namespace, and the two policies pods select;
- a Service, an optional Ingress exposing `/webhooks/` only, and an optional metrics Service.

`config` is your `goblins.yaml`, rendered with `tpl`. Secrets go in `existingSecret`, as
environment variables, or `secretFiles`, mounted under `/run/secrets/<name>`, and the
configuration refers to them by `*_env` or `*_file`.

## Subscription logins in a cluster

An agent's subscription login is the most valuable thing a workload holds. On Kubernetes:

| Concern | How it is handled |
| --- | --- |
| Where it is stored | A claim of its own, the agent's `config_volume`, in the workloads namespace |
| Who mounts it | Agent pods only. Checks, which run a change's code, never mount it and have no network |
| What can read it in an agent pod | The CLI, in restricted mode with no command-running tool, its file tools confined to the workspace ([ADR 0004](adr/0004-agent-credential-boundary.md)) |
| Who else can read it | Anyone allowed to create pods mounting claims in the workloads namespace, and node administrators. Keep the namespace to Goblins |
| Logging in | `agentLogin.enabled=true` creates a login pod: `kubectl -n <ns> attach -it goblins-agent-login`, then disable it again |
| Refreshing | The CLI refreshes its own login inside agent pods, in the same claim |
| Expiry | A task pauses and an operator is told, as on Docker; nothing logs in unattended |
| A token instead | `oauth_token_env` on the agent, from `existingSecret`. It reaches agent pods as a Secret reference, never in the pod spec |
| Separate installations | One namespace, claim and release per installation, as with Compose projects |

An agent with `billing_mode: api_key` has no login. Put its key in `existingSecret` and name it with
`api_key_env`. It reaches agent pods the way a token does, as a reference to a Secret deleted with the pod. Anyone
who can read Secrets in the workloads namespace while an agent runs can read the key, and use it
anywhere. Its `session_volume` is a claim with sessions and no login
([claude.md](claude.md#using-an-api-key)).

A `ReadWriteOnce` claim is attached to one node at a time, so two agent runs sharing a login are
serialized by the scheduler's per-agent limit (`max_concurrent: 1`). Raise it only with a storage
class offering `ReadWriteMany`.

## Tests

`internal/runtime/kubernetes/fakek8s` is an API server for one namespace, enforcing the `restricted`
standard and simulating the pod lifecycle. The runtime contract suite runs against it, as it does
against Docker. `test/helm` renders the chart and checks it asks for no cluster-wide access and
stays restricted; it needs the `helm` binary. No test needs a cluster.

With one, `go test -tags kubernetes ./test/integration` runs the runtime suite, confinement and
services against it, given `GOBLINS_K8S_URL`, `GOBLINS_K8S_TOKEN_FILE`, `GOBLINS_K8S_CA_FILE` and
`GOBLINS_K8S_NAMESPACE` for the chart's control plane service account. A throwaway k3s works:
`docker run -d --privileged -p 127.0.0.1:16443:6443 rancher/k3s:v1.33.5-k3s1 server`.
