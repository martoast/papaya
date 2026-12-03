# Hotfix 0.4.1: an offline machine stalled chat for everyone

Branch `hotfix-0.4.1`, on top of the released tree. Commits: `5b3e43d` (A, B),
`1da1bad` (the commit gate learns the batch's thread and authority), `922f849`
(C, D).

## The observed failure

A single-person pilot with six configured machines, chat allowed on three
(`PAPAYA_CHAT_MACHINES`). One machine chat is NOT allowed on, a laptop, was
offline. After the hub restarted:

- the log showed, every 5 to 30 s, forever,
  `chat: machine <laptop> is not verified: dial <host>: context deadline exceeded`
  (each attempt took its ~5 s timeout); one allowed machine logged the same
  line once and then verified;
- a browser's message send failed; a test client opening `/ws/chat` got no
  hello frame for 40 s (`GET /ws/chat 200 39.9s`); `GET /api/threads` (which
  builds no caller) answered in 2 ms; terminals were unaffected.

## The cause

Every chat caller is built by `Server.authorise` (`internal/httpapi/chat_caller.go:110-115`
in the released tree) under the policy gate's READ side (`Chat.gate`, a
`sync.RWMutex`). It calls `buildAuthority` -> `machineStanding`
(`chat_nodes.go:651`), which for every configured machine called `identityOf`
(`chat_nodes.go:668`). For a machine with no recorded identity, `identityOf`
called `verifyHost(..., verifyNew)` (`chat_nodes.go:155`), which called
`identify` (`chat_nodes.go:320` -> `:202`): a dial and a WhoIs bounded by
`verifyTimeout` (5 s). So a dial of up to 5 s ran while holding the gate's
read side. It happened again each time the 30 s retry ran out, and every
caller that started inside that window dialled again, because nothing
stopped concurrent identifications of the same machine. The fifth revision's
audit table listed it as allowed ("read (authority build): verifyHost in
verifyNew mode").

Why every reader then starved: Go's `RWMutex` blocks new readers as soon as a
writer is waiting. The writers are the verifier's refresh of each machine
that answers (`refresh`, `chat_nodes.go:392`; one per machine per pass, and
every kick from an untrusted record starts a pass), the session end and mint
paths, and the policy transitions. One reader dialling the laptop under the
read side held a writer waiting. Every hello, every frame (each socket
command rebuilds its caller), the caps ticker and the HTTP routes that build
callers then queued behind that writer. With several attempts overlapping,
chat never got a clear window. Two more paths dialled under the WRITE side:
`putChatMachines` and the policy barrier call `authoriseLocked` with the
write side held, and that reached the same inline identification.

The live laptop most likely had no recorded identity (the operator says it
had probably never been identified, and the 5 to 30 s spacing matches inline
attempts that overlap). I did not reproduce the exact 40 s figure. The tests
reproduce the mechanism: a hello and a message on another machine each wait
on a hanging identification on the released code.

Point (3) of the report, checked in the code: an unidentified, record-less
machine did NOT shut the commit gate. `approvalsHeld` (the gate's refusal) is
the latch or `startPending`, and a machine with no record is never start
pending. It paused approvals through `machineStanding` (hello `paused`, mint
refused). The commit gate did refuse EVERY mutating command, a plain
`message.send` included, while any machine was start pending (a machine with
a record from disk, not yet verified in this run). So if the laptop had had a
record, every chat commit would have been refused until it came back.

## The fix

**A. No network I/O under the policy gate.** `machineStanding` reads recorded
state only (`recordedStanding`): a machine that is not trusted pauses as
before and asks the verifier for a pass (a non-blocking kick). `identify`
refuses a context marked as holding the gate (`authoriseLocked` marks it with
`runner.WithGateHeld`). A future path that forgets the rule therefore gets an
error instead of a stall. The verifier already dialled outside the gate and
took the write side only to compare-and-record (`refresh`, `quarantine`,
both under the record generation check). Identifications of one machine no
longer overlap (`ids.inflight`). First identification of a machine with no
record:

- HTTP routes (`authorise`, and before the write side in enrolment, device
  removal, the chat machine save and the team/machines barrier) run it
  inline WITH NO GATE HELD (`identifyFirst`). A machine is still identified
  the first time it is needed, as the tests and the page expect.
- A socket (`authoriseGated`: hello, frames, caps rebuilds) never waits for
  it: it starts the identification in the background (`identifyFirstLater`)
  and is nudged with a new hello when it lands.

**B. Only machines chat may run on.** `chatScope` (`chat_restart.go`) is the
set of configured machines chat may run on now: the selection within the
ceiling, read live. Only these are verified by the verifier (start-up pass,
periodic, kicks, retries), can be start pending, and can, through their
latch, pending state or missing record, pause approvals, shut the commit
gate or refuse dispatch. Any other machine (not selected, above the ceiling,
or a host that is no setup machine) is never dialled by the verifier and
pauses nothing. It still runs work (terminals), so a node it was ever
recorded as stays a worker. A machine added to the selection matters at once:
it pauses until it is verified, and the save kicks the verifier. A machine
removed from the selection stops mattering at once, with no restart; its
record, latch and marker are kept in case it is selected again. In
`canonicalTarget`, a machine outside the scope is consulted only through a
record trusted in this run, so an offline one no longer refuses creation on
other machines. The rule is stated at the top of `chat_restart.go`.

**C. The pause covers what the rule protects.** The accepted rule: "while
any configured target is unverified, refuse new work on that target and
disable approvals across the install". With a machine chat may run on still
start pending, the commit gate (`commitAllowedLocked`) refuses:

- a batch that carries a person session's authority, anywhere (an outbox row
  decided with it, or a session deadline: approvals, a raised mode, full
  access);
- any batch of a thread whose machine is not trusted in this run, or not
  selected;
- a batch it cannot describe.

A plain command on a thread of a verified machine commits, and the dispatch
gate sends it (it refuses only `AuthorityPerson`/unknown rows while a machine
is pending, and work on the machine itself through `targetRecord`). The
refusal names the machine and the reason, through the `threads.CommitInfo`
the manager now passes in the gate's context. The fail-closed LATCH (a
quarantine whose persistence failed) still refuses every commit: review
`chat-core-b7-974546e`, finding 1, requires that a caller built before the
quarantine lose its authority, and with the policy version possibly unmoved
the gate cannot tell old callers from new ones. Thread creation is
unchanged: `canonicalTarget` still refuses a tailnet host while an allowed
machine is unverified (the alias rule).

**D. Backoff and quiet logs.** A failed identification waits 5 s, doubling up
to `VerifyEvery` (10 min), before the next attempt (`identifyFailed`). The
verifier retries untrusted allowed machines itself when their backoff runs
out (`nextRetry`, `retryPass`, timer `ChatOptions.RetryAfter`). Logging:
one line when a machine starts failing, at most one per 10 minutes while it
keeps failing, and one when it answers again.

## What the pause covers now, and what it does not

| State | Approvals | Commit | Dispatch | Creation |
|---|---|---|---|---|
| Allowed machine start pending | paused install-wide | refused if authority-bearing or on that machine; plain work elsewhere commits | same | refused on tailnet hosts (alias rule) |
| Allowed machine unverified, not pending (no record yet, or added later) | paused install-wide | not refused by the gate (as before) | refused on that machine | refused (as before) |
| Latch (unrecorded quarantine) of an allowed machine | paused | every commit refused | every row refused | refused |
| Machine chat may NOT run on, in any state | no effect | no effect | no effect | no effect |

## For the reviewer

1. **Worker detection for machines chat may not run on.** B makes such a
   machine pause nothing. 12 T1 still treats every machine Papaya runs work
   on as a worker, and a worker is recognised by its identity. So a
   never-identified machine outside the scope has a window: until it is
   identified, a device enrolled on it is not recognised as a worker. It is
   still identified the first time an HTTP route needs it (outside the gate,
   with the backoff) and in the background for sockets; the verifier never
   dials it. While unreachable, it cannot be the calling node through the
   address Papaya dials. This keeps `TestAnEnrolledWorkerReachedThroughAnAliasIsAWorker`
   passing unchanged. Cost: an HTTP route may wait up to 5 s, once per
   backoff window (at most every 10 minutes once the backoff has grown), for
   an unreachable, never-identified machine outside the scope.
2. **The latch keeps the broad block** (see C).
3. **A strict reading of A** ("a caller construction must never wait on a
   machine dial") is met for sockets and under the gate. HTTP routes may still
   wait, outside the gate, for the first identification of a machine with no
   record (point 1).

## Tests

New (`internal/httpapi/chat_hotfix_test.go`; the fixture's identifier gained
`hang`, an identification that waits until its 5 s deadline, and the verifier's
retry timer `retryAsked`/`retryFire`):

- `TestAMachineDialNeverHoldsTheGate`: a configured machine whose every
  dial hangs; a hello, a policy transition, a second hello and an HTTP route
  that builds a caller each complete within 3 s; the gate is free.
- `TestAHangingMachineDoesNotBlockWorkOnAnother`: with that dial hanging, a
  plain message on a verified machine is acknowledged within 3 s.
- `TestANotAllowedOfflineMachineHasNoBearing`: not dialled by the verifier;
  not paused; mint, creation and a send succeed.
- `TestANotAllowedMachineIsNotStartPendingAndFollowsTheSelection`: the live
  case across a restart (recorded, deselected, every dial hanging): not
  pending, never dialled, a send commits. Selected: identified, paused, no
  work on it. Deselected: no bearing at once.
- `TestAMachinePendingAtStartPausesApprovalsAndItsOwnWorkOnly` (C): mint
  refused and hello paused. A send on a verified machine commits and is
  written to its runner. A send on the pending machine is refused, nothing is
  queued, and the words name it. When it answers, everything resumes.
- `TestAnUnreachableMachineIsRetriedWithBackoffAndLoggedRarely` (D, fake
  clock): waits 5, 10, 20, 40, 80, 160, 320 s, then 10 min; one dial per
  retry; 5 log lines over 11 attempts and 40m35s; one "answers again"; no
  retry once verified.

Existing tests changed (they opened a socket before any machine was
identified, and relied on the hello identifying the machines inline under the
gate, which is exactly what A removes): `TestEnrolmentAndRemovalReachTheDevicesSocketsAtOnce`,
`TestTheSocketDecodesStrictlyAndStaysUsable`, `TestAtMost32ThreadSubscriptions`
and `TestASlowSocketIsDroppedWithItsSubscriptions` now identify the machines
first (`identifiedFirst`). `TestApproveHereFollowsTheCallerOnAnOpenSocket`
accepts a `paused` hello before `other_device` when a machine is added under
an open socket. Their assertions are otherwise unchanged. The tests of the
third, fourth and fifth revisions (quarantine, latch, restart fail-closed,
lease and gate-mark rule) pass unchanged.

Undo checks (each fix undone alone, its test run, then restored):

- A (inline identification under the gate restored, guard off):
  `TestAMachineDialNeverHoldsTheGate` fails ("the first hello did not
  complete within 3s"). Both A tests failed on the released code before any
  change.
- B (scope = every configured machine): both B tests fail (bootstrap paused;
  the deselected machine start pending).
- C (pending refuses every commit): the C test fails with "approvals are
  paused; try again" on the verified machine.
- D: a fixed 30 s retry fails on the wait sequence; logging every failure
  fails on the one-line-per-10-minutes bound.

## Commands and results

All in the prescribed container, `golang:1.26`, `--cpus 1.5`, load checked
first.

Full run (build, vet, `go test -race -count=1 ./internal/... ./cmd/... ./test/chatflow/...`,
`go test -count=1 ./test/arch/...`) after the last commit:

```
gofmt:[]
ok  internal/agent  ok internal/agent/claude  ok internal/chatwire  ok internal/config
ok  internal/httpapi 6.018s  ok internal/hub  ok internal/runner  ok internal/runnerbin
ok  internal/setup  ok internal/sshx  ok internal/store  ok internal/themes
ok  internal/threads 4.996s  ok internal/threads/memstore  ok internal/tlsx
ok  internal/transcribe  ok internal/tsnode  ok cmd/papaya  ok cmd/papaya-runner
ok  test/chatflow 51.596s  ok test/arch 0.619s
```

`go test -race -count=30 ./internal/httpapi/`:

```
ok  github.com/martoast/papaya/internal/httpapi  104.454s
```

One earlier full run (after A and B) had `internal/threads`
`TestDetachAndReattach` time out under load ("timed out waiting for the thread
offline, then online again"). That package was untouched at the time; the
test passed 5 times alone under `-race`, and in the final run.
