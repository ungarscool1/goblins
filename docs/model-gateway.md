# Model gateway

`goblins model-gateway` is a small process that holds model API keys, so that the agents using
them never do. An agent run gets a short-lived **run token** instead. The gateway checks each
request, replaces the token with the key, and forwards to one fixed provider.
[ADR 0010](adr/0010-opencode-credential-gateway.md) explains why.

> **No agent uses the gateway yet.** It is part of OpenCode support (#80). You can run it, with the
> network that makes it the only thing a run reaches, and build the [image](opencode.md) that will
> use it, but Goblins cannot start that image yet. It has only been tested against a fake provider.

> **Set a spending cap at your provider.** It is the only financial guarantee. The gateway's own
> limit, `max_run_tokens`, is best effort: see [Limits](#limits).

## Running it

```bash
goblins model-gateway --config gateway.yaml
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--config` | none, required | The gateway's own configuration file |
| `--listen` | `0.0.0.0:8080` | Where runs send requests |
| `--canary-listen` | `0.0.0.0:8081` | The canary port, described below |

Run one replica only, since usage is counted in memory. It speaks plain HTTP to agents, and HTTPS to
providers.

**The canary port** accepts connections and closes them. The network policy of runs forbids them to
reach it, so one that can connect to it knows its policy is not in force. If this port fails, the
gateway stops.

### With Compose

It needs Docker Engine 28 or later. The gateway's files go in `deploy/compose/gateway`, which the
orchestrator does not mount. Never put a provider key in `secrets`, which it does.

```bash
mkdir -p gateway && cp gateway.example.yaml gateway/gateway.yaml
```

```bash
openssl rand -hex 32 > gateway/run-token-key
```

Edit `gateway/gateway.yaml`, put the provider's key in `gateway/provider-key`, and make both keys
readable by user 65532 only, as in the [quickstart](quickstart.md). Then add `COMPOSE_PROFILES=model`
to `.env`, set `model_gateway` and `model_network` in `goblins.yaml`
([docker-runtime.md](docker-runtime.md#the-model-network)), and run `docker compose up -d`.
`goblins doctor` says `model network ready`.

The gateway has a fixed address, `10.213.80.2`, so that no run is left talking to another container
after a restart. Set `GOBLINS_MODEL_PREFIX` if those addresses are taken, and read
[what to do](docker-runtime.md#the-gateways-address) if you started the gateway before it had one.

### On Kubernetes

```yaml
# values: model gateway
modelGateway:
  enabled: true
  config: |
    run_token_key_file: /run/secrets/run-token/key
    upstreams:
      hosted:
        base_url: https://api.example.com/v1
        api_key_file: /run/secrets/provider/key
        models: [some-model]
  runTokenKey: {name: goblins-run-token}     # a Secret with the key run-token-key
  secrets:
    files:
      provider: {name: goblins-provider-key, items: {api-key: key}}
```

`modelGateway.secrets`, `podAnnotations`, `serviceAccount.annotations`, `deploymentAnnotations`,
`extraVolumes` and `extraVolumeMounts` work as those of the control plane do, so its
[examples for each secret provider](kubernetes.md#secrets) apply. An injector that needs a service
account token also needs `modelGateway.serviceAccount.automountToken: true`.

The gateway runs in the release namespace, with an identity of its own. Neither workloads nor the
control plane's role can read its Secrets, and the chart refuses to give the control plane a Secret
named in `modelGateway.secrets`. If you replace `config`, the chart's `goblins.yaml`, set
`model_gateway` and `model_gateway_namespace` in it ([kubernetes.md](kubernetes.md#the-model-network)).

## Configuration

The file is separate from `goblins.yaml`, and the orchestrator never reads it. Unknown fields are
refused, and all problems are reported at startup.

```yaml
# gateway.yaml. Names are examples.
run_token_key_file: /run/secrets/run-token-key
upstreams:
  hosted:
    base_url: https://api.example.com/v1
    api_key_file: /run/secrets/provider-key
    models: [some-model]
  local:
    base_url: http://llm.internal:8000/v1
    allow_private: true
    models: [local-model]
```

| Field | Meaning |
| --- | --- |
| `run_token_key_file` | The key that signs run tokens, shared with the orchestrator only. At least 32 random characters, such as from `openssl rand -hex 32` |
| `base_url` | The provider's endpoint. The gateway adds `/chat/completions` |
| `api_key_file`, `api_key_env` | Where the key is: a file, or an environment variable. Set one, or neither for a server without a key. A key written in this file is refused |
| `models` | The only models that may be asked for, by exact name |
| `allow_private` | Accept private, loopback and link-local addresses, and plain HTTP. Off by default |

Restart the gateway to change anything. This ends the runs in progress, as described below.

Without `allow_private`, a name that resolves to a private address is refused, even if it also has
public ones. The gateway connects to the address it checked, verifies certificates, follows no
redirects and ignores `HTTPS_PROXY`.

## What it accepts

OpenAI Chat Completions, streamed or not, at `POST /v1/chat/completions`. The run token goes in
`Authorization: Bearer`. No other header the client sends reaches the provider.

It refuses:

- **Other paths, methods and models.** A model must be both in the token and in `models`.
- **Tools the provider runs**, such as web search or remote MCP servers. Only `function` tools pass,
  which the agent runs itself, and only with the fields the API defines.
- **Links to content**, such as an image URL. The provider would fetch them, which could carry data
  out. Images and files must be inline, as `data:` URLs, and a JSON schema may not name another
  document. It may not have a remote `$id` either, since that changes what its own references point
  to. A link in plain text is fine.
- **Several answers** (`n` above 1).
- **Anything it does not know**, at any depth: parameters, message fields, content types, reasoning
  options, and values of another form than expected. They could do any of the above under another
  name, or replace the prompt template of a local server. The error names the parameter or field. If
  a provider needs one, it has to be added to `internal/gateway`.
- **Bodies over 8 MiB**, or with duplicate JSON names.

## Run tokens

The orchestrator will sign one per run, using `internal/runtoken`. A token names the run, one
upstream, its models, an expiry, and three limits. It is refused if:

- it is altered, or signed with another key;
- it has expired, or is dated in the future. Clocks may differ by 5 seconds;
- it was signed before the gateway started, or in its first 5 seconds. Counts are lost in a restart,
  so an older token would get its whole limit again. `/healthz` answers 503 during those seconds.

## Limits

| Limit in the token | Effect |
| --- | --- |
| `max_in_flight` | Requests of one run with the provider at once. Four more wait, for up to two minutes. The rest get a 503 |
| `max_output_tokens` | The highest output limit per request. A higher one is lowered, a missing one is set |
| `max_run_tokens` | Input and output tokens of the whole run. Required for an upstream with a key |

Before forwarding, the gateway reserves the request's size divided by three, plus its output limit. If
that does not fit in what is left of `max_run_tokens`, the request gets a 402. When the answer ends, the
usage the provider reports replaces the reservation. **The whole reservation stays counted** if the
provider reports no usage, answers with an error, or the exchange is cut, including by the client.
Only a request that never left the gateway is taken off again.

**Choose `max_run_tokens` as if a run could use three times as much.** The input estimate is one token
per 3 bytes, while dense text can cost up to one per byte. When usage is reported, that error lasts
only while a request is in flight. When it is not, the error stays, on every such request. A hostile
run can cause that by hanging up each time, and so reach about three times its limit.

`max_run_tokens` can also be exceeded:

- by whatever the provider reports late, wrongly or not at all, such as hidden reasoning tokens;
- if the provider ignores the name the output limit was sent under. The gateway keeps the client's
  choice of `max_tokens` or `max_completion_tokens`, and sets `max_tokens` if there is neither;
- by reasoning that the provider counts apart from the answer. A reasoning budget in the request is
  lowered to its output limit, but not reserved on top of it. Levels such as `high` have no number.

Inline images count by their size, which is usually far more than the provider counts, until the real
usage is known.

## Usage of a run

`GET /goblins/v1/usage`, with a run's token, returns what that run used:

```json
{"run": "task-1-plan-1", "upstream": "hosted", "requests": 3,
 "input_tokens": 5200, "cached_input_tokens": 1000, "output_tokens": 640,
 "unreported_tokens": 0, "used_tokens": 5840, "reserved_tokens": 0,
 "max_run_tokens": 400000, "limit_reached": false}
```

`unreported_tokens` are the reservations that stayed counted. `limit_reached` says that a request was
refused because of `max_run_tokens`. `upstream_error` appears if the provider refused the last request,
with its `status`, and its `code` and `retry_at` if it gave them. Counts are kept for a day after the
run's last token expires. An expired token cannot read them, but a new one for the same run can.

## Errors and logs

Errors have the shape of the OpenAI API, with one of these codes, or the provider's own:

| Status | Code | Cause |
| --- | --- | --- |
| 400 | `invalid_json`, `parameter_not_allowed`, `message_not_allowed`, `tool_not_allowed`, `remote_content`, ... | A request it does not accept |
| 401 | `run_token_rejected` | See [Run tokens](#run-tokens) |
| 402 | `run_token_limit` | `max_run_tokens` is reached |
| 403 | `model_not_allowed`, `upstream_not_allowed`, `limit_required` | The token does not allow this |
| 413 | `request_too_large` | |
| 502 | `upstream_unreachable`, `upstream_invalid_reply`, `upstream_unexpected` | The log has the reason |
| 503 | `too_many_requests_in_flight` | Never a 429, so that a 429 is always the provider's |

The provider's own errors keep their status and text, without the key. For a 401 or 403 the text is
replaced, since providers often show part of the key there.

The key is also replaced by `[REDACTED]` in successful answers, in values and in member names, however
JSON escapes it. This protects against a provider that repeats the key by accident, not against a
hostile one. It misses a key that is cut into parts, split over several stream events, or encoded
again, as in base64 or an escape inside the JSON text of tool call arguments.

Each stream event must be one JSON value on one `data:` line, or `[DONE]`. Comments such as
`: keep-alive` and the `event`, `id` and `retry` fields pass. Any other line, which could hide a key,
ends the stream as cut off, and the run's reservation stays counted.

Each request is logged with its run, upstream, model, status, duration and token counts. Headers,
bodies, keys and tokens are never logged.
