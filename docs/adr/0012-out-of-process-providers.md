# ADR 0012: Out-of-process providers over JSON-RPC on stdio

**Status:** accepted

**Context.** Adapters are compiled in (ADR 0003). A tracker or a paging system that only one
company uses should not need a fork of Goblins. A provider in a process of its own is also a new
place for credentials, and a new source of untrusted data, inside the control plane's trust
boundary. Issue #24 asks for a versioned protocol, for explicit permissions, and for nothing a
ticket or a repository says to be able to run a program.

**Decision.** Built-in Go adapters stay the default. A provider instance of `type: external` is a
program the operator names by absolute path. Goblins starts it and talks to it.

## Transport

JSON-RPC 2.0, one JSON message per line, on the program's standard input and output. Standard
error is its log. Only the orchestrator makes requests.

gRPC was the plan in `docs/providers.md`. It would add the largest dependency of the project, and
code generation, to what ADR 0001 keeps small. It would also need a socket to protect. A pipe is
private to the two processes, any language can speak it, and it closes when the orchestrator dies.

## Version negotiation

- The **protocol version** is one integer, and is not `core.ContractVersion`. The Go contracts can
  change without breaking a provider: the shim in `internal/providers/external` absorbs it.
- `initialize` is always the first message, and its `protocol_versions` and `protocol_version`
  fields never change shape. Goblins lists every version it speaks. The provider answers with the
  highest it shares, or with an `unsupported` error naming its own. With none in common, Goblins
  refuses to start, naming both sides.
- Within a version, changes are additive: new optional fields, methods and capabilities. Both
  sides ignore fields and notifications they do not know.
- A change that breaks a conforming provider needs a new version. Goblins then speaks the old and
  the new one for at least two minor releases, and warns at startup about providers on the old.

## Capabilities and permissions

The provider lists the kinds it serves and its capabilities, by the names of `core.Capability`.
The operator lists in `allow` those it may use. **What is effective is the intersection**, decided
in the orchestrator before anything is sent. An offered capability nobody allowed is logged at
startup and otherwise does not exist. So a tracker is read-only by default, and does not decide who
may approve a design until `tracker.permissions` is allowed.

`containers` lists the projects a tracker or event source serves. Nothing else is asked of it, and
an answer about anything else is refused.

## Which kinds

| Kind | External | Why |
| --- | --- | --- |
| `notification` | Yes | Only receives text |
| `tracker` | Yes | Facts and comments; permissions only if allowed |
| `event_source` | Yes, ticket events only | A tracker without one starts no task. It cannot report on pull requests, which belong to the SCM |
| `agent` | No | It gets the subscription login and has to enforce the tool policy of ADR 0004 inside a workload. A process beside the orchestrator would hold the login outside any sandbox |
| `scm` | No | It mints Git credentials and can merge |
| `runtime` | No | It is what enforces isolation, and refuses secrets in sandboxes (ADR 0008) |
| `review`, `validation` | No | They use a runtime handle, which would have to be exposed over the protocol, and validation is a gate |
| `environment` | No | It holds deployment credentials and leases |
| `knowledge` | No | Its text goes into prompts; nothing prevents it later |

The refused kinds fail at startup and point here. Unofficial agent harnesses (#80) need a design in
which the external side only describes a workload, and the orchestrator still runs it, with its own
trust, mounts and egress. That is later work, as are the other kinds.

## Errors

A provider's error carries a `kind`, one of `core.ErrorKind`, a message and an optional `retry_at`.
`quota_exhausted` and `cancelled` are not accepted, as they describe the orchestrator's own agents
and jobs. An unknown kind becomes `internal`. Failures of the process map as follows:

| Failure | Kind | Then |
| --- | --- | --- |
| No common version, wrong kind, bad configuration | `invalid` | Startup is refused |
| Exit during a call | `transient` | Restarted on the next call |
| No answer in time | `timeout` | Call cancelled; killed if it still does not answer |
| Malformed, unexpected or oversized output | `internal` | Killed, restarted on the next call |

All but the first are retried by the scheduler within its usual bound. Idempotency keys cover a call
that succeeded and whose answer was lost.

## Timeouts, cancellation, heartbeat

- Every call has a deadline: the caller's, or `timeout` (30 seconds by default), if sooner.
- On expiry or cancellation the caller returns at once and Goblins sends `cancel`. The provider has
  10 seconds to answer the abandoned call, whatever the answer. Otherwise it is considered stuck
  and killed.
- While no call is running, Goblins sends `ping` every 15 seconds and expects an answer within 10.
  During a call its deadline does that job, so a provider that handles one message at a time is
  valid.

## Streaming

A provider may send any part of a list before the final answer, as `partial` notifications naming
the call. This keeps messages small and is how long lists travel. A call accepts 10,000 items
and 32 MiB in total. Agent events would use the same mechanism.

## Process lifecycle

- Started when Goblins starts, because capabilities are needed to check the configuration, and also
  by `goblins doctor`. One process per configured instance, in its own process group.
- Restarted on demand after a failure, with a delay doubling from one second to one minute, during
  which calls fail at once. A restarted provider that no longer offers what it did is refused.
- Stopped by closing its input. After 5 seconds the process group is killed. A provider must exit
  when its input ends, which is also what happens if Goblins crashes.

## What a program gets, and what it is trusted with

- The path is absolute, and names a regular, executable file that not everyone can write, in a
  directory with the same property. It comes from the configuration file alone.
- Its environment is a default `PATH` plus the instance's `env`. Secrets named in `secrets`, and no
  others, go in `initialize`, not in the environment, where other processes could read them.
- On Linux, Goblins marks itself non-dumpable before starting one, so a program running as the same
  user cannot read the orchestrator's environment or memory through `/proc`.
- Its output is untrusted. A line is at most 8 MiB. Identifiers, sizes, containers, URLs and event
  types are checked. Event identities are prefixed with the instance's name, so it cannot hide another
  source's events. Error text and logs are cut, stripped of control characters and redacted.

**Consequences.**

- A provider can be written and released without touching Goblins, in any language.
- **This is not a sandbox.** The program runs as the orchestrator's user, on its host, and can read
  the files that user can, including the database and key files. Installing one is trusting its
  author, as with any package on that machine. An operator can confine it further by naming a
  sandboxing wrapper as the program.
- An external tracker is as trusted as a built-in one with what it is allowed: if it may report
  permissions, it can say that anyone may approve.
- The shipped container image has no shell or interpreter, so a provider there is a static binary
  added to a derived image or mounted read-only.
