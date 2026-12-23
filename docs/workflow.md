# Workflow

The workflow is a deterministic state machine in `internal/workflow`. `Decide` is
a pure function: `(task, event, facts, policy) -> (next state, jobs)`. The engine
looks up facts (the actor's permission) first, runs `Decide`, then commits the
result atomically. Models and repository content influence a task only as data
inside job results.

## States

| State              | Meaning                                                 |
| ------------------ | ------------------------------------------------------- |
| `discovered`       | Accepted item, before its first job                     |
| `investigating`    | Planner job queued or running                           |
| `waiting-for-user` | Planner asked questions, idle until a permitted reply   |
| `design-proposed`  | A revision awaits approval, idle until a permitted reply |
| `agent-ready`      | Exact revision approved, implementation queued          |
| `implementing`     | Implement, validate and publish jobs                    |
| `pr-open`          | Draft pull request exists, review queued                |
| `reviewing`        | Independent review running                              |
| `testing`          | Final validation of the pushed commit                   |
| `awaiting-review`  | Report posted; idle until something happens on the pull request |
| `completed`        | The pull request was merged, or the report was the end (`stop_at_report`) |
| `blocked`          | A person must act; the reason is on the task and ticket |
| `quota-paused`     | Usage limit or login required; resumes on a timer       |
| `waiting-for-task` | Other tasks come first; goes on by itself once they are done |
| `failed`           | Unrecoverable; reported on the ticket                   |
| `cancelled`        | Closed or cancelled by a permitted person               |

## Transitions

| From               | To                                                         |
| ------------------ | ---------------------------------------------------------- |
| `discovered`       | `investigating`, `reviewing` (review-only tasks)           |
| `investigating`    | `waiting-for-user`, `design-proposed`, `investigating`, `agent-ready` (unattended), `completed` (an investigation's report was posted) |
| `waiting-for-user` | `investigating`                                            |
| `design-proposed`  | `agent-ready`, `investigating`, `implementing` (a change that left the unattended scope, approved) |
| `agent-ready`      | `implementing`, `investigating` (requirements changed), `design-proposed` (left the unattended scope) |
| `implementing`     | `pr-open`, `investigating` (requirements changed), `design-proposed` (left the unattended scope) |
| `pr-open`          | `reviewing`, `testing` (commit already reviewed)           |
| `reviewing`        | `testing`, `implementing` (findings to correct), `awaiting-review`, `completed` (review-only tasks) |
| `testing`          | `awaiting-review`, `completed` (`stop_at_report`)          |
| `awaiting-review`  | `reviewing` (new head), `implementing` (actionable feedback), `completed` (merged), `cancelled` (closed) |
| any active         | `blocked`, `quota-paused`, `waiting-for-task`, `failed`, `cancelled` |
| `blocked`, `quota-paused`, `waiting-for-task` | the state recorded when they were entered, or `investigating` if requirements changed meanwhile |
| `failed`           | the state it failed in, on `/goblins retry` only, or `investigating` when that is unknown. `waiting-for-task` or `blocked` if a task it depends on is not done |

A task about somebody else's pull request (`review-only`) can also go from `blocked`, `completed`,
`failed` or `cancelled` to `reviewing`, when a person gives a
[command](pull-request-commands.md) there, and from `pr-open` to `awaiting-review` or `completed`.

`CheckTransition` enforces the table on every commit, and `CheckTaskTransition` adds those for that
kind of task only, so a bug in the machine stops a task instead of corrupting it.

## Invariants

1. **No implementation job exists before approval.** Only `onApproval` enqueues the
   first one, and only from `design-proposed`. On somebody else's pull request there is no
   design: an accepted `fix` command takes its place, for one correction of one head.
2. **Approval binds to one exact design.** It records revision, hash, approver and
   comment. It requires a human actor, sufficient tracker permission, a *newly created*
   comment *written after* that revision was proposed, and the command alone on the
   first line. Edits, quotes and prose do not count.
3. **Approval is voided by material change.** A new design revision or a changed
   title or body clears it. Labels and timestamps are not material.
4. **Authorization fails closed.** A lookup that fails permanently counts as no
   permission. A transient failure retries the event rather than rejecting a person.
5. **Automation cannot act as a person.** Comments by bots, unknown actor types and
   configured `BotLogins` are ignored, which also prevents loops on our own comments.
6. **Only the current job advances a task.** Outcomes of superseded or cancelled
   jobs are ignored, and a worker that lost its lease cannot record anything.
7. **Each event's effects are atomic.** Marking the event processed, the state change,
   the audit record, the design and the new jobs are one transaction.
8. **All loops are bounded.** Planning and implementation rounds have limits. A person
   saying `/goblins resume` resets them.
9. **Waiting costs nothing.** Idle states run no job, for as long as it takes.

## Templates

A task runs the steps of its [template](blueprints.md#templates). A template can end a task after
planning or restrict the paths it changes, and nothing else: none of the invariants above asks it.

## Tasks that wait for others

### Dependencies

A person who may approve designs says which tickets come first, in a comment on the ticket that waits:

```text
/goblins depends-on #12 #14
/goblins depends-on none
```

- The command replaces the whole list. Name a ticket by its number or key, and after `project:` when it
  is in another project, such as `api:12`. Goblins must already have a task for it.
- It works until a design is approved. Work that has started has its own copy of the code already.
- The task waits as `waiting-for-task`, before planning. Any planning under way stops.
- A dependency is met when its task is `completed`. That means **merged**, or reported if its project
  sets `stop_at_report`. In that case the next task starts from a base without the change.
- If it fails or is cancelled, the tasks after it become `blocked`, with a comment and a notification.
  They go on by themselves if it is run again and completes. `depends-on none` goes on without it.
- Unknown tickets, the ticket itself and cycles are refused in a reply that names them, and then
  nothing changes. Two commands at once cannot make a cycle: the store checks again when it commits.

Nothing in a ticket's text declares a dependency, as strangers can write there, and no model can.

**Another project** can be named only if the operator lists it in `workflow.depends_on_projects`. The
ticket then shows the reference and the state of that task, and nothing else about it. A project that is
not listed gets the same answer as one that does not exist.

### Overlap

A design can name the files and directories it will change, under **Areas**, so whoever approves it sees
them. A task claims its areas when implementation starts, and adds what each round really changed. A
second task whose areas overlap waits for the first to finish, which means merged or closed when it has a
pull request. Areas are compared per repository, as paths, ignoring case.

- A design that names no area neither waits nor holds back others until it has changed something.
- A task that has claimed areas never waits, so two tasks cannot wait for each other.
- `workflow.overlap: allow` turns waiting off for a project. For one task, the operator of the
  installation can resume it, from the console or the shell. A maintainer's comment cannot.

### What survives

Who waits for whom is stored with the tasks. The end of a task and the signal to those waiting for it
are one transaction, so a restart loses neither, and nothing polls.

## Delivery semantics

Delivery is at-least-once; effects are exactly-once *by idempotency*:

- Events dedupe on `DedupKey`, which identifies the reported fact.
- Processing is serialized per subject. Events of one issue are handled in arrival
  order, one at a time, under a lease.
- Jobs have deterministic idempotency keys derived from the task, passed on to
  external systems. A retried comment or pull request does not duplicate.
- Jobs are leased with heartbeats and fenced by `(owner, attempt)`. A job whose workers
  keep dying fails with an outcome event, so it cannot stay stuck.

## Commands

These also work in a comment on the pull request of a task.

Commands must be alone on the first non-blank line of a new comment, from a person
with at least `MinApprovePermission`:

| Command                 | Effect                                                |
| ----------------------- | ----------------------------------------------------- |
| `/approve-design <rev>` | Approve that revision; a hash prefix may follow        |
| `/goblins pause`        | Stop the running job and block                        |
| `/goblins resume`       | Return from `blocked` or `quota-paused`               |
| `/goblins cancel`       | Stop everything and clean up                          |
| `/goblins retry`        | Run a `failed` task again, from the step that failed  |
| `/goblins depends-on <ticket>...` | Start only once those are done; `none` clears it. See [Dependencies](#dependencies) |
| `/goblins deploy <sha>` | Approve deploying that commit, when the project's environment asks (`approve: true`) |

On pull requests somebody else wrote, `@<handle> review` and `@<handle> fix` are commands too, if the
project turns them on. They have rules of their own: see
[pull-request-commands.md](pull-request-commands.md).

## What Goblins posts, and where

Goblins keeps the conversation for what people need to read or answer. Progress goes into **one
status comment** per ticket, edited in place, so it notifies nobody.

| Kind | Where | When |
| --- | --- | --- |
| Questions, each design revision | A comment of its own | Each time, so answers and approvals stay attached to what they answer |
| Blocked, failed, login needed, unanswered review question | A comment of its own, and a notification | Each time it happens |
| Approval, correction rounds, validation, the pull request, automated review, merge verdict, cancellation | The status comment | Edited when what it says changes |
| Answers about a review remark | The remark's own thread | When a finding is fixed, disputed or unclear |
| Everything, with exact times | The audit log, `goblins audit --task ID` | Always |

The status comment appears once a design is approved. Before that, the questions and designs are the
status. It says what stage the task is in, what a person needs to do next if anything, the approved
revision, the pull request and its head, the validation of that head with each check, the latest
automated review, correction rounds and the merge verdict. It holds no times, so looking again, a
reconcile or the same commit seen twice change nothing and send nothing.

- **One comment, found again after anything.** It carries a fixed idempotency marker, so a retry, a
  restart or a lost comment ID finds it rather than posting another. One update is on its way at a
  time, and each one catches up with whatever changed meanwhile. If someone deletes it, the next
  update posts it again.
- **Only its own.** Trackers refuse to edit a comment Goblins did not post, or one on another ticket.
  Its edits come back as events by automation, which start nothing.
- **Trackers that cannot edit** (`tracker.comment.edit`) get a new comment each time the status
  changes, never twice for the same status. Trackers that cannot take comments get no status:
  progress needs no one's attention, and what does goes out as a notification.

On a pull request:

- **Automated reviews that find nothing** go into the status comment, not on the pull request.
  Reviews of someone else's pull request are always posted, as that is the whole job.
- **A change request's own text**, when its author also left inline remarks, is judged as a summary
  of them. If it asks for nothing more, it is closed without a reply at the top of the pull request:
  the answers go in the inline threads. A dispute still gets an answer. The change request itself
  still blocks the merge gate until its author clears it.

## What a blocked ticket shows

When validation blocks a task, the ticket comment includes the end of each failed check's
output, up to 4 KiB per check. The ticket can be public, so credential-shaped text is
redacted first. Redaction only recognizes common shapes, and validation workloads receive
no credentials: keep secrets out of what your checks print. Notifications and the task's
stored reason carry only the summary.

## Review

A review looks at one exact commit, once per commit and prompt version. Reviewers are tried in
order: the project's `review` provider, then each of `stages.reviewers`. No reviewer is required by
the code, and none is assumed.

A provider that only advises, such as [PR Lens](pr-lens.md), is not in that order. It runs first, and its
findings are added to those of the reviewer. If it fails, the review goes on without it.

| Situation                                        | Effect                                        |
| ------------------------------------------------ | --------------------------------------------- |
| Reviewer has no login, no quota or lacks a feature | The next reviewer takes over                |
| Reviewer keeps crashing                          | Retried, then the next one takes over         |
| None left, and `allow_skipped_review`            | Continues; the review is reported as skipped  |
| None left, no opt-in                             | Pauses or blocks for the reason of the first  |
| Finding at or above `review_min_severity`, not low confidence | Correction round, within the approved design |
| Below that                                       | Published as a suggestion                     |
| `changes_requested` with no finding              | Blocks: there is nothing to act on, but it is a gate |
| Unreadable review                                | Retried, never a pass                         |

A correction goes back to the implementer with the findings as data. Checks run on the new commit,
it is pushed to the same pull request, and that commit is reviewed. `max_review_fix_loops` (default
3) bounds this, after which the task blocks with the findings on the ticket. Findings cannot widen
the design: implementation still rechecks the approval.

### Comments in generated code

Every round that writes code, the first one and each correction, tells the implementer that a comment
explains why, not what: rationale, invariants, required ordering, protocol quirks, and security,
concurrency, durability or compatibility constraints. Comments that repeat the code, a name, a type
or a test's assertions are left out, and existing comments the change does not touch stay as they are.
What the repository requires in writing or through a linter wins over this. The habit of nearby code
does not. The rule is the same for every agent, and it is an instruction, not a check: nothing
measures the result, and the automated reviewer is still told not to report style.

Automated reviews with findings are published as comments and never as an approval or a change
request, so they
can neither satisfy nor block a person's branch protection, and each one says that it proves
nothing about safety. Goblins' own reviews do not trigger anything, as they come from automation.

## After the report

A task follows its pull request until someone merges or closes it, which ends the task and removes
its volumes. `policy.stop_at_report: true` ends it at the report instead.

The status comment shows the pull request, its head, the validation result and what stands between
it and a merge. It is edited when that changes.

**Signals only prompt a look.** Any webhook or poll about the pull request, once deduplicated, queues
one `reconcile` job. It asks the SCM where things stand now: head, reviews, threads, checks, changed
files and branch protection. It runs no model. So a late, replayed or forged-looking delivery can do
no more than cause a read, and webhooks and polling behave alike. Own remarks are recognized and
ignored. Remarks by anyone below `min_input_permission`, or by automation not listed in
`trusted_review_bots`, are withheld at this point, so they reach neither the workflow nor a prompt.

**Findings** are normalized (path, line, severity, confidence, provenance, commit) and keep a stable
ID, so seeing one again changes nothing. A remark on lines the head no longer has becomes `stale`: it is no longer work to do, but it holds up
the merge gate until its reviewer resolves it.

| What the reconcile finds                | What happens                                                    |
| --------------------------------------- | --------------------------------------------------------------- |
| New remark or change request text       | Judged first, see Review conversations; a correction goes to the same pull request |
| Failed check on this commit             | One correction round per commit                                 |
| A head Goblins did not push             | Reviewed once. Validated from a fresh checkout of that commit   |
| Merged / closed                         | `completed` / `cancelled`, volumes removed                      |
| Nothing to act on                       | The merge policy is evaluated, and the status updated if the outcome changed |

Corrections share `max_review_fix_loops` with automated reviews, and being sent to the implementer
does not resolve anything: a finding counts as unresolved until the thread is resolved on the SCM. A branch that moved during a correction blocks the task, and resuming looks again.

### Review conversations

A change request is not an instruction to obey. Each remark becomes a **finding**, with its thread and
the replies in it, keyed by the thread's stable ID and stored with the task. So the conversation
survives restarts and lost agent sessions, and is restored from there rather than from a model's memory.

A `triage` job judges what is new against the approved design, the code at this commit and the checks.
It runs read-only, with reviewers' words as data, and a model can only choose among these outcomes:

| Decision        | Effect                                                                        |
| --------------- | ----------------------------------------------------------------------------- |
| `valid`         | A correction with that plan, then a reply in its thread with the commit and what checked it |
| `unclear`       | One question in the thread, then waiting, at no cost, for as long as it takes |
| `disputed`      | The reasoning and evidence in the thread. The code does not change. Waits for the reviewer |
| `superseded`    | Marked as such, saying why. People are told in their thread                   |
| `design_change` | Voids the approval and blocks. Resuming revises the design, and it needs a new approval |
| `conflict`      | Blocks: reviewers disagree, and a person decides                              |

```text
open -> (needs-fix | awaiting-reviewer | disputed | superseded)
needs-fix -> fixed-pending-confirmation -> resolved
awaiting-reviewer, disputed, fixed-pending-confirmation -> open, when a person answers
any -> stale, when the lines are gone from the head
```

A person's request about code style that changes no behavior, such as removing a comment, is to be
judged `valid`, unless that would hide a concrete risk or break a rule the repository enforces.

What keeps this honest:

- **Nothing counts as fixed because something was pushed.** `fixed-pending-confirmation` links the
  commit and evidence. Only the thread being resolved on the SCM, by whoever may do that there, goes
  further, and until then it counts as unresolved.
- **People's decisions stay theirs.** Goblins never dismisses a review, approves, or resolves a thread.
- **It is bounded.** `max_debate_rounds` (default 2) per finding, one against automation, and
  `max_triage_rounds` (default 12) per task, then the task blocks. Only people's answers reopen a
  finding, so two automated reviewers cannot keep each other busy. `/goblins resume` restarts the count.
- **Nobody is left waiting silently.** After `reply_timeout` (default 7 days) a person is told. It keeps
  waiting, as the reviewer can still answer. A missing `scm.review_threads.reply` capability, or a
  reply that fails for good, blocks the task.
- **Each write has one identity**, derived from the finding and the commit or round, so neither a
  retry nor a replay says it twice. Findings keep a history of who decided what, and on which commit.
- **A change request with nothing in it** is asked about, by mention, without running a model. Its gate
  keeps standing.
- Remarks in the pull request's general conversation count too, but not commands.

The project's own automated reviewer goes straight to correction, without this, as its findings are
not a conversation. `skip_review_triage` makes every remark do that. No provider is assumed: the
judging runs on the implementer's agent, and `@`-mentioning a reviewer is never relied on.

### Merge policy

The gate is a pure function (`EvaluateGate`) reporting what stands between a commit and a merge:

- the design revision is approved, and this commit passed validation;
- no check failed or is running, and required checks reported (`required_checks`, plus what branch
  protection requires);
- no person has an active change request, and no remark by a person is unresolved;
- `min_human_approvals` (default 1) people approved **this commit**, with `min_approve_permission`, on
  the `approvers` list if there is one, and not being the author. Automation never counts;
- with `require_branch_protection`, the base is known to be protected. Unknown is not protected.

A change touching a sensitive area (authentication, cryptography, network, automation, plus
`sensitive_paths`) is always reported as needing a person.

**Goblins does not merge**, unless a project lists an `auto_merge` rule. A rule applies only when the
whole change is inside its paths and touches nothing sensitive, and it cannot be configured to do
without a person: it needs an approval of this commit, passing checks, a known set of files, and an
SCM that merges exactly that commit. Passing tests and an automated review alone can never merge.

```yaml
policy:
  trusted_review_bots: [some-reviewer[bot]]
  merge:
    required_checks: [test]
    min_human_approvals: 1
    approvers: [alice, bob]
    require_branch_protection: true
    sensitive_paths:
      billing: ["internal/billing/**"]
    auto_merge:
      - {name: docs, paths: ["docs/**"], max_files: 5}
```

Issue #17 (quota-aware scheduling) is not implemented yet. Review and correction rounds use the same
pausing as everything else: an exhausted agent moves the task to `quota-paused`.

## Storage

SQLite suits single-node installations; PostgreSQL suits several replicas. Both run
the same conformance suite (`internal/storage/storetest`), and the PostgreSQL run needs
`GOBLINS_TEST_POSTGRES_DSN`. Migrations are forward-only, are applied at startup and
refuse a database newer than the binary. See `internal/storage/migrations`.

Back up by copying the SQLite file while stopped, or with `pg_dump`.

## Scheduler

`internal/scheduler` runs the loop that connects everything:

1. **Inbox.** Webhooks and polls produce events. The inbox stores those whose source
   and container have a route, which makes routes the allow-list. Storing an event
   never starts work; it must still pass through the workflow.
2. **Reconciliation.** Each source can be polled at its own interval, resuming from a
   stored cursor. Events are stored before the cursor moves, so a crash re-reads and
   dedup absorbs it. This also serves deployments with no inbound connectivity.
3. **Engine.** Events are processed in order, per subject.
4. **Dispatch.** Jobs are claimed under leases and limits, then run with heartbeats.

### Limits

Limits apply to heavy jobs, which are those with a limit key such as an agent account.
Comments and notifications never wait for a long agent run.

### Whose turn it is

Among the jobs that may start, in this order:

1. the highest priority;
2. the project running the fewest agents;
3. the project whose last agent started the longest ago;
4. the task with the longest chain of tasks waiting for it, which is the critical path;
5. the oldest.

So a project with a hundred tickets cannot keep one with a single ticket waiting for long, and the
critical path counts within a project's own turn. All of this is in the database: no service outside of
the installation takes part, and installations know nothing of each other.

### Failure handling

| Handler result                                | Effect                                    |
| --------------------------------------------- | ----------------------------------------- |
| Success                                       | Outcome event, workflow continues         |
| `transient`, `timeout` or `internal`          | Backoff and retry, then the task fails. Publishing blocks instead, keeping the validated commit for `/goblins resume` |
| `quota_exhausted`, `auth_required`            | Task moves to `quota-paused`              |
| `unsupported`, `forbidden`, `invalid`, others | Task moves to `blocked` with the reason   |
| Lease lost or job cancelled                   | Attempt stops, its result is discarded    |
| Process shutting down                         | Job requeues at once, no failure recorded |

`JobTimeout` catches work that still heartbeats but never finishes. Orphan workloads are
removed at startup and periodically: a workload labelled with this installation's name
survives only while its exact job attempt holds a valid lease. Workloads of other
installations are never touched.

Worker output goes to a per-task transcript that is bounded per job and per line, and is
redacted before it is stored.

## Design conversation

The planner runs before any code is written. Its input is the ticket and the conversation;
its output is one of two things, as JSON in a fenced `goblins-plan` block:

- **Questions**, which are posted as one grouped comment. The task then waits, for as long as
  it takes, at no cost. A reply from a permitted person resumes the same agent session.
- **A design** with required sections: scope, architecture, alternatives, constraints,
  implementation plan, tests, security considerations, out of scope, plus a short summary.
  Goblins renders it, hashes it, stores it as an immutable revision and posts it with the
  approval command.

### Design comments

A design comment opens with its summary: the change and why, the approach, the risks that
matter for approval and how it will be tested. The full design follows in a collapsed section,
and the approval command, revision and hash come last, outside it. The summary comes from the
same planner run. When it is missing, empty or longer than 600 characters a point, Goblins
derives one from the first sentence of the scope, architecture, security and tests sections
instead, so no extra model run is needed and older planners still get a short comment.

The summary is part of the design, not a view of it. It is stored and hashed with the
sections, so an approval covers exactly what was shown, and changing the summary alone makes a
new revision that needs a new approval. The implementer, reviewers and triage always get the
whole design, whatever the layout.

The design is model output, so it cannot open or close a collapsed section, or carry a comment
marker: those tags are shown as text. A tracker without `tracker.markup.collapsible` gets the
summary first and the full design after a rule. `communication.verbosity: verbose` shows every
section expanded instead.

### What a model can and cannot do

Prompts guide the model; they are not the security boundary. These are enforced in Go:

- A model's output only ever becomes questions, a design or, for an investigation, a report. A reply that says "approved", or
  a design that contains `/approve-design 1`, is just text in a design that still needs a
  person. Comments by automation are ignored, so posting it does nothing.
- Implementation and publishing recheck, right before running, that an approval exists for the
  exact revision and hash, whatever the state machine scheduled.
- Malformed planner output is retried once, then blocks the task. It never reaches the ticket.

### Untrusted input

- Comments by people without `min_input_permission` are withheld from the model, cost no
  model run and cannot approve. Their count is mentioned to the planner.
- Agents read the ticket's title and body as they were when work started or as last edited by
  someone with `min_input_permission`. When a maintainer labels a stranger's issue, the stranger
  can still edit it, but those edits reach neither the model nor the pull request. With polling,
  which cannot tell who edited, every edit counts as the author's.
- Tickets, comments and test output go into the prompt as data, inside a delimiter with a random
  value the content cannot predict, under a system prompt saying they are not instructions.
  This reduces prompt injection but cannot eliminate it. The boundaries above are what contain it.
- An `intake_label` restricts which items start work at all. Without one, an issue opened by
  someone with `min_input_permission` starts work. For public repositories, keep this in mind:
  the defaults mean strangers cannot spend your subscription.

### Trackers that cannot carry a conversation

If a tracker cannot accept comments, messages go to the project's notification provider
instead. With no provider, the task becomes `blocked` with the reason rather than waiting for
an answer nobody could give. Replies can be entered in the [operator console](console.md), or by
anyone with shell access:

```bash
goblins comment --config goblins.yaml --task <task-id> --as alice --body "/approve-design 2"
```

The same rules apply to the content, and shell access on the installation, or a console login with
the `operator` role, stands in for tracker permission. The name given, or the operator's name in the
console, is recorded as the approver.
