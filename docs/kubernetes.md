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
| `guard_image` | Image of the network guard, with `sh`, `nc` and `date` |
| `model_gateway`, `model_gateway_namespace`, `model_canary_port` | See [the model network](#the-model-network) |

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

### The model network

A pod on the `model` network reaches the port of the [model gateway](model-gateway.md) and nothing
else, DNS included. **No agent uses it yet**: it is for OpenCode
([ADR 0010](adr/0010-opencode-credential-gateway.md)). `modelGateway.enabled` in the chart runs the
gateway, creates the policy `goblins-workloads-model`, and sets these options:

| Option | Meaning |
| --- | --- |
| `model_gateway` | The gateway, as `http://<service>.<namespace>.svc:8080`. Goblins resolves it for each run, as pods cannot. It has to resolve to an address pods reach, from where Goblins runs |
| `model_gateway_namespace` | The namespace of the gateway's pod, which the policy names |
| `model_canary_port` | The gateway's canary port, 8081 by default |

A run starts only if all of this holds:

1. **The policy is exactly the expected one.** Goblins reads it before every run, and refuses the run
   if it is missing or differs in any way. It never creates or repairs it: apply the chart again.
2. **The policy is in force.** The pod starts with a `network-guard` init container. It needs three
   checks in a row where the gateway answers, its canary port does not, and the API server does not.
   After 60 seconds without that it fails, and the main container never starts.

The pod gets the gateway's address as a hosts entry, and `127.0.0.1` as its only DNS server. If the
gateway's pod is replaced, runs in progress lose it. They cannot reach another pod that takes its
address, as the policy selects the gateway by its labels.

**You are responsible for the cluster's other policies.** Kubernetes adds policies up, so if another
one also selects these pods, they may do what it allows. As a help, `goblins doctor` and the log name
every other `NetworkPolicy` of the namespace that selects these pods and allows something. The run
goes on, unless that policy also opens the API server or the canary port, which the guard notices.
Goblins does not look at cluster-wide policies, or at those of Cilium or Calico: check them yourself,
and preferably keep this namespace for Goblins only.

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
  --values values.yaml --set-file config=goblins.yaml
```

It creates:

- the control plane, as a Deployment with one replica on SQLite (a claim kept on uninstall), or
  several on PostgreSQL, external (`storage.postgres.dsnSecret`) or inside the chart
  (`postgresql.enabled`). It is non-root with a read-only root filesystem.
- a **workloads namespace** labeled `pod-security.kubernetes.io/enforce: restricted`;
- a **Role in that namespace only**, bound to the control plane: pods (create, get, list,
  watch, patch, delete), their logs, Secrets (create, patch, delete), claims (create, get, list,
  delete) and reading network policies (`list` too with `modelGateway.enabled`). No cluster-wide
  permission, no `exec`, no `attach`, nothing in the control plane's own namespace;
- a **default-deny** network policy for the workloads namespace, and the two policies pods select;
- a Service, an optional Ingress exposing `/webhooks/` only, and an optional metrics Service.

`config` is your `goblins.yaml`, rendered with `tpl`. It never holds a secret: it refers to
environment variables and files by `*_env` or `*_file`, and the next section fills those.

With `modelGateway.enabled`, it also creates the [model gateway](model-gateway.md#on-kubernetes) in the
release namespace, and [its network policy](#the-model-network).

## Secrets

The control plane reads its secrets from environment variables and files, which the kubelet fills
from Secrets of the release namespace. The chart only needs their names, so any tool that makes
Secrets works, and the chart depends on none. The control plane itself has no permission to read
Secrets, and no value below may hold one.

| Value | What it does |
| --- | --- |
| `secrets.env` | Secrets whose keys all become environment variables. On a duplicate, the last one wins |
| `secrets.envKeys` | Single keys, as variables of another name. Prefer it: a missing key keeps the pod waiting, where a whole Secret lacking one starts without it |
| `secrets.files` | Secrets mounted under `/run/secrets/<name>`. `items` picks keys and names their files |
| `existingSecret`, `secretFiles` | Shorter forms: one Secret for `env`, and `files` without `items` |
| `extraObjects` | Objects released with the chart, such as an `ExternalSecret`. Rendered with `tpl`; a Secret with values is refused, as Helm would keep it in the release |
| `extraVolumes`, `extraVolumeMounts` | For the Secrets Store CSI driver |
| `podAnnotations`, `serviceAccount.annotations` | For the Vault Agent injector and cloud identities |
| `deploymentAnnotations` | For a controller that restarts the Deployment |
| `imagePullSecrets` | Pull secrets of the control plane and the bundled PostgreSQL |
| `workloads.imagePullSecrets` | Pull secrets of agents, checks and the egress proxy, in the workloads namespace |

All but the last apply to the control plane's pod only. **Workloads get none of these Secrets,
volumes, annotations or identities.** They run in another namespace, and get only the secrets a job
needs, in a Secret of their own. `workloads.imagePullSecrets` is set on the workloads' service
account, so only the kubelet uses it. Give it a read-only registry token.

A plain Secret is enough to start:

```bash
kubectl -n goblins create secret generic goblins-github-app \
  --from-file=private-key=app.pem --from-file=webhook-secret=webhook-secret.txt
```

```yaml
# values: plain Secrets
secrets:
  env: [goblins-agent]                      # holds CLAUDE_CODE_OAUTH_TOKEN
  envKeys:
    GOBLINS_WEBHOOK_SECRET: {name: goblins-github-app, key: webhook-secret}
  files:
    github-app: {name: goblins-github-app, items: {private-key: key.pem}}
```

`goblins.yaml` then says `webhook_secret_env: GOBLINS_WEBHOOK_SECRET` and
`private_key_file: /run/secrets/github-app/key.pem`.

The examples below assume the release `goblins` in the namespace `goblins`, and a Vault whose `kv`
engine (version 2) holds `goblins/github-app` and `goblins/agent`. Vault's `goblins` role lets the
control plane's service account read `kv/data/goblins/*`. Operators and drivers are installed
apart, before the chart.

### External Secrets Operator

`SecretStore` says where secrets are; swap its `provider` for another backend, and nothing else
changes.

```yaml
# values: External Secrets Operator
secrets:
  env: [goblins-agent]
  envKeys:
    GOBLINS_WEBHOOK_SECRET: {name: goblins-github-app, key: webhook-secret}
  files:
    github-app: {name: goblins-github-app, items: {private-key: key.pem}}
deploymentAnnotations:
  reloader.stakater.com/auto: "true"        # needs Stakater Reloader, see "Rotation"
extraObjects:
  - apiVersion: external-secrets.io/v1
    kind: SecretStore
    metadata: {name: goblins}
    spec:
      provider:
        vault:
          server: http://vault.vault:8200
          path: kv
          version: v2
          auth:
            kubernetes:
              mountPath: kubernetes
              role: goblins
              serviceAccountRef: {name: '{{ include "goblins.name" . }}'}
  - apiVersion: external-secrets.io/v1
    kind: ExternalSecret
    metadata: {name: goblins-github-app}
    spec:
      refreshInterval: 1m
      secretStoreRef: {kind: SecretStore, name: goblins}
      dataFrom: [{extract: {key: goblins/github-app}}]
  - apiVersion: external-secrets.io/v1
    kind: ExternalSecret
    metadata: {name: goblins-agent}
    spec:
      refreshInterval: 1m
      secretStoreRef: {kind: SecretStore, name: goblins}
      dataFrom: [{extract: {key: goblins/agent}}]
```

An `ExternalSecret`'s own templates go through `tpl` too: write `{{ "{{ .password }}" }}` for
`{{ .password }}`.

### Vault Secrets Operator

`rolloutRestartTargets` restarts the control plane when a secret changes, with no other tool.

```yaml
# values: Vault Secrets Operator
secrets:
  env: [goblins-agent]
  envKeys:
    GOBLINS_WEBHOOK_SECRET: {name: goblins-github-app, key: webhook-secret}
  files:
    github-app: {name: goblins-github-app, items: {private-key: key.pem}}
extraObjects:
  - apiVersion: secrets.hashicorp.com/v1beta1
    kind: VaultConnection
    metadata: {name: goblins}
    spec: {address: http://vault.vault:8200}
  - apiVersion: secrets.hashicorp.com/v1beta1
    kind: VaultAuth
    metadata: {name: goblins}
    spec:
      vaultConnectionRef: goblins
      method: kubernetes
      mount: kubernetes
      kubernetes: {role: goblins, serviceAccount: '{{ include "goblins.name" . }}'}
  - apiVersion: secrets.hashicorp.com/v1beta1
    kind: VaultStaticSecret
    metadata: {name: goblins-github-app}
    spec:
      vaultAuthRef: goblins
      type: kv-v2
      mount: kv
      path: goblins/github-app
      refreshAfter: 1m
      destination: {create: true, name: goblins-github-app, transformation: {excludeRaw: true}}
      rolloutRestartTargets: [{kind: Deployment, name: '{{ include "goblins.name" . }}'}]
  - apiVersion: secrets.hashicorp.com/v1beta1
    kind: VaultStaticSecret
    metadata: {name: goblins-agent}
    spec:
      vaultAuthRef: goblins
      type: kv-v2
      mount: kv
      path: goblins/agent
      refreshAfter: 1m
      destination: {create: true, name: goblins-agent, transformation: {excludeRaw: true}}
      rolloutRestartTargets: [{kind: Deployment, name: '{{ include "goblins.name" . }}'}]
```

Keep `excludeRaw`: without it the Secret also has a `_raw` key holding every value at once, which
`secrets.env` would put in the environment.

### Sealed Secrets

The values are encrypted for one Secret name and namespace, so they may be in Git and in the
release.

```yaml
# values: Sealed Secrets
secrets:
  env: [goblins-agent]
extraObjects:
  - apiVersion: bitnami.com/v1alpha1
    kind: SealedSecret
    metadata: {name: goblins-agent, namespace: goblins}
    spec:
      encryptedData:
        CLAUDE_CODE_OAUTH_TOKEN: AgBy8h...    # from kubeseal
      template: {metadata: {name: goblins-agent, namespace: goblins}}
```

### Secrets Store CSI driver

Secrets become files in the pod, and no Secret object exists. Here `goblins.yaml` uses
`webhook_secret_file: /run/secrets/vault/webhook-secret`.

```yaml
# values: Secrets Store CSI driver
extraVolumes:
  - name: vault
    csi:
      driver: secrets-store.csi.k8s.io
      readOnly: true
      volumeAttributes: {secretProviderClass: goblins}
extraVolumeMounts:
  - {name: vault, mountPath: /run/secrets/vault, readOnly: true}
extraObjects:
  - apiVersion: secrets-store.csi.x-k8s.io/v1
    kind: SecretProviderClass
    metadata: {name: goblins}
    spec:
      provider: vault
      parameters:
        vaultAddress: http://vault.vault:8200
        roleName: goblins
        objects: |
          - objectName: webhook-secret
            secretPath: kv/data/goblins/github-app
            secretKey: webhook-secret
          - objectName: key.pem
            secretPath: kv/data/goblins/github-app
            secretKey: private-key
```

### Vault Agent injector

The injector adds containers to the control plane's pod, which write files under `/vault/secrets`.
`podAnnotations` are not rendered with `tpl`, so Vault's templates are written as they are.

```yaml
# values: Vault Agent injector
podAnnotations:
  vault.hashicorp.com/agent-inject: "true"
  vault.hashicorp.com/role: goblins
  vault.hashicorp.com/agent-inject-secret-webhook-secret: kv/data/goblins/github-app
  vault.hashicorp.com/agent-inject-template-webhook-secret: |
    {{- with secret "kv/data/goblins/github-app" -}}
    {{ index .Data.data "webhook-secret" }}
    {{- end -}}
```

`goblins.yaml` then uses `webhook_secret_file: /vault/secrets/webhook-secret`.

### Before a secret exists

A pod naming a Secret that is missing, or a key of `secrets.envKeys` or `items` that is, waits and
starts by itself once the provider has made it. `kubectl -n goblins describe pod` says what it waits
for, such as `secret "goblins-github-app" not found`. `helm install --wait` waits with it, up to
its timeout.

### Rotation

Goblins reads its secrets once, when it starts, so a new value needs a restart. **A restart loses no
task**: state is in the database, and a job that was running starts again. On SQLite the control
plane is away for a few seconds, during which webhooks are refused; polling an event source catches
up.

| Provider | What restarts the control plane |
| --- | --- |
| Vault Secrets Operator | `rolloutRestartTargets`, as above |
| External Secrets Operator, Sealed Secrets, plain Secrets | [Reloader](https://github.com/stakater/Reloader), with `reloader.stakater.com/auto: "true"` in `deploymentAnnotations`. It watches the Secrets the Deployment names |
| CSI driver, Vault Agent injector | Nothing by itself: they renew the files (the driver only with `enableSecretRotation`), which are read at the next restart |
| Any | `kubectl -n goblins rollout restart deployment/goblins` |

Keep the old value valid until the restart is over. A pull secret needs none: the kubelet reads it
for each pull.

### The bundled PostgreSQL's password

`postgresql.auth.existingSecret` names a Secret holding the password, from any provider. The control
plane builds its DSN from it, so that Secret needs nothing else, and any character is fine.

```yaml
# values: bundled PostgreSQL
storage: {driver: postgres}
postgresql:
  enabled: true
  auth: {existingSecret: goblins-db, passwordKey: password}
```

Without it, the chart generates a password at the first install and reads it back afterwards. That
needs access to the cluster, so a render without any (`helm template`, `--dry-run=client`, Argo CD)
**is refused** rather than given another password at each run. The generated password is also kept
in the Helm release, which an `existingSecret` avoids.

To move an installed release to your own Secret, give it the password the database has now, from the
Secret `<release>-postgresql`. PostgreSQL reads the password only when it creates its data, so **a
new value in the Secret does not change it**. Don't let a provider rotate it alone: change both,
then restart the control plane.

```bash
kubectl -n goblins exec -it goblins-postgresql-0 -- psql -U goblins -c '\password goblins'
```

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
| A token instead | `oauth_token_env` on the agent, from [`secrets`](#secrets). It reaches agent pods as a Secret reference, never in the pod spec |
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
stays restricted, that every example of [Secrets](#secrets) renders, and that workloads get nothing
from them; it needs the `helm` binary. No test needs a cluster.

`make k3s-test` runs the integration tests on two throwaway k3s clusters in Docker, one of which
ignores network policies, and removes them. It takes about four minutes. The tests of the model
network change policies, so they only run there.

With a cluster of your own, `go test -tags kubernetes ./test/integration` runs the runtime suite,
confinement and services against it, given `GOBLINS_K8S_URL`, `GOBLINS_K8S_TOKEN_FILE`,
`GOBLINS_K8S_CA_FILE` and `GOBLINS_K8S_NAMESPACE` for the chart's control plane service account.
