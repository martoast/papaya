# 12. Review resolutions

Sol reviewed the plan (`reviews/sol-plan-review.md`) and the teams design
(`reviews/sol-teams-review.md`) and raised 14 blocking findings. This document
records the decision on each. **Where it disagrees with documents 01 to 11,
this document is right**, and the older text is to be brought in line by the
package that implements the change.

## Part 1: plan review

### R1. An approval must not be lost between "answered" and the agent

Problem: resolving a request in the database and writing the answer to the
agent are two steps. A crash between them leaves the card answered and the
agent waiting.

Decision: an **outbox**.

- Everything the hub sends to an agent (a turn, a steer, an answer, an
  interrupt, a mode change) is first a row in `outbox(id, thread_id, kind,
  line_json, redact_json, state, created_at, sent_seq)`, written in the same
  transaction as the state change that caused it.
- The row's `id` is the runner write id. A sender loop writes pending rows to
  the runner in order; the runner's `ack {id, seq}` marks the row `sent`. The
  runner ignores an id it has already applied, so re-sending after a crash is
  safe.
- If the agent process was replaced before delivery (exit, resume), the
  adapter decides per kind: an answer to a request the new process no longer
  lists is marked `undeliverable`, and the thread shows "Your answer did not
  reach the agent; it will ask again." Nothing is dropped silently.

**Every browser command carries `clientId`**, not only Send. The hub keeps a
receipt per (person, `clientId`) for 24 hours: the same id with the same
payload returns the first result; the same id with a different payload is
rejected as `conflict`.

### R2. Reconnect must not skip or reorder history

Problem: registering a subscriber before reading history lets a live event
arrive before the replay; coalesced whole-item updates published before they
are durable make "last sequence seen" ambiguous.

Decision: two kinds of frame, and a watermark.

- **`thread.event` is sent only for committed changes.** Its `seq` is the
  database sequence. This is the only thing a resume cursor refers to.
- **`thread.stream` carries text that is still streaming**: `{threadId,
  itemId, rev, text}`, no `seq`, never stored, never replayed. A browser that
  missed some simply shows the next one. When the block ends, a committed
  `thread.event` with the final item replaces it. After a hub crash the
  committed item wins.
- **Subscribe** takes the thread's lock, reads watermark `W` (its last
  committed sequence), registers the subscriber with an empty buffer, and
  releases the lock. It then sends either the replay `(afterSeq, W]` or a
  snapshot at `W`, then `thread.synced {seq: W}`, then the buffered live
  events with `seq > W`, in order. The browser applies only `seq` greater than
  its last.
- A cursor older than the pruned boundary gets a snapshot.
- History paging uses an opaque cursor over the total order `(pos, id)`. The
  store pages by that pair, never by `pos` alone.

### R3. One typed wire contract

- `request.respond` has `decision` (`allow`, `allow_session`, `deny`,
  `cancel`), `feedback`, `answers`. The separate `scope` field is removed.
- `thread.set` fields are `model`, `effort`, `permMode`, `title`, `name`,
  `pinned`.
- The commands are Go structs with validation in `internal/agent/wire.go`.
  An unknown field, a decision that does not fit the request's kind, or a
  missing `clientId` is rejected with a reason.
- Contract tests: (1) each recorded CLI session replayed through the adapter
  must produce frames that validate; (2) every fixture frame must validate;
  (3) every command the UI sends in a browser test must validate. The
  hand-written fixtures are replaced by generated ones as soon as the adapter
  can produce them.
- The first UI enables only: send, queue, stop and force stop, respond, and
  `thread.set` for model and permission mode.

### R4. What may be read from a machine

Problem: "any path named in an item" lets the agent's own output authorise a
file read.

Decision:

- A file fetch is allowed only for (a) an attachment of that thread, or (b) a
  path inside the thread's folder, its worktree, or its attachments
  directory.
- Containment is checked **on the machine at open time**: resolve the real
  path, then compare with the real roots. A symlink out of the root fails.
- The caller's scope is checked on every fetch.
- An image the agent read from outside those roots is shown as a path. It is
  shown as a picture only when its bytes came through the stream and the hub
  stored them as an attachment.

Confidentiality between two people who share one operating-system account on
a machine cannot be provided. See T3.

### R5. One size budget for inline images

- The browser compresses each image to at most **3.5 MB** (about 4.7 MB as
  base64).
- A message carries at most **20 MB of inline data after encoding**, envelope
  included, well under the 32 MB line cap.
- Images are inlined in the order attached until the budget is reached. The
  rest are sent as paths only, and their chips say "sent as file". This is
  decided before the message is accepted, never after.
- An upload that fails stays in the composer with Retry; Send is disabled
  until every chip is ready or removed.

### R6. A detached runner never closes busy or unknown work

The 60-minute "no I/O" close is removed. The runner closes an agent only when
the last hint it received was `idle_ok: true` and the idle time has passed
since. With the last hint false, or with no hint ever received, it never
closes on its own. The machine screen shows agents running detached and for
how long, with a stop button.

### R7. Review before merge

A contributor pushes a branch and names the commit. Sol reviews that exact
commit. Henry merges only an accepted commit. A new push, or an integration
that changes what was tested, needs another review. The definition of done in
Sol's plan review is adopted as written.

### Accepted "should" findings

- **Milestone 1 is an isolated pilot**, and gains two checks: a hub restart
  during active work, and one run on a second machine. Sol's manual
  acceptance steps are the test.
- **Before the pilot, the UI leaves out** steering, the effort picker and
  list virtualization. Bounded history and immediate first text are enough.
- **Latency budgets** on the named test setup: under 150 ms from Send to
  visible feedback (p95); under 500 ms from the runner receiving the first
  text to the browser painting it (p95), with model latency measured
  separately. The paragraph filter's first release is immediate: the 400 ms
  spacing applies from the second release on.
- **Next after the pilot**: pasting a screenshot, attaching one ordinary file,
  and read-only "what changed" for a turn move ahead of the rest of Phase 2.

## Part 2: teams and security

### T1. A program on a machine must not be able to act as the person

Problem: Papaya identifies a caller by the tailnet machine the request comes
from. An agent running on that machine can call the same API with the same
identity, so it could approve its own permission request.

Decision, in two steps:

1. **Node roles (v1).** Each tailnet machine is marked `person` or `worker`
   in settings. A request from a `worker` machine can never: answer an
   approval or a plan, raise a permission mode, grant "always allow", change
   team or machine settings, or share a thread. Machines that run agents
   default to `worker`. All state-changing HTTP calls and the chat socket
   require an allowed browser Origin.
2. **Person sessions (before any machine is both).** On a machine that is
   both a person's desktop and an agent host, the role alone cannot tell
   them apart. Authority-bearing actions there require a session created with
   a passkey (a fingerprint or security-key touch), which a program cannot
   perform. The session is short-lived and bound to the browser.

Stated limit: an agent running as the same operating-system user as the
person's browser can still drive that browser. Papaya cannot prevent that;
the setup screen says so, and recommends that approvals be given from a
device that runs no agents (a phone).

Each approval is bound to its request, the exact action shown, the run, and
the policy version at the time. A changed action needs a new approval.

### T2. Every id is resolved to its owner on the server

A request id, item id, attachment id, run id, output subscription or history
cursor is looked up to its thread, owner and machine, and the specific action
is checked, before any read or write. Snapshots, replays, live fan-out, the
sidebar and file fetches go through the same check. An object the caller may
not see does not exist as far as they can tell. Tests cover mixed ids (a
permitted thread with another thread's item), foreign cursors, and host
aliases, as owner, admin and unrelated teammate.

### T3. One owner per machine account

- A machine account (machine plus SSH user) used for chat belongs to **one
  owner**. The first owner to start a chat thread there claims it; another
  owner needs a different account on that machine.
- On a machine a teammate controls, the admin does not run privileged
  threads, import sessions, or send private attachments. The admin can mark a
  machine `trusted` to lift this, and the setup screen explains what that
  means.
- Promised nowhere: secrecy from someone with a shell on the same account, or
  from the machine's administrator.

### T4. No bearer token for agent tools: they go through the runner

This replaces the per-thread HTTP token in 05.

- The agent's Papaya tools are an MCP server it starts as a local command:
  `papaya-runner mcp --thread <id>`, speaking MCP over stdio.
- That command connects to the thread's runner socket. The runner forwards
  each call to the hub over the SSH channel the hub already holds, tagged
  with the thread.
- There is no token to steal or log, nothing listens on the network, and it
  works the same on machines reached by plain SSH. `/mcp` over HTTP is not
  built in v1.
- The hub authorises each call by thread, tool and target against current
  policy. A call from thread A can only wait on, read or reply to messages A
  is a party to.

To verify in Phase 0b: `mcp_set_servers` (or `--mcp-config`) with a stdio
server.

### T5. Agent messaging stays inside one owner in v1

No send, steer, read, answer, stop or wake between agents of different
owners, in either direction, including from the admin's agents. Within one
owner the grants are explicit per thread and are checked on replies and wakes
as well as sends.

Later, as a designed feature (Sol's "ask a teammate's agent"): the receiving
person sees a request with sender, purpose, proposed inputs and expected
output, edits or declines it, and the work runs as a new, least-privilege
run with only the selected material. Returning results needs consent too.

This means the reviewer agent on a teammate's machine keeps working through
pushed files for now. See "Decisions for the owner" below.

### T6. The server decides what is an approval

What counts as authority-bearing is decided from the stored request kind and
current policy, never from what the client says: tool permissions, leaving
plan mode, raising a permission mode, and any "always allow". Only a person
may answer those. `papaya_answer` reaches genuine questions only. Resolution
uses the outbox of R1, so there is exactly one answer and it is reconciled
after a restart.

### T7. Revocation is a barrier, not a hint

Removing a teammate, a machine grant, or a machine sets a new policy version.
From that moment:

- every side-effecting action and every outgoing frame is checked against the
  new version, including ones already queued for a socket;
- affected subscriptions and tool waits are closed; unsent frames for them
  are discarded;
- queued runs and undelivered agent messages from revoked parties are
  cancelled; pending approvals they could answer are re-routed;
- active runs on a revoked machine are stopped where the machine honours it.

Tests race a revocation against sends and deliveries, and repeat after a hub
restart.

### Accepted "should": disclosure and audit, in v1

- Before a teammate starts a chat, the screen says who else can see and
  operate it.
- Anything an admin does in a teammate's thread is attributed in the
  timeline.
- An append-only `audit` table records privileged reads, every mutation,
  approval outcomes and grant changes: actor, role, action, target, outcome,
  policy version. No message text, tool arguments or secrets. The affected
  teammate can read the entries about their own threads.

### Product roadmap for several people (adopted from Sol)

| Feature | When |
|---|---|
| Approval routing with exact action and origin; "waiting for an approver" for others | v1 |
| Audit trail | v1 |
| Shared threads with separate read, contribute, execute, approve, manage grants | later |
| Handoff of a thread to a teammate (summary, chosen files, new linked thread) | later |
| Presence and typing | later |
| Ask a teammate's agent for help, with consent on the way in and out | later |
| Overnight activity feed | later |
| Silent cross-owner execution, or any agent approving anything | never |

## Changes to the frozen contract

Made by Henry on `chat`, announced to the team:

1. `internal/agent/wire.go`: typed browser commands with `clientId` and
   validation; the `thread.stream` frame; `request.respond` without `scope`;
   `thread.set` fields.
2. `internal/store/store.go`: `outbox` operations, command receipts, paging
   by `(pos, id)`, `audit` append and read, machine-account ownership, policy
   version.
3. `internal/runner/protocol.go`: MCP frames between runner and hub
   (`mcp_call {id, thread, payload}` and `mcp_result {id, payload}`); the idle
   rule of R6 (no detached timeout).
4. `internal/agent/types.go`: node role and person-session fields on the
   caller; `undeliverable` request state; attachment `inline` flag.

## Decisions for the owner

1. **The reviewer on a teammate's machine stays outside agent messaging in
   v1** (T5). It is the safe reading of "super secure", and it means the full
   five-agent setup in the README is reached in two steps: same-owner agents
   first, cross-owner with a consent step after.
2. **Mark machines as person or worker** (T1). The machines that run agents
   become workers and cannot approve. Approving from a phone is the
   recommended setup; passkeys cover a desktop that also runs agents.

## Part 3: second round

The reviewer checked Parts 1 and 2 (`reviews/sol-resolutions-check.md`) and
accepted R3, R5, R7, T2 and T5. For the nine still open, the decisions below
complete the earlier ones.

### R1 (completed). What an acknowledgement means, and unknown outcomes

- The runner's order for one write is fixed: append the line to its log and
  flush it to disk; then write it to the agent's stdin; then send `ack`.
  **An ack means: durably logged and fully written to that process's stdin.**
  It does not mean the agent acted on it.
- Every write names its recipient: `{id, line, proc}` where `proc` is the
  agent process instance the hub believes is running (a counter the runner
  increments each time it starts the agent, reported in `hello` and `state`).
  The runner refuses a write for another instance with `err stale_process`.
- The log line for a write records `{id, proc, state: "logged"}` and, after
  the stdin write completes, a second line `{id, state: "written"}`. Write-id
  dedupe reads both back after a runner restart.
- Outbox states: `pending`, `sent` (acked), `undeliverable` (refused as
  stale, or the process ended while the row was still pending), and
  **`unknown`**: the runner logged the line but there is no "written" record
  and the process has since ended or the runner restarted.
- **An `unknown` or `undeliverable` side effect is never re-sent to a new
  process automatically.** The thread shows it ("Your approval may not have
  reached the agent"), and reconciliation uses what the new process reports:
  a resumed agent that lists the request as pending gets a fresh card; one
  that does not, the request is closed as stale.
- Tests cover a crash at each boundary: before log, after log, mid-write,
  after write before ack, after ack before the hub records it.

### R2 (completed). A consistent snapshot, the history call, and the overlay

- A subscribe reads the watermark `W` and the snapshot **in one read
  transaction**, so the projection is exactly the state at `W`.
- The catch-up buffer for live events is bounded (256 events or 2 MB). If it
  overflows before `synced`, the subscribe restarts from a new snapshot.
- History: `GET /api/threads/{id}/history?cursor=<opaque>&limit=<n≤100>` →
  `{items, nextCursor}`. The cursor is produced by the hub, encodes thread id
  and `(pos, id)`, and is rejected for any other thread.
- Stream overlay rules in the browser: a `thread.stream` frame is applied
  only if no committed item with that id exists and its `rev` is higher than
  the last seen; a committed item removes the overlay for its id for good;
  every overlay is discarded on reconnect and on `thread.snapshot`.

### R4 (completed). Open first, then check what was opened

- A file is fetched by the runner (`papaya-runner fetch`), not by a shell
  script: it opens the path with no-follow on the final component, then
  resolves the opened descriptor's real path (`/proc/self/fd` on Linux,
  `F_GETPATH` on macOS) and checks **that** against the real path of the
  allowed root. It serves only regular files. Where neither mechanism exists
  the fetch is refused.
- The allowed roots for a thread are fixed when the thread is created: its
  folder (or worktree) and its attachments directory, stored on the hub. An
  agent cannot widen them.
- Live output tails use the same call, with one extra root: the agent's own
  task-output directory for that session.
- Test: swap a file for a symlink between check and read; the fetch must fail
  or serve the original.

### R6 (completed). Idle eligibility is a state the runner owns

- The runner keeps `eligible` (bool) and `since`. `idle_ok: true` sets it;
  **any write accepted from the hub, and any line from the agent, clears
  it** before that write or line is processed. Only a new `idle_ok: true`
  sets it again.
- Close and accept-write are serialized by one lock: a write that arrives
  while a close is in progress gets `err closing`, and the hub starts a new
  runner.
- Tests with a fake clock: a disconnect between `idle_ok` and a dispatch; an
  agent that speaks after a true hint; a write racing the close.

### T1 (completed). Enrolment, and no approvals from mixed machines yet

- A machine acts as a person's device only if **enrolled**: an admin, from an
  already enrolled device, adds its stable tailnet node id. Unknown machines,
  and any machine that hosts a Papaya agent, are workers. The first device is
  enrolled at setup, from the sign-in link flow.
- Worker denial is checked on every authority-bearing HTTP route and socket
  command: approvals, plans, raising a mode **including a switch into full
  access or the use of a thread already in it by a new sender**, "always
  allow", team, roles, sharing, enrolment.
- A role change or session expiry takes effect on open sockets through the
  revocation barrier (T7).
- **Machines that are both a desk and an agent host cannot approve in v1.**
  Approvals come from an enrolled device that runs no agents (in practice a
  phone or a laptop). Passkey sessions alone are not enough there, as the
  reviewer notes: a program that can drive the browser can use the session.
  Approval from such machines waits for action-bound verification (a passkey
  touch per approval, naming the action) and is a later feature.
- Person sessions on enrolled devices: a short-lived, Secure, HttpOnly,
  SameSite cookie bound to the node id, minted only for a verified Origin.

Consequence for the owner's setup: the desktop that also runs an agent shows
approval cards but answers them from the phone, until action-bound passkeys
exist. This is stated on the setup screen.

### T3 (completed). The account claim covers terminals too

- The claim is on the canonical machine id and the **effective OS identity**
  (resolved by running `id -u` there once, so two names for one account are
  one claim). It is taken atomically (a unique row), and it covers every way
  Papaya executes there: chat threads and terminal tabs alike. A second owner
  asking for the same identity is refused with the reason.
- Existing terminal tabs at the time the feature ships seed the claims.
- A teammate-controlled machine is `untrusted` by default. The restrictions
  (no admin privileged threads, no imports, no private attachments) are
  enforced at launch, resume, import and attachment delivery.
- On a trusted shared machine the runner checks its own directories are mode
  700 and owned by the effective user before starting, and refuses otherwise.

### T4 (completed). The tool channel is inherited, not found

- The agent's tool server is not reached through a path anyone can open. The
  runner creates a connected socket pair before starting the agent and passes
  one end to the agent's process environment as an inherited descriptor;
  `papaya-runner mcp --fd N` speaks MCP over it. There is no listening socket
  for tools, so another thread under the same user cannot connect and claim
  to be this one.
- The hub binds every tool call to the verified machine, the attach
  connection, the runner instance, the thread and the writer generation. The
  thread id is taken from that binding, never from the call.
- Tool calls and runner control are separate frame kinds with separate
  handling; a tool call can never produce a control operation.
- At most 8 tool calls in flight per thread, each with a deadline. On detach
  or restart, in-flight calls fail with a clear error; **a call that changes
  something is never retried by the runner or hub**, only by the agent with
  the same `requestKey`.
- Where the inherited descriptor cannot be arranged for an agent kind, that
  kind gets no Papaya tools.
- Phase 0b verifies with the real CLI: a stdio MCP server discovered through
  `mcp_set_servers`, one round trip.

### T6 (completed). One decision transaction

Answering a request is a single transaction that reads the stored request
(kind, pending state, the exact action shown, run and process instance) and
the current policy version, checks the caller against them, writes the
resolution, the audit row and the outbox row. Policy is checked again when
the outbox row is handed to the runner. A request that is stale, cancelled or
whose delivery is `unknown` shows that state on its card.

### T7 (completed). The order of a revocation

1. The policy change and the new version are committed.
2. A hub-wide generation counter is raised in memory before the commit
   returns; socket writers and runner writers compare it at the moment of
   hand-off, after their own checks, so a check made under the old version
   cannot deliver.
3. Cancellations for affected queued work are written as durable rows in the
   same transaction as step 1 and re-applied on restart or reattach until
   confirmed.
4. Work started by a removed person is stopped even where the machine is
   still granted to someone else. What already crossed the boundary (a frame
   delivered, a command run) is not recalled; the audit shows it.

Role changes go through the same path.

## Orchestration (document 13)

The reviewer's findings on agents that start agents
(`reviews/sol-orchestration-review.md`) are accepted in full and override
document 13 where they differ:

- The six open questions are decided as the reviewer answered them: a running
  team changes by an approved **revision**; a member settles when its
  deliverable is recorded; **every start is approved** in the first release;
  policy is enforced on **effects across the tree**, not by audit; budgets
  are starts, concurrency, wall time and turns; a person may brief a member
  directly and the lead is told.
- A proposal is resolved on the hub to stable machine, account and workspace
  ids and explicit allowed operations, as the intersection of the lead's
  grant, the member's role and the machine's policy. A configuration the
  adapter cannot constrain is refused, including unmanaged terminal bridges.
- Writers cannot merge. Merge, publish and export are protected operations
  checked at the destination, and a review approval binds the exact revision.
- Capacity and cumulative starts and turns are reserved atomically per tree
  and account before provisioning; failed attempts count; deadlines are
  enforced by the runner as well as the hub.
- A team proposal is allowed only inside an explicit human request to
  orchestrate for the current task. Briefs, context and templates are shown
  exactly as transmitted, with provenance; templates carry no grant.
- Team state lives apart from the lead. If the lead is lost, starts and wakes
  freeze. Stop cancels queued starts and stops every descendant, and
  unreachable members stay listed until confirmed stopped.
- An approval is for one immutable revision, single use, time-bounded, from an
  enrolled person device, with at most one pending card per task.
- **First release**: one supervised helper on an allowed machine. **Then** a
  single card for a fixed same-owner team on two trusted machines: the
  existing lead, one bounded implementer, one read-only reviewer. Nothing of
  this is in the first chat pilot, and none of it is built until approval
  identity (T1), runner identity (T4), durable delivery (R1) and revocation
  (T7) are implemented and accepted.

## Part 4: third round

The reviewer accepted R2, T1, T6 and the orchestration decisions after Part 3
(`reviews/resolutions-round-two.md`) and left six open. These complete them.

### R1 (final). Three records, and a process identity that never repeats

- **Process identity** is a string, `<runner start id>.<n>`: a random id the
  runner creates each time the runner itself starts, plus a counter for agent
  starts within it. It cannot repeat after a runner restart.
- A runner log line carries its own kind. `runner.Line` gains `ID` (the write
  id, on hub lines) and `Proc` (the process instance the line belongs to),
  and the runner's own lines are typed events:

  | Record | Meaning |
  |---|---|
  | hub line with `ID`, `Proc` | **logged**: the hub's intent, durably recorded. Nothing has reached the agent yet. |
  | runner event `written {id, proc}` | the whole line was written to that process's stdin. Flushed to disk **before** the ack is sent. |
  | runner event `write_failed {id, proc, error}` | the write to stdin failed or was partial. |
  | runner event `start {proc}`, `exit {proc, reason, code}` | process lifecycle. |

- **Replay rule.** A hub line alone changes nothing an agent would have seen.
  Its effect (a request resolved, a turn opened, an interrupt in force) is
  applied at its `written` event. A hub line with no `written` and no
  `write_failed` whose process has exited is **unknown**.
- **A partial write retires the stream.** If a write to stdin fails or is
  short, the agent's input is in an undefined state: the runner records
  `write_failed`, stops that process, and records `exit`. Nothing more is
  written to it. The thread resumes in a new process, and every hub line of
  the old one without a `written` record is unknown or undeliverable.

### R4 (final). Roots pinned by identity, and no blocking opens

- When a thread is created the hub records each allowed root's device and
  inode, read on the machine. A fetch opens the root, compares device and
  inode with the pinned values, and refuses if they differ: replacing an
  approved directory with a link to another does not move the root.
- The target is opened relative to that root descriptor, confined beneath it
  (`openat2` with `RESOLVE_BENEATH` on Linux; a component-by-component
  no-follow walk elsewhere), with non-blocking mode so a FIFO or device
  cannot hang the open. It is then checked to be a regular file, and the
  bytes are served from that same descriptor.
- Tests: target swapped for a link, root swapped for a link, a FIFO and a
  device node as targets.

### R6 (final). An idle hint names what it saw

`idle_ok` carries `{v, proc, seq}`: the process the hub means and the last
log sequence the hub had applied when it decided. The runner accepts
`v: true` only when `proc` is the running process and `seq` equals its own
last sequence. Anything else is stale and ignored. A hint decided before
later activity can therefore never re-enable closing.

### T3 (final). Conflicts that already exist, and what is checked

- If, when this ships, two owners already have terminal tabs on one effective
  OS identity, that machine account is marked **shared**. Terminals keep
  working. Chat is refused there for everyone until the admin assigns the
  account to one owner, and the screen says why.
- Before starting an agent the runner checks that its state directory, the
  thread's attachments directory and the agent's config directory are owned
  by the effective user and not writable by group or others, and that the
  project folder is owned by the effective user. It refuses otherwise and
  names the path.
- Changing a machine's SSH user, or reassigning its account, drops the claim;
  the identity is resolved again on the machine before a new one is taken.

### T4 (final). What tool isolation is, and is not

The inherited-descriptor idea in Part 3 is withdrawn: the agent starts its
tool server as its own child and does not pass extra descriptors to it, and
no mechanism confines a channel to one process among several running as the
same user (they can read each other's memory).

- **The security boundary for agent tools is the owner's account on the
  machine, not the thread.** The hub authorises every tool call against what
  that owner may do. Per-thread access levels (read, message, control) are a
  guard against mistakes and are audited; they are not a defence against
  another process of the same user, and the documents say so.
- A member that must be held to less than its owner's access (the read-only
  reviewer of [13](13-orchestration.md)) runs under a separate OS account or
  on another machine. The hub refuses a proposal that relies on per-thread
  limits for that.
- Mechanics: `papaya-runner mcp --thread <id>` connects to the thread's
  runner socket (directory mode 700, socket mode 600) and presents a random
  per-process token that the runner generated at agent start and handed to
  the tool server through its launch environment. This keeps threads from
  crossing by accident and binds calls to one agent process; the token dies
  with the process.
- The hub binds each call to the verified machine, attach connection, runner
  start id, process identity and writer generation; calls from a superseded
  generation or an ended process are refused.
- Phase 0b: a real CLI round trip through a stdio tool server.

### T7 (final). One gate

A hub-wide read-write lock is the single synchronization boundary.

- Every authorise-then-hand-off (a frame placed on a socket's queue, a line
  handed to a runner writer, a run started) holds the **read** side across
  both the check and the hand-off.
- A policy change takes the **write** side for: the database commit
  (including the durable cancellation rows), the in-memory publication of the
  new policy, and the marking of affected subscriptions and queued work.
- Linearization point: the acquisition of the write side. Work handed off
  before it happened under the old policy and is not recalled; nothing is
  handed off under the old policy after it.

## Part 5: fourth round

Accepted after Part 4 (`reviews/resolutions-round-three.md`): R6, and T4 at
the account boundary. Four remain; these complete them.

### R1 (order). The log is in causal order

- The runner holds one append lock across **writing a line to the agent's
  stdin and appending its `written` record**. The reader of the agent's
  output can read at any time but cannot append to the log while that lock is
  held. An agent cannot answer a line it has not fully received, so every
  agent line produced because of a hub line is appended after that line's
  `written` record. The log is therefore in causal order, and a consumer that
  applies it in sequence needs no reconciliation.
- The adapter still refuses to be confused by a log that breaks this (a
  runner bug, a damaged file): an agent line that ends a turn or settles a
  request while the hub line it presupposes has no `written` record makes
  the adapter mark that hub line delivered first, in that order, and record a
  `log order` notice on the thread. Nothing is lost and nothing is reopened.
- The runner's tests include an agent that answers as fast as possible; the
  adapter's tests include the three out-of-order cases the reviewer names
  (an early result, an early question completion, an early steer receipt).

### R4 (classify before opening)

The target is classified without opening it for I/O: the runner opens its
parent directory beneath the pinned root, takes `fstatat` with no-follow on
the last component, and proceeds only if it is a regular file. It then opens
that name with no-follow and compares the opened descriptor's device and
inode with what `fstatat` returned; a mismatch (the name was swapped between
the two calls) is refused. Bytes are read from that descriptor. A FIFO,
device, socket or directory is never opened. Where the platform cannot do
this, the fetch is refused.

### T3 (private storage, and what reassignment does)

- **Private means unreadable too.** The runner's state directory, the
  thread's attachments directory and the agent's config directory must be
  owned by the effective user with no permission bits for group or others
  (mode 700 for directories, 600 for files it creates), and every ancestor
  up to the home directory must not be writable by group or others. The
  runner checks before each agent start and refuses, naming the path.
- **Reassigning an account ends the old owner's use of it**, in this order:
  the hub stops every agent of the old owner on that account and waits for
  the runners to confirm; closes the old owner's terminal tabs there;
  invalidates the old claim. The new claim is accepted only after the admin
  has chosen, on the same screen, what happens to what is left on disk:
  delete the old owner's Papaya state and attachments there, or keep them
  (with a statement that the new owner will be able to read them). Agent
  transcripts under the account's own config directory belong to the account
  and are named in that statement.
- A **shared** label (two owners already on one identity) refuses chat and
  says so; it does not claim to end the access those owners already have
  through their terminals, and the screen says that too.

### T7 (the last cancellable point)

The gate of Part 4 covers placing work on a queue. Work can still sit in a
queue when a revocation arrives. So:

- Every queued frame and every queued runner write carries the policy version
  it was authorised under and the principal it is for.
- **The last cancellable point is the dequeue**: the socket's writer and the
  runner's writer each take the read side of the gate when they take an item
  from their queue, compare its policy version with the current one, and if
  it is older re-run the authorisation for that item. An item that no longer
  passes is dropped (a frame) or marked cancelled in the outbox (a runner
  write). Only then is it handed to the network.
- An item already handed to the network before the write side was taken
  happened before the revocation.
- Test: a writer stalled on a full socket with a prefilled queue, a
  revocation, then the writer released: nothing queued for the revoked
  principal is sent.

## Interface checklist (document 14)

The reviewer's findings on the checklist
(`reviews/interface-checklist-review.md`) are accepted. They amend document
14 as follows.

- **Send and attachments (13, 14, 16).** Send is disabled until every
  attachment is uploaded or removed (R5 wins over "uploads finish
  afterwards"). On a valid Send, the composer clearing and the optimistic row
  appear in the same paint. On a confirmed rejection, the submitted text and
  attachments return to the composer without overwriting what was typed
  since. On a disconnect with delivery unknown, the pending message stays
  visible and is reconciled by its command receipt before a resend is
  offered. The 500 ms budget is measured from the first text **at the
  runner** to paint; the test names its workload, sampling and how clocks are
  correlated.
- **Type-to-focus (17 to 20).** A key is forwarded to the composer only in
  the active chat when nothing else has a claim on it: no focused control,
  terminal, dialog or editor; no modifier shortcut; no text composition in
  progress; no selection being extended. Space and Enter on a focused control
  act on that control. Controls beside the composer keep the caret when
  clicked, stay reachable by keyboard, and show focus. If the control that
  opened a dialog is gone when it closes, focus goes to the composer.
- **Scroll (23).** Placing a new turn 24 px from the top applies only in
  follow mode, and is clamped when the content is too short to scroll that
  far. Follow mode means within 48 px of the end of the timeline's own scroll
  container. When the person has scrolled away, the line they are reading
  stays put through incoming content, loading of earlier turns, and resize.
- **Animation scope (1 to 3, 5).** Rules 1 to 3 govern the application's own
  interface. Background scenes are the stated exception and have their own
  rule: paused when the document is hidden, and still under reduced motion.
  "Navigation" in rule 5 is a committed change of thread or view; the two
  animation frames after it are tested.
- **Observable triggers (8 to 10, 15, 22, 25).** The 400 ms delay applies to
  transient operation states; permission requests and failures appear at
  once. The 500 ms guard after a stop starts when the stop result is
  accepted, and duplicate commands are also rejected by receipt. The 400 ms
  tooltip window starts when the previous tooltip closed, and applies to
  keyboard focus as well. A row that needs the person is never muted, and its
  state is shown with a label as well as a colour.
- **Added to the definition of done for interface packages:** a keyboard-only
  pass and a screen-reader pass through send, approve, deny and stop;
  readable contrast in receded rows; a usable layout at 200% zoom; a
  non-gesture alternative to every swipe and hover; streaming that does not
  re-announce unchanged text; touch targets of 44 × 44 CSS px that do not
  overlap at a narrow width.

## Part 6: fifth round

Accepted after Part 5 (`reviews/resolutions-round-four.md`): T7, the
interface checklist, and the Phase 0b transport evidence. Three design items
and one integration rule remain.

### R1 (bounded writes). A stalled write cannot stall the runner

- A write to the agent's stdin has a deadline (default 30 s; the descriptor
  is non-blocking and the runner waits for writability with a timeout). When
  the deadline passes the write is treated as failed: `write_failed` is
  recorded and that process is stopped.
- **Stop never waits for the append lock.** Stopping a process is: signal the
  process group, then close the runner's end of its stdin. Closing it makes a
  blocked write return at once, which releases the append lock. The stop path
  takes no lock that a write can hold.
- So the append lock is held only for a bounded time, and reading the agent's
  output (which continues during a write, into memory) can never be starved
  for longer than that.
- The adapter's fallback for a log out of order treats a hub line as
  delivered only on proof tied to that exact line: a delivery receipt or a
  result naming the message, or the tool result of the tool a pending request
  was about. A result does not prove answers logged during the turn arrived;
  those stay undelivered and their outcome unknown. A line that cannot be
  placed is left out and noted.

### R4 (a metadata handle, then the same object)

- On Linux the runner opens the target with `O_PATH | O_NOFOLLOW` beneath the
  pinned root. This yields a handle to the object without opening it for I/O:
  no device is touched, no FIFO can block. It takes `fstat` on that handle
  and continues only for a regular file. It then obtains a readable
  descriptor **for that same object** by opening `/proc/self/fd/<handle>`,
  which does not look the name up again, and confirms device and inode match.
  Bytes are read from that descriptor.
- Where this is not available (macOS has no equivalent), fetch and live tails
  are refused on that platform, and the interface says previews are not
  available for that machine. The agent's own output still arrives through
  the stream.
- Test: a target swapped for a device node between classification and open
  is never opened for I/O (the test device records opens).

### T3 (reassignment is a durable, resumable transition)

Reassigning a machine account is a row with a state, advanced in order and
resumed after a hub restart:

1. `closing`: written first. From this moment **new execution on that
   account is refused for everyone**, the old owner and the intended new one,
   chat and terminals alike.
2. The hub stops every agent of the old owner there and ends their terminal
   sessions (the tab is closed **and** its tmux session is killed, so nothing
   runnable is left). Each stop must be confirmed by the machine.
3. If a stop cannot be confirmed (the machine is unreachable), the transition
   stays in `closing`. Reassignment does not proceed; the screen shows what
   is still unconfirmed and offers to retry.
4. `drained`: the admin's choice about data left on disk is applied.
5. `assigned`: the new claim is created and execution is allowed for the new
   owner only.

### Papaya's own tool requests are answered by the hub, narrowly

A permission request for a tool is answered automatically only when all of
these hold; otherwise it is an ordinary approval card for a person:

- the tool belongs to the server registration the hub itself installed for
  that agent process (the registration is remembered by process identity; a
  server that merely has a similar name, or was added by the agent or by a
  project file, does not qualify);
- the process identity on the request is the running one;
- the tool is on the allow list for Papaya's tools;
- the hub's policy, checked at that moment, allows this thread to make this
  call against this target.

The automatic answer covers only "may this tool be called". Anything that is
a human decision (starting a team, changing access, approvals of other
agents' requests) still goes to an enrolled person (T1), and policy is
checked again when the call itself arrives. Tests: a look-alike
registration, a stale process, a denied target, and a revocation between the
permission request and the call.
