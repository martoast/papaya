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
removed its sender and the gate cannot tell which change it was; a row the
manager wrote on its own (the initialize line, a queued message started
when the run before it ended, a mode change for a run) keeps the machine
checks only, since no caller's authority can end under it; a row with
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

### Limits

- A message queued behind a running turn sits in the run queue, not in the
  outbox; its line is written when it starts, by the manager, with no caller
  (machine checks only), and a mode raise for that run likewise. A session
  that ends meanwhile does not cancel it. Closing that needs the run to keep
  its decider's authorisation; not done here.
- Any policy change cancels every pending caller row, including ordinary
  messages waiting for an offline machine, and a hub restart is such a
  change: the person sends again. Stricter by choice.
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
