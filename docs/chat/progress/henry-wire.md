# Wiring the pilot (branch `chat-wire`)

The final wiring of chat in `cmd/papaya`, and the end-to-end proof through
the hub's real HTTP routes and chat socket. Built on the combined branch
(B7 fifth revision, B8, the runner client, the runner, the store, the fake
agent, packaging). Nothing here is pushed.

## Task 0: the failing forced-stop case

`test/chatflow/process_test.go` `TestGracefulStopIgnoredThenForce` asserted
that `run.interrupt` with `force` is refused (`require.False(t, ack.OK)`).
B8 made the manager carry it out, so the assertion failed. **The test's
expectation was outdated; no component bug.** The manager's forced stop
fenced the process, stopped it through the attached runner connection, and
ended the run interrupted on the first try.

The case now reads: a graceful stop through the runner client (SIGINT, then
SIGTERM after the runner's wait) does not end an agent started with
`--hang-stop` within 2 s; `run.interrupt` with `force` through the manager is
acknowledged with the run's id; the run ends `interrupted`; the agent, its
process group and the runner are gone; the forced stop's item is completed
with `{By, Forced, Done}`; the next message starts a second process with
`--resume` and completes. The graceful stop is the runner's, not the
manager's, because the manager's graceful stop is an agent-level interrupt
request: the fake answers it as a script mismatch and exits, which is not
"ignoring" it.

Observation, not fixed: when a graceful stop is pending and a forced stop
follows, the runner's exit record says `reason: "exit"` (code -1), not
`"killed"`: `cmd/papaya-runner/daemon.go` `markStoppingLocked` keeps the
first stop's label. Nothing in the hub reads that reason; the test asserts
the code instead and says why.

## What is wired, and where

| Piece | Where |
|---|---|
| The one wiring | `internal/chatwire` (`Open`, `Chat.Start`, `Chat.Close`), called by `cmd/papaya` `enableChat` and by `test/chatflow` |
| Store | SQLite at `<state>/chat/papaya.db`, state dir as trusted root; migrations run in `Open` |
| Runner client | `runner.NewSSHClient` with `Acquirer` backed by `Chat.DialTarget` and **no pool**; `ExpectedVersion` = `version.Version`; binaries from `runnerbin.DirProvider(cfg.RunnerBinDir)` |
| Account resolver | `chatwire.accounts`: `SSHClient.ResolveEffectiveIdentityOn` (new) runs `id -u` fresh on the connection `DialTarget` checked; the claim key is the verified identity (`node:<id>` / `ssh:<key>@<addr>`) and the base-10 uid. Given only when `cfg.ChatPilot == single-person`; otherwise the hub's refusing default stays |
| Runner binaries at creation | `httpapi.ChatOptions.Prepare` (new, `TargetPreparer`), asked on the same checked connection after the account resolves and before any claim or write; `chatwire.preparer` calls `SSHClient.BinaryAvailableOn` (new): the right runner version is there, or the provider has a binary for `uname -s`/`-m`; else 503 "chat cannot run on <machine>: ..." |
| Adapter | the Claude adapter wrapped in `pilotAdapter`: starts in the thread's mode, auto unless chosen (11.7; `threads.CreateThread` stores auto for an empty mode), and refuses to launch plan mode (the hub already refuses plan at creation and `thread.set`) |
| Manager | real store, adapter, runner client, `Chat.Visible`, `Chat.CommitGate`, the chat's clock |
| Start-up order | `Open` (store, migrations, client, manager, Chat), then `Start`: `EnableChat` (seeds start-up verification: approvals paused, no dial for work until each recorded machine answers), stranded-claim check, then `Manager.Resume`; all before `srv.Serve` |
| Shutdown order | `srv.Shutdown` (stop accepting), then `chatwire.Chat.Close`: chat sockets and verifier, then `Manager.Close` (runners keep running), then the store; then the terminal hub and the pool |
| Chat off | `enableChat` returns a nil `*chatwire.Chat`: no store file, no routes, no runner client |

Removed: `httpapi.OpenChat` and the stand-in `unavailableRunners` (a second
construction path that nothing uses now), with the one test that covered the
stand-in (`TestTheUnavailableRunnerClientRefusesEverything`).

## Store contract

**No contract change.** I kept the journal-based recovery for a claim whose
creation fails (`chat_claims.go`). An atomic "claim on the batch that creates
the thread" needs the thread row, its announcement and the claim in one
transaction: a new `Store` method in SQLite and memstore, a change to the
manager's accepted creation path (which today creates the row, then commits
the announcement, and deletes the row if that fails), and every test that
intercepts the announcement's `CommitBatch`. A claim on the announcement batch
alone is not enough: a crash between the row and the announcement would leave
a thread with no claim, which is worse than a journalled stranded claim held
by the requester. Too large for this candidate.

## End-to-end cases (`test/chatflow/hub_test.go`, `hub_env_test.go`)

The hub is built as `cmd/papaya` builds it (`httpapi.New` with a real
terminal hub, `EnableSetup`, `chatwire.Open` + `Start`), served by httptest.
The machine is `test/harness`'s SSH server with real exec behind a real
`sshx.Pool`; papaya-runner is the real binary, installed by the hub from a
runner-binaries directory laid out like the release image; the fake agent
replaces `claude`. Simulated: the tailnet (WhoIs by the loopback address the
client binds: the phone is 127.0.0.2, the workstation 127.0.0.3; the
machine's identity for verification and for each connection's endpoint).
Every test kills what it started (from `meta.json`); a failure dumps the last
40 frames of each socket, the runner log tail and the last commands run on
the machine.

| # | Test | Result | Proves | Pilot gate |
|---|---|---|---|---|
| 1 | `TestHubFirstRun` | passes | operator code, enrol (PUT), the open socket's hello moves enrol to confirm, mint (POST) with the real cookie (HttpOnly, Secure, SameSite=Strict, Path=/), a new socket says here; creation on `node:<id>`, mode auto, claimed under identity + real uid; user item, streamed prefixes, final answer, run completed in socket order; the hub installed its own binary; **every SSH handshake was followed by the endpoint check** (handshakes = checks = dials) | real verified runner binding; browser-to-hub enrolment and session cookie |
| 2+3 | `TestHubApprovalOverTheSocket` | passes | the request frame arrives; from the worker (`other_device`) and from the enrolled phone without a session (`confirm`): `forbidden`, request still pending with no answer, outbox and event sequence unchanged, nothing reached the runner; the session's allow: answer logged once, the fake's continuation after it, request resolved by Robin, run completed; a second answer: `already_answered`, `by` Robin | approval; causal writes (answer logged before the agent's continuation) |
| 4 | `TestHubCommandStatus` | passes | found with the whole stored ack; none for an id never sent; ack dropped by the client: found with the dropped ack's exact outcome, on the same socket and on a new one | real status-frame outcomes |
| 5 | `TestHubRestartPausesThenReattaches` | passes | agent and runner survive the hub's shutdown; with the machine's identification held, a new socket says paused, a mint is 409 `paused`, the old cookie's socket says paused; released, the same socket gets confirm with nothing sent (paused, confirm); a new session says here; history serves the pre-restart message; the pending request survives and its allow completes the turn in the same process | reconnect; fail-closed restart |
| 6 | `TestHubQuarantineSendsNothing` | passes | the endpoint now answers as another node: the new connection is checked, **no command runs on the machine** after the switch, the record is Changed, hellos say paused, the held approval is refused and stays pending, nothing reaches the runner, a new thread there is 409 | real verified runner binding |
| 7 | `TestHubForcedStop` | passes | `run.interrupt` force over the socket on a `--hang-stop` agent: acked with the run, run interrupted, agent, group and runner gone, the next message runs in a second process | process-qualified stop |
| 8 | `TestHubSinglePerson` | passes | adding a person while chat is on: 409, team unchanged; a person added another way: chat routes 503, the open socket closes, `GET /api/sessions` 200, capabilities `chat: false` | single-person scope |
| extra | `TestHubMissingRunnerBinariesRefuseCreation` | passes | runner-binaries directory missing: 503 naming the machine and the missing binary; no thread, no claim, nothing installed | packaging |

Approval retirement (an answer never dispatched after its process is
retired) stays proven at the manager level by `TestNoApprovalDispatchedAfterRetirement`
(`turn_test.go`, real runner); it needs a latency shim on the write path that
the hub-level tests do not add.

Undo checks, each change removed alone and its test run: the runner client
dialling the recorded host by name instead of using the checked connection
makes `TestHubFirstRun` fail at "handshakes = endpoint checks"; dropping
`Prepare` makes `TestHubMissingRunnerBinariesRefuseCreation` fail (the thread
is created).

Unit tests added: `internal/runner/on_client_test.go` (identity on the given
connection, fresh, key case kept, no other acquisition; binary check: right
version, missing with a binary, outdated without one, unsupported arch, no
binaries); `internal/chatwire/chatwire_test.go` (every runner operation goes
through `DialTarget` and never to the dialer directly; plan refused at
launch, auto otherwise; real resolver only in the pilot; store layout and
Close); `internal/httpapi` `TestAMachineChatCannotRunOnRefusesTheCreation`;
`cmd/papaya` chat off builds no chat and no runner client.

## Commands and results

Only the shared container form, load checked before each run (all runs
started at a 1-minute load between 2.96 and 4.86).

Full command, twice in a row after the last code commit (`396f48e`): gofmt
empty, build and vet clean, and every package `ok` both times: internal/agent,
agent/claude, chatwire, config, httpapi, hub, runner, runnerbin, setup, sshx,
store, themes, threads, threads/memstore, tlsx, transcribe, tsnode,
cmd/papaya, cmd/papaya-runner, test/arch, test, test/chatflow (all 17 tests,
old and new; 30.6 s), test/fakeagent.

`go test -race -count=20 ./test/chatflow/`: the first attempt (before
`396f48e`) failed once in 20 in the accepted
`TestNoApprovalDispatchedAfterRetirement` at `retire_test.go:91`, which read
`thread.LastError` after the retirement: the held steer becomes a run in the
next process, and a starting run clears the last error, so the read raced
with that start. That test encoded a timing, not a defect; it now reads the
durable retirement notice item (`<thread>/notice:fatal:<proc>`), which says
the same thing. Repeated: `ok test/chatflow 494.9s` (20 runs, no failure).

## Not done

- **Atomic create-and-claim**: not built (above); the journal reports a
  stranded claim, as before.
- **Real tailnet and real CLI**: the tailnet's answers and `claude` are
  simulated; `tsnode`'s `IdentifyHost`/`IdentifyEndpoint` and the real Claude
  CLI are not exercised here (`test/tailnet`, `test/live` are behind tags and
  were not run).
- **The browser page** is not driven: the tests speak HTTP and the socket
  protocol directly. The UI review's pilot check (real cookie, reconnect,
  approval, status frames) is covered at the protocol level only.
- **Agent tools (12 T4)**: no Papaya tool server is registered at launch and
  the manager ignores `mcp_call` frames; agents in the pilot have no Papaya
  tools.
- **Terminal tabs** still dial without the endpoint verifier (unchanged).
- The runner's exit reason after a graceful-then-forced stop (Task 0).
- A user-visible creation refusal for missing binaries includes the hub's
  binaries path; it is shown only to the single admin.

## To start the try-out instance

Consistent with `docs/chat/pilot-try-out.md` (updated: section 5).

1. Build and start the separate stack (`INCLUDE_RUNNER=1` is in the compose
   file): `docker compose -f deploy/docker-compose.chat-pilot.yml up -d --build`.
2. Sign the `papaya-chat` node in to the tailnet (link in the logs).
3. Only your own login: no teammates, no tag admins.
4. In setup, add the machine agents will run on (for example `workstation`,
   account `dev`). On that machine: `claude` on the `PATH` of a
   non-interactive SSH command, and `~/.local/bin` either absent or owned by
   `dev` with mode 700 (`/home/dev/.local/bin`); papaya-runner is installed
   there by the first message.
5. `docker compose -f deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-enrol-code`.
6. On the phone (not a configured machine): enter the code, then "Confirm it
   is you".
7. Create a thread on the machine and send a message. After any hub restart,
   approvals stay paused until the machine is verified again; confirm again
   (sessions are in memory).

## Second revision, answering reviews/chat-wire-a727517.md

### Blocking 1: queued work could leave through an existing attachment

The T7 dequeue rule now holds at the final runner send boundary. The thread
manager's sender asks a dispatch gate for every outbox row it takes from its
queue (messages, steers, answers, control lines such as permission changes
and interrupts, the initialize line), and holds what the gate returns until
`Conn.Write` has returned its handoff result. A forced stop's `Conn.Stop` is
not a row and does not pass the gate: stopping a process is always allowed.

- `threads.Config.DispatchGate func(ctx, machine) (release, ok)`; nil keeps
  the old behaviour. The sender calls it immediately before the row's
  reservation (actor.go, `dispatch`), so the reservation protocol's
  invariants are unchanged: a refused row is never reserved and never
  written, the actor records it `undeliverable` with the reason "the machine
  is not trusted right now" (never `unknown`, and final), adds a notice; a
  refused answer leaves its request `undeliverable` (answered, never
  delivered) and clears the thread's pending request; a refused turn ends its
  run cancelled. A row a fence or cancel settled meanwhile is left alone.
- The linearisation point is the gate's admission; it is documented in the
  protocol comment at the top of actor.go.
- The hub supplies it (`httpapi.Chat.DispatchGate`, wired in `chatwire.Open`):
  it takes the read side of the policy gate and refuses while the
  fail-closed latch holds or a start-up machine is unverified (approvals
  paused install-wide), when chat is closing, or when the thread's machine
  does not resolve to a record verified in this run, not quarantined and not
  latched (`targetRecord`, the same check `DialTarget` makes). A quarantine
  takes the write side: it is entirely before an admission (which refuses)
  or entirely after the admitted write returned. Bound: a transition waits
  for at most one runner write handoff per sender, which carries the runner
  client's write deadline. Lock order: policy gate, then the identity
  records' locks and the manager's handoff lock; the sender holds no lock
  while waiting for the gate, and no transition calls the manager under the
  write side.
- When the machine is trusted again, new commands are dispatched; refused
  rows stay undeliverable.
- Consequence to know: while any start-up machine is unverified, every
  thread's dispatch is refused (the commit gate already refuses every
  command commit then).

### Tests

- `internal/threads/dispatch_test.go`
  - `TestDispatchGateRefusesAQueuedAnswerAfterATransition`: an answer paused
    just before dispatch, the gate flips to refusing under its write side,
    release: zero `Conn.Write` for the row, nothing logged, row undeliverable
    with the reason, request undeliverable with the answerer kept, a notice,
    the pending request cleared; the gate flips back: a new steer is
    delivered and the refused row stays as it was.
  - `TestDispatchGateHoldsATransitionUntilTheWriteReturned`: an admitted
    answer held inside `Conn.Write`; the write side cannot be taken
    (`TryLock` false); a transition started then gets the write side only
    after the line is in the runner's log; the next row is refused.
- `test/chatflow/hub_test.go`
  `TestHubQuarantineCancelsAQueuedAnswerOnALiveAttachment`, through the real
  hub wiring (chatwire, SQLite, the SSH runner client, papaya-runner on the
  test machine): an approval answered on a live attachment, the sender held
  just before the gate (`chatwire.Options.BeforeDispatch`), the machine
  quarantined by `POST /api/chat/machines/verify` with the identity source
  naming another node (no connection dropped; the SSH dial count unchanged),
  release: the respond row is durably undeliverable with the reason, the
  runner's own log on the machine (read from its state directory) has no hub
  line with that row id and no `control_response`, and the request is
  `undeliverable`, not answered-and-delivered. `TestHubQuarantineSendsNothing`
  (the new-dial path) is kept unchanged.
- Undo check: with the hub's gate replaced by one that always admits,
  `TestHubQuarantineCancelsAQueuedAnswerOnALiveAttachment` fails.

### Commands and results

The required command with `./internal/... ./cmd/... ./test/chatflow/...`:
two clean full runs (`gofmt:[]`, build and vet clean, every package ok,
`internal/threads` ~3.9-4.2 s, `test/chatflow` ~28 s, `test/arch` ok).
Two other full runs each had one failure in runner packages this change does
not touch (`internal/runner`
`TestSSHConnWriteCancellationStalledSendAndSessionIsolation`; `cmd/papaya-runner`
`TestTakeoverLinearizedWithReservedStdinDispatch`, then
`TestStopWaitsForProcessGroupDescendantsDaemonAndFallback`), all
timing-sensitive under the host's load; both packages passed when run again
alone. `test/chatflow` 10 times under `-race` (`-count=10`):
`ok test/chatflow 264.013s`.

## Third revision, answering reviews/chat-wire-e151221.md

### Blocking 1: a queued approval outlived the session that gave it

The dispatch gate was asked about the machine only. An outbox row now
carries the authorisation it was decided under (12 T7: every queued runner
write carries the policy version it was authorised under and the principal
it is for), and the gate checks it at the dequeue, after a restart too.

**Store contract** (`internal/store/store.go`), `OutboxEntry` gains:

```go
Authority string // AuthorityUnknown "" | AuthorityNone "none" | AuthorityPerson "person"
Policy    int64  // policy version the deciding caller was authorised under; 0: no caller
Login     string // the deciding caller's login
Node      string // the deciding caller's tailnet node
NotAfter  int64  // end of the deciding person session, unix ms, last allowed moment; 0: none
```

Written with the row and never changed (a state change keeps them).
SQLite schema v2 (`currentSchemaVersion = 2`, forward only): `ALTER TABLE
outbox ADD COLUMN authority TEXT NOT NULL DEFAULT ''`, `policy INTEGER NOT
NULL DEFAULT 0`, `login TEXT NOT NULL DEFAULT ''`, `node TEXT NOT NULL
DEFAULT ''`, `not_after INTEGER NOT NULL DEFAULT 0`; a fresh database runs
v1 then v2; a row stored at v1 reads as authority unknown. memstore keeps
the fields as given.

**Who fills it.** The batch writer (`actor.go`, `batchWriter.Write`)
stamps every row with its batch's caller: a command's batch carries the
caller's login, node and policy version, and its session deadline when the
caller may approve (`notAfterOf`, the notion that already set the commit's
`NotAfter`). A row is authority-bearing (`AuthorityPerson`) exactly when its
batch carries that deadline: an answer, a raised mode, a message that may
run with full access, and, the stricter reading, every other row of such a
batch (a stop, a model change, a message). A batch the manager makes on its
own (no caller) writes `AuthorityNone` with no version.

**Gate.** `threads.Config.DispatchGate` is now
`func(ctx, threads.DispatchInfo) (release func(), ok bool, reason string)`;
`DispatchInfo` is the machine plus the row's thread, id, kind and stored
authorisation, built from the row the sender took from its queue, which is
the stored row (`PendingOutbox`) after a restart. A refusal records the row
`undeliverable` with the gate's reason (the machine reason when empty), a
notice says it in those words, a refused answer leaves its request
`undeliverable`, a refused turn ends its run cancelled, as before. Never
reserved, never written, not resurrected.

**The rule** (`httpapi.Chat.DispatchGate`, `rowAuthority`), decided under
the read side of the policy gate, after the machine checks of the second
revision (latch, start-up verification, closing, `targetRecord`): an
authority-bearing row is admitted only if the current policy version equals
the row's and the hub clock has not passed its `NotAfter`; a row a caller
decided without person authority (a worker machine, a device without a
session) only if the version is unchanged too, because the change may have
removed its sender and the gate cannot tell which change it was; a row the manager wrote on its own (the initialize line of a process)
keeps the machine checks only, since no caller's authority can end under
it; the lines written on a queued run's behalf carry the run's sender's
authorisation (below) and are judged as that sender's; a row with
unknown authority (stored before v2) or any other value is refused. A
failed policy read refuses. Reasons: `the approval was withdrawn before it
was sent` for an answer, `the access it was sent with changed before it
was sent` for any other row, `the machine is not trusted right now` for the
machine.

**What moves the version** (checked in code): ending a session
(`DELETE /api/chat/session`, `policyChange`), removing a device
(`policyChangeLocked`, which also ends its sessions), saving the team or the
machines (`chatPolicyBarrier`), a quarantine and an operator's acceptance or
removal (`chat_nodes.go`, `chat_restart.go`); a quarantine whose bump fails
sets the fail-closed latch, which the machine checks refuse. One path did
not: a hub restart ends every person session (they live in memory) without
a bump, so a row decided before the restart would have read as current.
`chatwire.Start` now raises the version first (`Chat.StartPolicyEpoch`,
audited `session.end.restart`; a failure fails the start). A session that
expires by the clock moves no version; `NotAfter` covers it.

Lock order is unchanged: policy gate, then the identity records' locks, the
store's policy read, the manager's handoff lock.

### Tests

- `internal/store`: `TestOutboxAuthorityRoundTrip` (all fields through a
  reopen and a state change; a row written without them reads unknown),
  `TestOutboxAuthorityMigrationFromV1` (a database built from the v1 schema
  with a pending row opens at v2, the row reads unknown with zero fields,
  a new row keeps its own). memstore: `TestOutboxAuthorityRoundTrip`.
- `internal/threads/dispatch_test.go`:
  `TestDispatchGateGetsTheRowsStoredAuthorisation` (every question equals
  the stored row; alice's message, answer and stop carry person, policy 1,
  her login and phone node and her session deadline; a message from her
  worker machine carries none with policy 1 and the desk node; the
  initialize line carries none with no version);
  `TestDispatchGateRefusalByReason` (a refused answer: zero writes, nothing
  logged, undeliverable with the reason, request undeliverable, the notice
  gives the reason; a later steer is delivered);
  `TestDispatchGateAfterARestartGetsThePersistedAuthorisation` (the answer
  committed, the first manager closed while its sender is inside the gate,
  nothing written; the second manager offers the same row with the same
  principal, policy and deadline, and its refusal ends it undeliverable).
  The two tests of the second revision changed only in the fake gate's
  signature.
- `internal/httpapi/chat_dispatch_internal_test.go`: `TestRowAuthority`
  (the rule case by case), `TestStartPolicyEpochRefusesRowsFromBeforeTheStart`.
- `test/chatflow/hub_revoke_test.go`
  `TestHubRevokedApprovalIsNotSentOnALiveAttachment`, through the real hub
  wiring, three subtests: session ended (the real `DELETE
  /api/chat/session`), approving device removed (`DELETE
  /api/chat/devices/{node}`), session expired by the hub clock alone (the
  hub env's clock moved past the 12 h lifetime). Each: an approval answered
  on a live attachment, the sender held just before the gate, the authority
  ended with no machine quarantined and the SSH dial count unchanged,
  release. Asserted: the respond row is durably `undeliverable` with `the
  approval was withdrawn before it was sent`, stored as `person` for the
  phone's login and node; the real runner's own log has no hub line with
  that row id and no `control_response`; the request is `undeliverable`.
  Then a fresh session: its stop is `sent` and in the runner's log, the run
  ends, a new message runs to completion, and the withdrawn answer stays
  undeliverable. The second revision's quarantine tests are unchanged.
- Undo check: with `rowAuthority` bypassed in the hub's gate, all three
  subtests fail (the answer row goes `sent`); restored.

### Queued runs (follow-up to the coordinator's review of this revision)

A message queued behind a running turn has no outbox row until its run
starts, and the manager starts it in a batch of its own. Its lines are now
decided by the person who sent it:

- **Store.** `agent.Run` gains `Decider agent.Decider` (`Authority`,
  `Policy`, `Login`, `Node`, `NotAfter`, the same five values as an outbox
  row), tagged `json:"-"` as `Request.Proc` is, so it never reaches a
  browser (`TestRunDeciderIsNotOnTheWire` marshals a run and finds none of
  it). SQLite schema v3 adds `decider_authority TEXT`, `decider_policy
  INTEGER`, `decider_login TEXT`, `decider_node TEXT`, `decider_not_after
  INTEGER` to `runs`, all `NOT NULL` with defaults, so a run stored at v2
  reads as unknown. Both stores write the decider with the run and never
  change it (an upsert keeps the stored one).
- **Captured** from the caller when the command that creates the run
  commits (`addRun` with `batch.decider()`: a `message.send` that queues or
  starts a run); a steer the turn ended without taking becomes a run with
  the authorisation stored on the steer's own row (`requeueSteers`).
- **Applied.** `startRun` writes the turn with the run's decider
  (`batch.rowAuth`), whoever starts it, and `requestMode` writes the
  per-run permission change (lowered for the run, or restored to the
  thread's mode for it) with the run's decider. A refused start ends the
  run `cancelled` with the notice "Your message was not sent: the session
  that sent it ended or its access changed before it was sent. Send it
  again from a device with an active session." and the queue moves on,
  each run judged on its own. A refused per-run permission change clears
  the wait and withdraws the run's turn with it (same notice, the turn row
  undeliverable, never written). A queued run with unknown authority
  (stored before v3) produces rows of unknown authority, which the gate
  refuses.
- **Steers** are written at once, in the sender's command batch, so their
  row carries the sender's authorisation from the start. A steer that is
  held (behind the write in flight, or behind a permission change the
  agent has not confirmed) is checked by the gate at its dequeue like any
  row; one the turn ended without taking becomes a run carrying the steer
  row's authorisation, so it is checked again when that run starts.

**Person rows and manager rows.** Rows that carry a caller's (or a run
sender's) authorisation: a turn (immediate or queued), a steer, an answer,
a stop (`interrupt`), a settings change (`set`: mode or model, a person's
`thread.set`), and the per-run permission change (`mode`). Each is
`person` when its decider could approve at the time, else `none` with the
decider's policy version. The manager's own rows: only the initialize line
written when a process starts (`init`). The pilot has no per-run model
change and no attachments (sending with attachments is refused), so
nothing else is written on a run's behalf.

Tests: `TestRunDeciderRoundTripAndWriteOnce` (SQLite, memstore),
`TestRunDeciderMigrationFromV2`, `TestRunDeciderIsNotOnTheWire`;
`internal/threads/queued_auth_test.go`:
`TestQueuedRunWithdrawnWhenItsSendersPolicyMoved` (same manager, and after
a restart: the run queued under version 1 stores alice's decider; the
version moves; when the first run ends the queued turn is refused, never
written, run `cancelled`, row undeliverable with the reason, the turn
carries the run's decider, the notice says so; the next run, queued under
version 2, is written), `TestQueuedRunsModeChangeCarriesTheRunsAuthorisation`
(a run from alice's worker machine: the lowering made for it and its turn
both carry its decider, not the manager's; refused, the change and the turn
are never written, the run is cancelled and the next run is written);
`test/chatflow` `TestHubQueuedMessageOfAnEndedSessionIsNotSent` (A runs and
waits for an approval, B is queued, B's session is ended by `DELETE
/api/chat/session`, a new session queues C and approves A: B never reaches
the real runner's log, its row is undeliverable with the reason and
carries the person's authorisation, its run is `cancelled`, the notice is
stored; C completes). Undo check: with `startRun` writing the turn without
the run's decider, the chatflow test fails (B is written to the agent,
which takes C's turn, and C fails).

### Limits

- Any policy change cancels every pending caller row and every queued run
  decided before it, including ordinary messages waiting for an offline
  machine; a hub restart is such a change. Kept strict by choice. What the
  person sees: the message's run shows as cancelled, and a notice in the
  thread says "Your message was not sent: the session that sent it ended or
  its access changed before it was sent. Send it again from a device with
  an active session." (for an answer: "Your answer was not sent: the
  approval was withdrawn before it was sent. ..."). They send it again.
- Real browser enrolment and approval against the wired hub remain pilot
  gates.

### Commands and results

The required command with `./internal/... ./cmd/... ./test/chatflow/...`:
two clean full runs in a row (`gofmt:[]`, build and vet clean, every
package ok, `internal/threads` ~3.5-4.5 s, `internal/store` ~17 s,
`test/chatflow` ~37 s, `test/arch` ok); no runner flake this time.
`test/chatflow` 10 times under `-race` (`-count=10`):
`ok test/chatflow 337.018s`. Undo check (gate ignores the row's
authorisation): `TestHubRevokedApprovalIsNotSentOnALiveAttachment` fails in
all three subtests ("timed out ... waiting for the answer recorded
undeliverable (last: sent)").

After the queued-run follow-up: full run 1 clean; full run 2 had one
failure in `cmd/papaya-runner`
(`TestStopWaitsForProcessGroupDescendantsDaemonAndFallback`, the known
timing-sensitive runner test, a package this change does not touch), which
passed when that package was run again alone; full run 3 clean (every
package ok, `test/chatflow` ~41-44 s). `test/chatflow` 10 times under
`-race`: `ok test/chatflow 394.723s`.

## Fourth revision, answering reviews/chat-wire-618c51d.md

### Blocking 1: a revoked queued run could still launch an agent

The actor provisioned and started a process for a pending turn without
asking whether the run's authority still held; only the turn's later write
passed the dispatch gate. A full-access run whose session had ended could
so start an agent with bypass permissions (and its start-up behaviour)
before its message was withheld.

**Where the gate sits** (`internal/threads/actor.go`, `provision`). A
start is decided in `connect` only when a row addressed to no process in
particular is pending (`needProc`); the job now carries the first such row
(`connJob.launch`, the run's turn, read from the store, so after a restart
it is the persisted row). `provision` asks `Config.DispatchGate` with that
row's stored authorisation (`dispatchInfo`) and `DispatchInfo.Launch =
true`:

1. before `EnsureBinary`, released at once (a refused run installs
   nothing; the upload is not done under the gate, so a revocation never
   waits for it);
2. immediately before `runner.Client.Start`, held until Start has returned,
   then the actor's context is checked: an actor being shut down starts
   nothing. This is the binding question, ordered against a revocation
   exactly like a write (the hub's gate holds its policy lock's read side).

On refusal nothing is started; `handleConnResult` settles the turn with
`refuseDispatch`, the path of a refused write: the row undeliverable with
the gate's reason, the notice "Your message was not sent: … Send it again
from a device with an active session.", the run cancelled, and the next
queued run is judged on its own authorisation when `pump` looks again.

Read-only attach and replay never pass the gate: a job that may start first
attaches, and only `runner.ErrNotFound` (no runner for the thread) leads to
a launch; a runner already running is attached to, and a launch on a live
connection is decided only after that connection replayed the log
(`linkSynced`, part of the b10 fix). A launch no person's run is behind
cannot happen: `connect` sets `start` only when a turn row is pending, and
only turn batches write rows with no process (`batchWriter.Write`); a
restart with nothing pending attaches to read and starts nothing
(`TestLaunchGateJudgesEachQueuedRunAndStartsNothingUnasked`).

The hub needs no change: `httpapi.Chat.DispatchGate` (machine checks, then
`rowAuthority`) answers a launch as it answers the turn's write, and
`chatwire`'s `BeforeDispatch` seam runs for launches too. `DispatchInfo`
gained `Launch bool` only so a gate (or a test) can tell the two apart; the
hub ignores it.

### Tests

- `internal/threads/launch_gate_test.go`
  `TestLaunchGateRefusesARevokedFullAccessRun`, subtests "authority ended"
  (policy version moved) and "hub restart" (the manager closed while the
  launch is held, the version moved, a new manager resumed): a full-access
  turn on a thread with no runner, the launch held at the gate just before
  Start. Zero Start calls, the fake runner has no log (no process record),
  the turn undeliverable with `ReasonMessageWithdrawn`, the run cancelled,
  the notice; every launch question is the turn as stored (person, policy
  1, login, node, deadline, machine); then a message under policy 2 starts
  one process and completes.
  `TestLaunchGateJudgesEachQueuedRunAndStartsNothingUnasked`: a run whose
  sender's policy moved while its launch was held is cancelled and the
  queued run behind it, under the current policy, starts and completes
  (one Start in all); after the agent exits and the hub restarts, nothing
  is launched and no launch question is asked.
- `test/chatflow/hub_launch_test.go` `TestHubRevokedLaunchStartsNoAgent`,
  through the real hub, real SSH and the real runner, papaya-runner absent
  from the machine at the start: a full-access thread, a message, the hub
  installs the runner, the second gate question (just before Start) held.
  "session ended": the real `DELETE /api/chat/session`, release; "hub
  restart": the hub stops while the launch is held (its gate refuses once
  closing) and starts again (the start moves the policy version). Asserted
  from the machine itself: the runner's state directory for the thread does
  not exist (no runner, no log, no process record); the turn undeliverable
  (withdrawn; in the restart case the closing hub's machine refusal or the
  withdrawn reason), stored as person; the run cancelled; the notice. A
  fresh session's message then starts the agent, runs to completion and is
  in the runner's log, and the withdrawn turn is not.
- Undo check: with the gate skipped in `provision`, the end-to-end test
  fails (the run completed: an agent was launched) and both manager tests
  fail; restored.

## Fifth revision, answering reviews/chat-wire-d039b30.md

Also answers blocking item 3 of reviews/switch-tonight.md (part D below)
and adds voice for chat (part C).

### Blocking 1: endpoint quarantine could deadlock under the launch gate

`provision` held the policy gate's read side across `runner.Client.Start`,
and Start acquired a fresh transport through the production acquirer
(`chatwire.targetAcquirer` -> `Chat.DialTarget`). A new connection that
reached another endpoint quarantined the machine synchronously, and the
quarantine takes the write side: a lock cycle on one goroutine.

**Lock order (stated at `Chat.DialTarget`, `actor.provision` and in
`internal/runner/lease.go`):** no code path requests the gate's write side
while holding its read side, directly or through a callback. Concretely,
nothing acquires (and so nothing verifies, and so nothing quarantines) a
transport while any side of the gate is held.

**How acquisition and the gate are ordered now.**

1. launch question 1 (released at once; a refused run installs nothing);
2. `runner.LeaseOf` acquires ONE transport, outside every gate: the
   production client's `SSHClient.Lease` goes through the acquirer, so the
   new connection is verified and, on a mismatch, the machine quarantined
   here, with no gate held;
3. `Lease.EnsureBinary` on that transport (outside the gate);
4. launch question 2, held through `Lease.Start` on the same transport;
   `startOn` runs the start command and, on lock contention, its read-only
   readiness probes (`attachOn`) on that transport: nothing is reacquired.
   A connection's endpoint cannot change once it is established (the TCP
   peer and the host key are fixed), so the check made at step 2 covers
   every command sent on it. A lease whose connection died fails Start
   (nothing started); the next attempt leases again, outside the gate.

**Structural guard.** Every context used under the gate is marked
(`runner.WithGateHeld`: Start in `provision`, `Conn.Write` in `dispatch`;
a thread creation's `withReadSideHeld` counts too). `SSHClient.acquire`
(the one place the runner client acquires) and `Chat.DialTarget` refuse a
marked context with `runner.ErrAcquireUnderGate` before dialling, so a
future path that forgets the rule fails with an ordinary error (the gate is
then released by its holder and the attempt retried) instead of
deadlocking, and a mismatch can never be discovered under the read side:
there is no quarantine to defer. This is by construction, and the tests
below drive each gated operation with a retargeting transport.

**Every gated operation, audited.**

| Gate side held | Operation | Transport |
|---|---|---|
| read (launch) | `Lease.Start` | the lease from step 2; marked |
| read (dispatch) | `Conn.Write` (`sshConn.sendHubFrame`) | the attachment's own exec channel; never acquires; marked |
| read (commit) | `Store.CommitBatch` | none |
| read (creation) | claim + `CreateThread` | none; `DialTarget` refuses a `withReadSideHeld` context |
| read (authority build) | `verifyHost` in `verifyNew` mode | returns before either quarantine call (existing invariant) |
| write (transitions) | quarantine, sessions, devices, team/machines, chat machines | none acquires; the quarantine itself is called only by `dialTarget` and `verifyHost` with no gate held |

`EnsureBinary` was already outside the gate; it now runs on the lease, so
the install and the start use one checked transport.

**Tests.**

- `internal/threads/launch_lease_test.go`, a runner modelled on the hub
  (every acquisition of a retargeted machine quarantines it through the fake
  gate's write side, synchronously; a quarantined machine refuses further
  dials):
  - `TestLaunchRetargetQuarantinesOutsideTheGate`, subtests "after
    EnsureBinary" (the machine retargeted and the leased connection lost
    after a successful install; a fresh Start connection would reach the
    other endpoint) and "at EnsureBinary" (lost during the install): bounded
    (every wait has a deadline), zero Start calls reach the machine and the
    runner has no log, the quarantine recorded exactly once, nothing
    acquired under the gate, and a policy transition (the write side) then
    completes within 5 s.
  - `TestDispatchRetargetQuarantinesOutsideTheGate`: a live attachment; the
    write's transport tries to acquire while the sender holds the dispatch
    gate: refused before dialling (`underGate` counted), the outcome unknown,
    the reattach (no gate held) records the quarantine once, the turn never
    reaches the agent, a transition completes promptly.
  - `TestNoLeaseUnderTheGate`: `LeaseOf` refuses a marked context for both
    kinds of client, zero dials.
- `test/chatflow/hub_launch_test.go` `TestHubRetargetBetweenInstallAndLaunch`,
  real hub, SSH and runner: just before the second launch question (after
  the install) the endpoint starts answering as another node and every
  connection is dropped. The machine is quarantined, no `start` command
  ever ran on the machine (the SSH server's exec log), the thread has no
  runner state, and `DELETE /api/chat/session` (write side) answers 204
  promptly.

### Blocking 2: one trusted-executable rule; readiness asks the runner

**The policy (`cmd/papaya-runner/resolve.go`, `trustedExecutable`).** Every
candidate (the spec's absolute path, each absolute PATH entry's hit, each
fallback place) is resolved one component at a time from `/`, following
every symlink in place as the kernel would. Every folder the resolution
passes through, `/` included, must be owned by the account (effective uid)
or root and not writable by group or others; a sticky world-writable folder
(such as `/tmp`) is refused too, since other accounts can create names in
it. Because the folder holding each symlink is one of those folders, every
hop of a link chain can only have been placed by the account or root; a
link's own mode and owner are not consulted (they grant nothing). The final
target must be a regular file with an execute bit, owned by the account or
root, and not writable by group or others. A home folder of mode 750 or 755
passes; nothing requires 700. A refused candidate is skipped and remembered;
if nothing passes the error is "`<name>` was found on this machine but
cannot be started safely: `<path>` (`<reason>; run chmod go-w <folder>`);
... Papaya starts only an executable that no other account could have
replaced: the file and every folder above it must be owned by this account
or root and not writable by group or others". With nothing found at all,
the old "was not found ... looked in PATH and ..." message is unchanged. The
returned path is the candidate as found (a symlink stays a symlink, so a
program that reads its argv[0] sees its install path).

**Readiness and launch agree.** `SSHClient.ReadyOn` no longer has a shell
fallback. It checks the install location (unchanged), then installs
papaya-runner when it is absent or outdated (`ensureBinaryOn` on the same
checked connection: the existing safe, idempotent install, which starts
nothing; bounded by 2 minutes), then asks `papaya-runner resolve <agent>`,
which runs the same `resolveAgent` the start runs. Readiness may install:
the install is the first launch's own step taken earlier, into Papaya's
private folder, and it changes nothing else. A machine where it cannot be
installed is refused at creation with `machine_not_ready`.

**Tests.** `cmd/papaya-runner/resolve_test.go`: a writable PATH candidate
and a candidate in a PATH folder writable by others are skipped and the
search goes on (`TestResolveAgentSkipsAnUntrustedPATHCandidate`); a parent
writable by others, a grandparent writable by others or by the group, and a
sticky world-writable grandparent are refused, also by absolute path
(`TestResolveAgentChecksEveryFolderAbove`); a symlink from a trusted folder
into an untrusted one, a link sitting in an untrusted folder, a chain whose
middle hop is in one, and a link loop are refused
(`TestResolveAgentSymlinkIntoAnUntrustedFolder`); a file or folder owned by
another uid (as root) is refused; an absolute spec path that is writable is
refused; the error text is asserted exactly. The normal per-user layout
passes (`TestResolveAgentNormalInstallLayoutPasses`): home 750 and 755,
`~/.local/bin` 755 with `claude` a relative symlink into
`~/.local/share/claude/versions/...`, and a 755 system bin folder holding a
second symlink to it, by name in `~/.local/bin`, on PATH, and by absolute
path. (A root-owned `/usr/local/bin` symlink is the same rule with owner 0;
the tests run as root in the container, where every file is root's.)
`internal/runner/install_test.go` "first use: readiness and launch agree":
papaya-runner absent, the agent in a group-writable folder: `ReadyOn`
refuses with the runner's reason, and `Start` refuses with the same reason;
after `chmod 755` both accept. `test/chatflow/hub_ready_test.go` asserted
that the probe installs nothing; it now asserts the runner was installed to
ask it and nothing was started (the old assertion encoded the design where
readiness and launch could disagree).

Tests whose agent executables lived under `/tmp` (sticky, world-writable)
now make them under the account's home folder (`trustedTemp`; in the build
container that is `/root`): the old rule accepted a candidate below a
world-writable folder, which those tests relied on. State directories and
sockets stay under `/tmp` (short paths).

### C. Voice for chat

`POST /api/transcribe?thread=<thread id>`, the same multipart body as the
terminal mode (one file part; field name free, e.g. `audio`, with a file
name), the same audio size limit (`PAPAYA_MAX_AUDIO_MB`), rate limit, key
handling and Origin rule. Exactly one of `session` and `thread` must be
present (`400 {"error": "give exactly one of session (to type into a
terminal) or thread (to get the text for a chat)"}` otherwise; an empty
`session=` counts as present).

- `200 {"text": "<transcript>"}` (`{"text": ""}` for silence). Nothing is
  injected into any terminal and nothing is written to the thread or the
  store.
- `404 {"error": "not found"}`: chat is off (no chat on this hub, or the
  single-person pilot switched it off), the thread does not exist, or the
  caller may not see it by the chat visibility rule; the three answer
  identically, and nothing is sent upstream.
- `503` transcription not configured, `429` rate limited, `413` too large,
  `502` upstream failure, `403` cross-origin, as in the terminal mode.

The terminal mode (`?session=`) is unchanged, except that a request with
neither parameter now answers 400 instead of 404. Tests
(`internal/httpapi/chat_transcribe_test.go`, with the fake OpenAI
transcriber): the text returned and only it; store writes, events, items
and outbox unchanged; a teammate's request for root's thread answers
byte-for-byte as a missing thread with no upstream call; both, neither and
an empty `session=` refused; no Origin refused; chat off (a second person
in the pilot, and a hub without chat) answers 404.

### D. Chat only on machines selected for it

`internal/httpapi/chat_machines.go`. The environment's
`PAPAYA_CHAT_MACHINES` (comma-separated configured machine names) is a
ceiling. The admin's selection is saved in the settings file
(`chatMachines`, `chatMachinesChosen`) through `PUT /api/chat/machines`
`{"machines": ["box", ...]}`: admin only, Origin required, a person with an
approving session on an enrolled device, under the write side with the
policy version raised first, audited (`chat.machines`). Refusals are coded:
`needs_session`, `paused`, `worker`, `forbidden` (a member, no Origin, a
malformed body), `unknown_machine` (400), `machine_not_allowed` (403: outside
the ceiling). `GET /api/chat/machines` answers `{"machines": [saved
selection], "selected": bool, "ceiling": [...] (when set), "configured":
[{"name": "box", "chat": "allowed"|"not_allowed"}, ...]}`; PUT answers the
same view.

**Default, when neither is set (single-person pilot): no machine is
allowed, except that an install with exactly one configured machine allows
that one.** With the variable set and no selection saved, the variable's
list is allowed; a saved selection is always capped by the variable. Names
are matched to configured machines by the chat code's normalisation (name or
full name, case and trailing dot ignored); only configured machines can be
allowed. Enforcement: thread creation checks it on the configured machine
the request names before anything is identified, dialled, written or
claimed (403 `machine_not_allowed`, the words name the machine and the
route); a host that is no configured machine's name (an address) is decided
on the machine its identity resolves to (`canonicalTarget`: the chat code's
canonical resolution, a tailnet identification, no SSH connection), before
any connection is made; and again under the read side before the claim; the dispatch gate
(every write and every launch of an existing thread) refuses a thread whose
machine is no longer allowed with `ReasonMachineNotAllowed`, the path of a
quarantined machine (the row undeliverable, the person told, no process
started). Terminals are untouched. `agent.Machine` has a new field `chat`
(`allowed` / `not_allowed`) in the shell's machine list.

Tests (`internal/httpapi/chat_machines_test.go`, through the real handlers):
the one-machine default; the several-machine default (all not allowed,
creation refused with nothing written, no identification, no connection, no
claim, no policy change; an unconfigured host refused); the environment
ceiling (as the list, the route refused outside it, a saved selection
capped); the route (no session, a member, no Origin, an unknown machine, a
malformed body, each coded and changing nothing; success raises the policy
once, saves resolved names once each, audits); a de-listed machine's thread
refused at the dispatch and the launch question with the reason, and
admitted again once re-allowed; the shell list values. End to end,
`test/chatflow/hub_machines_test.go` `TestHubDelistedMachineRunsNoChat`: the
one-machine default allows a thread; after `PUT {"machines": []}` a message
starts no agent, its turn ends undeliverable with the reason and the person
is told, a new thread is refused with `machine_not_allowed`, and GET shows
the machine not allowed. The single-person test fixture now saves a
selection of its three machines (`fixOpts.chatDefault` opts out), since the
fail-closed default would otherwise refuse the existing tests' creations.

Test infrastructure touched by A: `test/chatflow`'s `gatedClient` (a
wrapper of the real runner client that holds writes) now forwards `Lease`.
Without it the manager fell back to a lease that acquires per call, and
the guard refused that acquisition under the gate (the start failed with
`runner.ErrAcquireUnderGate` in `TestNoApprovalDispatchedAfterRetirement`):
the guard working as intended against a wrapper that hid the lease.

### Commands and results (fifth revision)

All runs in the prescribed container form (`golang:1.26`, `--cpus 1.5`,
load checked before each run), at the final commit of the code.

- Full run (`gofmt -l`, `go build ./...`, `go vet`, `go test -race
  -count=1 ./internal/... ./cmd/... ./test/chatflow/...`, `go test
  ./test/arch/...`): run 1 clean (gofmt empty, 21 packages ok); run 2
  failed once in `internal/threads` `TestDetachAndReattach` ("timed out
  waiting for the thread offline, then online again"), a test of the
  reattach path this revision does not touch (no launch, no gate in its
  harness); it then passed 30 times in a row under `-race`, and run 3 was
  clean (21 packages ok). Recorded as an intermittent failure not
  investigated here.
- Deadlock tests 100 times under `-race`: `go test -race -count=100 -run
  'TestLaunchRetarget|TestDispatchRetarget|TestNoLeaseUnderTheGate'
  ./internal/threads/`: ok. `TestHubRetargetBetweenInstallAndLaunch` 20
  times under `-race`: ok.
- Terminal voice tests unchanged: `go test -run Voice ./test/`: ok.
- Undo check for A: with `provision` put back to `rc.EnsureBinary` /
  `rc.Start` per call and without the marks, the retarget tests deadlock:
  the wait's deadline fails the test and the package then hangs in the
  manager's cleanup until the test binary's timeout (`panic: test timed out
  after 2m0s`, stacks in `launch_lease_test.go`). Restored.

### Not done (fifth revision)

- No browser walkthrough; the page does not yet use `agent.Machine.chat`,
  `GET/PUT /api/chat/machines` or the transcription text mode.
- The install location check (`installChecks`) still accepts a root-owned
  sticky ancestor for papaya-runner's own folder (unchanged); only the agent
  executable rule was tightened.
- `TestDetachAndReattach` failed once under load (above); not investigated.
