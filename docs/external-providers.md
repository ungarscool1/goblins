# External providers

A provider can be a program of its own, in any language, that Goblins starts and talks to over its
standard input and output. Nothing in Goblins has to be rebuilt. Built-in adapters stay the default:
use this for a system only you have. The reasons behind the design are in
[ADR 0012](adr/0012-out-of-process-providers.md).

Notifications, trackers and event sources can be external. Agents, source control, runtimes,
reviews, validations, environments and knowledge sources cannot yet, and are refused at startup.

## Installing one

```yaml
trackers:
  tickets:
    type: external
    options:
      command: /usr/local/libexec/goblins/file-provider   # absolute, never looked up in PATH
      args: []
      settings: {file: /srv/tickets.json}                 # passed on to the provider
      containers: [OPS]                                   # the only projects it is asked about
      allow: [tracker.comment.write, tracker.comment.edit, tracker.permissions]
event_sources:
  tickets:
    type: external
    options:
      command: /usr/local/libexec/goblins/file-provider
      settings: {file: /srv/tickets.json}
      containers: [OPS]
      allow: [events.poll, events.webhook]
      secrets: [{name: WEBHOOK_SECRET, env: TICKETS_WEBHOOK_SECRET}]
```

| Option | Meaning |
| --- | --- |
| `command`, `args` | The program. It must be an executable file that not every user of the machine can replace |
| `settings` | Anything the provider documents. Inline secrets are refused, as everywhere |
| `secrets` | What to hand over: a `name`, and `env` (a variable of Goblins) or `file`. At least 4 characters |
| `allow` | Capabilities it may use, of those it offers. **None by default**, so a tracker only reads |
| `containers` | Required for trackers and event sources |
| `agents` | Trackers only: the only agents its tickets may reach, as for Jira |
| `env` | Its environment, besides a default `PATH`. It inherits nothing, proxy settings included |
| `timeout`, `start_timeout` | Longest call (30s) and longest start (10s), up to 10 minutes |

| Capability | Lets the provider |
| --- | --- |
| `tracker.comment.write`, `tracker.comment.edit` | Post comments, and edit its own |
| `tracker.labels`, `tracker.transitions` | Change labels and statuses |
| `tracker.permissions` | **Say who may approve designs** |
| `tracker.markup.collapsible` | Receive comments with HTML `<details>` |
| `events.poll`, `events.webhook` | Report ticket events. Set the project's `poll_interval` for polling |

`goblins doctor` starts every configured provider a project uses, and says what is wrong with it.

**Only install programs you trust.** A provider runs as the user Goblins runs as, so it can read that
user's files, the database included. To confine one, make `command` a sandboxing wrapper such as
`/usr/bin/bwrap`, with the program in `args`.

The Goblins image contains no shell and no interpreter. Add a static binary in an image of your own:

```dockerfile
FROM goblins:dev
COPY --chmod=0755 file-provider /usr/local/libexec/goblins/file-provider
```

## Writing one in Go

[`examples/external-provider`](../examples/external-provider) is complete, and a module of its own. The
SDK, `github.com/ungarscool1/goblins/sdk/provider`, handles the protocol:

```go
func main() {
	provider.Main(provider.Provider{Name: "pager", Version: "1.0.0", Open: open})
}

func open(_ context.Context, in protocol.InitializeParams) (provider.Handlers, error) {
	var s struct{ URL string `json:"url"` }
	if err := provider.DecodeSettings(in, &s); err != nil {
		return provider.Handlers{}, err
	}
	p := pager{url: s.URL, token: in.Secrets["TOKEN"]}
	return provider.Handlers{Kinds: []string{protocol.KindNotification}, Notify: p.send}, nil
}
```

What a correct provider does, whatever its language:

- **Effects are idempotent.** Jobs are retried, and an answer can be lost. The same
  `idempotency_key` must leave one comment or one notification.
- **Events are identified by their fact.** A webhook, its redelivery and a poll reporting the same
  thing carry the same `dedup_key`.
- **Webhooks are authenticated first.** Answer `unauthorized` for one that is not genuine.
- **Permissions fail closed.** Answer `none`, or an error, for anyone you are not sure of.
- **`own` is exact.** Set it on comments this integration posted, and no other. Set an actor's `type`
  to `human` only for people: only they can approve.
- **Error messages can end up on a ticket.** Keep secrets out of them.

## The protocol

Version 1. JSON-RPC 2.0, one message per line, UTF-8, no line breaks inside a message. Standard output
carries nothing else. Standard error is free text, which Goblins logs. The types are in
[`sdk/protocol`](../sdk/protocol).

```text
> {"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocol_versions":[1],"kind":"tracker",
   "instance":"tickets","settings":{"file":"/srv/tickets.json"},"secrets":{},"containers":["OPS"],
   "allowed":["tracker.permissions"]}}
< {"jsonrpc":"2.0","id":1,"result":{"protocol_version":1,"name":"file-provider","version":"1.0.0",
   "kinds":["tracker"],"capabilities":["tracker.permissions"]}}
> {"jsonrpc":"2.0","id":2,"method":"tracker.get_issue","params":{"issue":{"container":"OPS","id":"9"}}}
< {"jsonrpc":"2.0","id":2,"error":{"code":-32000,"message":"no such ticket","data":{"kind":"not_found"}}}
```

(Wrapped here for reading: each is one line.)

| Method | Parameters | Result |
| --- | --- | --- |
| `initialize` | above | above |
| `ping` | none | `{}` |
| `notification.notify` | `idempotency_key`, `project`, `subject`, `severity`, `title`, `body` | `{}` |
| `tracker.get_issue` | `issue` | an issue |
| `tracker.list_issues` | `container`, `updated_since`, `open_only`, `limit` | list of issues |
| `tracker.list_comments` | `issue`, `since` | list of comments, oldest first |
| `tracker.post_comment` | `issue`, `idempotency_key`, `body` | the comment |
| `tracker.update_comment` | the same and `comment_id` | the comment. `forbidden` for someone else's |
| `tracker.actor_permission` | `issue`, `actor` | `permission`: `none`, `read`, `triage`, `write`, `admin` |
| `tracker.set_labels` | `issue`, `add`, `remove` | `{}` |
| `tracker.transition` | `issue`, `status` | `{}` |
| `events.poll` | `container`, `cursor`, `since` | list of events, and `next_cursor` |
| `events.webhook` | `headers`, `body` in base64 | list of events, possibly empty |

A list is `{"items": [...]}`. Any part of it can be sent before, in order, as
`{"jsonrpc":"2.0","method":"partial","params":{"id":2,"items":[...]}}`.

Goblins also sends `{"jsonrpc":"2.0","method":"cancel","params":{"id":2}}`, which has no answer of its
own. The call it names must still be answered within 10 seconds, with anything.

**Errors.** `data.kind` is one of `invalid`, `not_found`, `conflict`, `unauthorized`, `forbidden`,
`unsupported`, `transient`, `auth_required`, `rate_limited`, `timeout` and `internal`. `transient`,
`timeout` and `internal` are retried. `rate_limited` and `auth_required` pause the task, and
`data.retry_at`, at most a day ahead, says until when. The others stop it and ask a person.

**Limits.** Read messages of up to 16 MiB. Send none over 8 MiB, and no list over 10,000 items or 32 MiB.
A title has at most 4 KiB, a body 1 MiB, an identifier 256 bytes. Goblins refuses an answer over one of
these rather than cutting it.

**Lifecycle.** Exit when standard input ends: after 5 seconds the process is killed. Up to 16 calls run
at once. Handling them one at a time is fine if they are quick, since a call's timeout includes
waiting. When idle, answer `ping` within 10 seconds.

## When it fails

| Message | Meaning |
| --- | --- |
| `speaks protocol versions [2], and this Goblins speaks [1]` | Install matching releases |
| `stopped unexpectedly, with exit status 3` | It crashed. Its last words are in Goblins' log |
| `did not answer tracker.get_issue within 30s` | It, or what it calls, is slow. Raise `timeout` |
| `did not stop … when asked` or `did not answer a ping` | It hung, and was killed |
| `its output is not JSON-RPC` | It prints to standard output. Send that to standard error |
| `failed and restarts in 8s` | It keeps failing; the reason follows |

A provider that stopped is started again by the next call, after a delay that doubles from one second
to one minute.

## Versions and compatibility

- The protocol version is separate from the Go contracts and from Goblins' own version.
- Version 1 only grows: new optional fields, methods and capabilities. **Ignore fields and
  notifications you do not know**, and answer `unsupported`, or JSON-RPC's `-32601`, to unknown methods.
- A breaking change makes version 2. Goblins will then offer both for at least two minor releases,
  and warn at startup about providers still on version 1. A provider can support both in the
  same way, by answering `initialize` with the highest version it shares.
- Go providers get new versions by updating the SDK.

## Testing yours

The suites in `internal/providers/contract` define correct behavior, and also run against external
providers. In a checkout of Goblins, `internal/providers/external/conformance_test.go` shows how: point
`command` at your program, and tell the harness how to create a ticket in your system.
