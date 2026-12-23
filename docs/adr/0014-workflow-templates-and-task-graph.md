# ADR 0014: Workflow templates choose steps, and tasks can wait for each other

**Status:** proposed. Templates, dependencies, overlap control, profiles and fair scheduling are
implemented. Decomposition is designed here and **not built**: see "What remains".

**Context.** Issue #25 asks for workflows beyond one issue to one pull request, for tasks that depend
on each other, and for several projects in one installation, without letting any of it weaken a gate.
[ADR 0009](0009-blueprint-and-approval-profiles.md) says that a configurable graph must keep the gates
as fixed nodes. One person runs this, on their own subscription.

## Decision

### Templates select steps

A template is a name, a list of steps, a sentence or two of guidance for the agents, and optionally the
only paths a change may touch. The steps are a fixed set in a fixed order:

`plan`, `approve`, `implement`, `check`, `publish`, `review`

Only three selections mean something, so only three are accepted: all six, `plan` alone, or `review`
alone. A template that writes must therefore have every gate, and one that lacks a gate is refused at
startup with the names of the missing steps.

| Template | Steps | What differs |
| --- | --- | --- |
| `issue-to-draft` (default) | all | Nothing: this is the path there was before |
| `refactor` | all | Agents are told to keep behavior the same |
| `documentation` | all | Only documentation files may change |
| `investigation` | `plan` | Ends with a report on the ticket. Nothing is written |
| `pull-request-review` | `review` | The review of ADR 0005 and #81, reused as it is |

The check at startup is the first of three layers. The state machine never asks a template whether a
gate applies: a template can only make a task stop after planning. And each job handler rechecks the
approval, as it did before. So even a template that skipped the startup check cannot start an
implementation.

An operator picks the project's template, and may map ticket labels to others. A label is not a
permission: it starts nothing, and no template does more than the default.

### A dependency is declared by a person, on the ticket

`/goblins depends-on #12 #14` from someone who may approve designs, or from the operator, makes a task
wait. `/goblins depends-on none` clears it. Nothing is read from a ticket's text, and no model can
declare one.

- A task waits in a state of its own, `waiting-for-task`, before planning and before implementing.
- A dependency is met when its task is `completed`. If it fails or is cancelled, the tasks after it
  block, on the ticket and in a notification, and go on by themselves if it is run again and completes.
- Unknown tickets, a ticket without a task, a task depending on itself and cycles are refused, with a
  reply saying which. The store checks for cycles again in the transaction, so two commands at once
  cannot make one.
- The end of a task and the signal to those waiting for it are one transaction. There is no timer to
  miss, and a restart loses nothing.
- Among tasks that can start, the one with the longest chain of tasks behind it goes first.

### Two tasks do not change the same area at once

A design can name the files and directories it expects to change, and the person approving it sees them.
A task that starts implementing claims them until it is finished, which for a pull request means merged
or closed. A second task whose areas overlap waits. After each round, the paths really changed are added
to the claim. A task whose design names nothing is not held: its areas are not known.

`workflow.overlap: allow` turns this off for a project, and an operator's `/goblins resume` for a task.

### Profiles, and several projects

A profile is a named set of project settings: stages, policy, providers of checks and reviews,
workflow, and the capabilities it needs. It cannot name a tracker, an SCM or a repository, so the same
one works with any. A project names a profile and overrides what it wants.

Among projects at the same priority, the one running the fewest agents goes first, then the one served
least recently. Installations share nothing: each has its own database, volumes and accounts.

A project may depend on another project's tasks only if the operator lists that project. The waiting
task shows its reference and state, never its title, reason, areas or people. The answer about a
project that is not listed is the same whether it exists or not.

## Set aside

- **A workflow language**, with conditions, loops or steps of one's own. Every combination would need
  its own safety argument, and nobody has asked for one.
- **Reading dependencies from ticket text or tracker links.** Text can be written by strangers. Links
  need a new provider capability, and trackers do not say who made one.
- **Letting a design be proposed while the task waits.** It would be written against code about to change.
- **Locking areas only while an agent runs.** It is less intrusive, but both pull requests would then
  be open at once, and conflict.
- **Polling for finished dependencies.** The signal is stored with the transition instead.

## Choices the owner may want to change

1. **`stop_at_report` ends a task before its pull request is merged**, so the tasks after it start from
   a base without that change. Recommendation: keep it, as such a project asked for nothing after the
   report, and leave `stop_at_report` off where tasks depend on each other.
2. **Overlap control is on by default**, because the issue asks for it, though optional features here
   are usually off. Recommendation: keep it on. It only acts on areas a design names.
3. **Areas stay claimed until the pull request is merged or closed.** Recommendation: keep it. The
   alternative is to release them at the report and accept conflicts.
4. **Dependencies hold planning too.** Recommendation: keep it, to save usage on designs that age.
5. **Only the operator may override an overlap**, not everyone who may approve designs.
   Recommendation: keep it until it gets in the way.
6. **Decomposition: build it as below, or not at all?** Recommendation: build it as its own pull request.

## What remains: decomposition

It needs trackers to create tickets, which is the first thing Goblins would write that is not an answer
to someone. That is a provider contract change with its own review, so it is not in this change. No
configuration for it exists yet, and a planner has no way to propose subtasks. The design:

- Off by default. When on, the planner may add subtasks to its plan: a title, a text, and which earlier
  subtasks each one follows. Naming only earlier ones makes a cycle impossible.
- They are posted in full in a comment of their own. `/goblins split <hash>`, from someone who may
  approve designs, creates exactly those. Approving the design never does.
- Limits in code that configuration can only lower: 10 subtasks, 3 levels, one split per task. A
  subtask never has a higher priority than its parent, and the planner cannot ask for one.
- A new optional capability, `tracker.issues.create`, idempotent by key. A tracker without it refuses
  the setting at startup.
- Each subtask then has its own design and approval. The parent depends on all of them, and ends when
  they do.

## Consequences

- Existing tasks have no template, dependency or areas, and behave as before.
- A new kind of workflow that needs another order of steps is still new code, reviewed like any other.
- A long-open pull request can hold up others. They say so on their tickets.
