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
