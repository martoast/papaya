# B7, the hub's browser-facing side of chat

Branch `chat-core-b7`. Everything here is behind `PAPAYA_CHAT=1`; without it
the server is exactly what it was.

## What exists

| File | What it is |
|---|---|
| `internal/hub/ws.go` | `Socket`, `UpgradeSocket`, `SocketOptions`: a second kind of WebSocket served by the same single write pump (origin check, bounded queue by frames and bytes, pings). `Send` returns false when the client was dropped. The terminal socket is unchanged (its queue is still count-bounded only). |
| `internal/tsnode/auth.go` | `Caller.NodeID` (WhoIs `Node.StableID`) and `NodeIDFrom(ctx)`. |
| `internal/setup/store.go` | `Settings.Devices`, settings version 2, `EnrollDevice` (with an atomic first-device mode), `RemoveDevice`, `Device`, `ValidNodeID`. |
| `internal/config/config.go` | `Config.Chat` from `PAPAYA_CHAT`, `ChatDBPath()`. |
| `internal/httpapi/chat.go` | `Chat`, `ChatOptions`, `NewChat`, `OpenChat` (SQLite store under the state dir, manager, Claude adapter), route table, the policy barrier on `PUT /api/team` and `PUT /api/setup/machines`, `unavailableRunners`. |
| `internal/httpapi/chat_caller.go` | `agent.Caller` construction (T1), person sessions, `/api/chat/session`, `/api/chat/devices`. |
| `internal/httpapi/chat_nodes.go` | Worker detection by tailnet node id, canonical machine names. |
| `internal/httpapi/chat_http.go` | Visibility (T2), `POST/GET /api/threads`, history, items. |
| `internal/httpapi/chat_ws.go` | `/ws/chat`: per-frame caller, subscriptions, the sidebar poller, `command.status`, the hello frame's `approveHere`. |
| `internal/httpapi/chat_caps.go` | `HelloFrame`, `ChatCapabilities`, the pilot switches (`pilotPlanMode`, `pilotSteer`, `pilotModels`) and `unavailable`, the hub's refusal of what they switch off. |
| `internal/httpapi/routes.go` | Registers the chat routes only when a `Chat` is enabled. |
| `cmd/papaya/main.go` | `enableChat`: nothing at all unless `cfg.Chat`. |
| tests | `internal/hub/socket_test.go`, `internal/setup/devices_test.go`, `internal/tsnode/auth_test.go` (one test), `internal/config/config_test.go` (one test), `internal/httpapi/chat_*_test.go`, `cmd/papaya/main_test.go`. |

## Requirements and the tests that prove them

1. **Reusable socket writer.** `hub`: TestSocketCarriesJSONBothWays,
   TestSocketKeepsTheOriginCheck, TestASlowClientIsDroppedAndSendSaysSo,
   TestTheByteBudgetAloneDropsAClient. TestArchSingleWSWriter passes
   unchanged; the existing terminal tests in `internal/hub` and `test/` pass.
2. **Who is calling (T1).**
   - Caller table, through the real socket path, asserting `forbidden` and no
     `respond` row in the outbox for: login only, enrolled device without a
     session, unknown node, enrolled node that is a session machine, expired
     session, session minted for another node, session for another login,
     session after the device was removed, no node id, a token never minted;
     then the control (enrolled person device, live session) is accepted
     and writes exactly one `respond` row:
     TestOnlyAnEnrolledPersonDeviceWithALiveSessionMayApprove.
   - Bootstrap and enrolment rules, policy bumps, removal:
     TestTheFirstDeviceAndWhoMayEnrolLater; settings level:
     TestOnlyOneFirstDeviceCanBeEnrolled (8 concurrent first enrolments, one
     wins), TestEnrolRefusesWhatCannotBeStored, TestRelabelAndRemove,
     TestDevicesSurviveARestartAndBumpTheVersion,
     TestAVersionOneFileReadsWithNoDevices.
   - Session cookie (HttpOnly, Secure, SameSite=Strict, Path=/, 12 h, 32
     bytes; no Origin or unknown node refused; DELETE ends it):
     TestAPersonSessionCookie.
   - Node id from WhoIs only: TestTheNodeIDComesFromWhoIs.
   - `permMode: full` needs an approver: TestFullAccessNeedsAnApprover.
3. **`/ws/chat`.**
   - Caller rebuilt per frame: TestAnOpenSocketFeelsEveryRevocation (device
     removed, then session expired, on sockets already open; a fresh session
     then succeeds).
   - Policy bump closes a subscription with `forbidden`, and the sidebar
     removes the thread: TestATeammateWhoLosesTheMachineLosesTheSubscription.
   - Strict decoding, connection stays usable:
     TestTheSocketDecodesStrictlyAndStaysUsable. Origin required:
     TestTheSocketNeedsThePage.
   - Snapshot, synced, then events in order; resume from a cursor:
     TestSubscribeGivesSnapshotSyncedThenEventsInOrder.
   - Sidebar snapshot ordering, filtering and live rows:
     TestTheSidebarFollowsThreadsItMaySee.
   - Slow client dropped with its subscriptions:
     TestASlowSocketIsDroppedWithItsSubscriptions. No goroutine left after
     close: TestClosingTheSocketLeavesNothingRunning (the handler returns
     only after both pumps, the poller and every forwarder; `Chat.Wait`).
   - 32 subscriptions: TestAtMost32ThreadSubscriptions.
4. **HTTP routes / T2.** TestAnotherOwnersIDsAnswerAsMissing: another
   owner's thread, item and cursor, a malformed cursor and a bad limit on a
   hidden thread all give byte-identical 404 bodies to a missing id; an admin
   sees the teammate's thread and item; a cursor from thread B is refused on
   thread A even for the admin; the socket answers subscribe, send and
   respond (including a mixed own-thread/foreign-request pair) exactly as for
   missing ids.
5. **Switch.** `cmd/papaya`: TestWithoutTheSwitchChatDoesNotExist (eight chat
   routes 404, state dir stays empty), TestWithTheSwitchTheStoreLivesInTheStateDir
   (`chat/` is 0700, `papaya.db` exists). `internal/config`:
   TestChatIsOffUnlessAskedFor. `unavailableRunners`:
   TestTheUnavailableRunnerClientRefusesEverything.

## Hardening before review (second pass)

New code: `internal/httpapi/chat_nodes.go`; tests in
`internal/httpapi/chat_harden_test.go` and `chat_internal_test.go`. Each
change below was checked by undoing it: the named tests then fail (and pass
again with it restored).

1. **Workers by node id, not name.** Every machine Papaya runs work on (setup
   machines by full name when they have one, `PAPAYA_HOSTS`, open tab hosts,
   chat thread machines) is resolved through the tailnet status
   (`ChatOptions.Tailnet`, default the Server's own; cached 10 s by
   `TailnetTTL`) to stable node ids, and the caller's WhoIs node id is
   compared with them. The machine list is read fresh on every check. A
   status failure, or an unreadable thread list, makes every node a worker.
   Tests: TestAWorkerIsRecognisedByNodeIDNotByName (same short name on two
   tailnets), TestAnEnrolledDeviceMadeAMachineIsAWorkerAtOnce (no status
   re-read needed), TestATailnetStatusFailureMakesEveryDeviceAWorker,
   TestMachinesResolveToNodeIDs. Undo (fail open; short names; machine list
   cached): each fails.
2. **Authority-bearing settings routes (12 T1).** With chat on and at least
   one device enrolled, `PUT /api/team` and `PUT /api/setup/machines` need
   `MayApprove(now)`; otherwise 403 "this change needs an enrolled device
   with an active session; make it from your enrolled device", and no
   policy bump. A member still gets the admin check's `forbidden`. No device
   enrolled, or chat off: admin role only, as before. Tests:
   TestTeamAndMachinesNeedAnEnrolledDeviceOnceOneExists,
   TestWithChatOffTeamAndMachinesAreTheAdminsAsBefore. Undo: fails.

   **Every route that changes who may do what:**

   | Route | Guard when chat is on |
   |---|---|
   | `PUT /api/team` | admin; plus a person device once one is enrolled; bumps policy |
   | `PUT /api/setup/machines` | admin; plus a person device once one is enrolled; bumps policy |
   | `PUT /api/chat/devices/{nodeId}` | admin, Origin; a person device (or the first-device bootstrap); bumps policy |
   | `DELETE /api/chat/devices/{nodeId}` | admin, Origin; a person device; bumps policy |
   | `POST /api/setup/join` | unchanged (run by the machine itself from a shell; it can only add or describe the calling machine, which makes it a worker); bumps policy |
   | `POST /api/threads` with `permMode: full` | Origin; a person device |
   | socket `request.respond`, mode raises | the manager's `MayApprove` check, caller rebuilt per command |

   Not authority-bearing (read and left alone): `POST /api/setup/test`,
   `/complete`, `/seen`, themes, the voice key (billing, admin only).
3. **Admin visibility = the terminal rule.** `sees()` became
   `seesOwned(scope, owner, host)`; terminals and threads both call it
   (terminal results unchanged: `test/team_test.go` passes untouched).
   `chatSees` applies it to the sidebar, list, history, items, subscribe and
   every command, after resolving request, run and item ids to their thread.
   Tests: TestAnAdminSeesMembersThreadsNeverAnotherAdmins (list, history,
   item, subscribe, send, stop, answer, rename; byte-identical to missing),
   plus the existing TestAnotherOwnersIDsAnswerAsMissing. Undo (admin sees
   all): fails.
4. **Account claim on the effective identity (12 T3).** `AccountResolver`
   (`ChatOptions.Accounts`); the built-in one answers "cannot resolve the
   account on <machine> yet", and creation is refused with 503, nothing
   written. Key: canonical machine (setup name) + uid. Order: every check
   (including the owner's name being free) before the claim; the claim
   last before `CreateThread`. Tests: TestAThreadNeedsTheAccountsIdentity,
   TestTwoNamesForOneAccountAreOneClaim, TestTheBuiltInAccountResolverRefuses.
   Undo (fall back to the name): both fail.
5. **thread.closed codes.** Only `not_found`, `behind`, `forbidden`. Limit:
   `forbidden`, error "too many subscriptions on this connection (32)". A
   subscription the manager ends is resubscribed once from the last seq
   forwarded (the client sees only the catch-up); if it fails or ends again
   before reaching live frames: `not_found` when the thread is gone or
   hidden, else `behind`. Tests: TestAtMost32ThreadSubscriptions,
   TestASubscriptionTheManagerEndsIsResumedOnceThenExplained. Undo: fail.
6. **Concurrent commands.** At most 8 in flight per socket, up to 64 queued
   (then `busy`); a lane per thread keeps arrival order; subscription frames
   are handled by the read loop and never wait for a command; the caller is
   rebuilt when a command starts. Tests:
   TestAStopIsNotHeldUpByABlockedSendOnAnotherThread,
   TestTwoCommandsOnOneThreadKeepTheirOrder,
   TestAtMostEightCommandsRunAtOnceOnASocket. Undo (sequential; no lanes;
   no bound): each fails.
7. **Origin and cookie negatives.** Missing and foreign Origin refused, with
   nothing changed and no cookie set, on `/ws/chat`, `POST`/`DELETE
   /api/chat/session`, `PUT`/`DELETE /api/chat/devices/*`, `POST
   /api/threads`: TestStateChangingChatRoutesRefuseAMissingOrForeignOrigin.
   Cookie attributes: TestAPersonSessionCookie. A valid cookie from another
   node is refused, cannot end the session (`DELETE` used to end any session
   whose token it named: fixed), reveals nothing and does not extend it:
   TestASessionCookieFromAnotherNodeIsRefused. Undo (no Origin check on
   threads; unbound `endSession`): fail.

## Third pass: command status, no plan mode, capabilities

Merged `origin/chat-core-b6` (thread manager: mode transitions, fences,
`command.status` in `internal/agent/wire.go`). No conflicts, and nothing in
this package had to change for it.

Tests in `internal/httpapi/chat_caps_test.go`. The fixture now gives the chat
and the manager a store that counts every write call (`countingStore`), and
`dial` requires the first frame of a connection to be a strictly decoded
hello.

1. **`command.status`.** Answered by the read loop with one ack: the
   receipt's ack as the manager stored it (`threads.receiptOf` stores the
   whole `agent.Ack` as JSON, so decoding gives every field back), looked up
   with `GetReceipt(caller.Login, clientId)`; otherwise `{ok:false,
   code:"unknown", error:"no record of this command"}`. Another login's id
   answers the same. A store read error answers `busy`. Tests:
   TestCommandStatusGivesBackTheFirstAck (a send that started a run, a
   carried-out answer, an `already_answered` refusal with `by`, all compared
   whole, also from a second socket),
   TestCommandStatusIsUnknownForOthersAndWritesNothing (a rename and a
   manager-refused send compared whole; a never-sent id twice and two of
   another login's ids answer unknown; write calls and events counted before
   and after; no receipt for the asked ids).
2. **No plan mode in the pilot.** `planModeAvailable()` (chat_caps.go) is
   the one check: `POST /api/threads` with `permMode: plan` answers 422
   `{"error":"plan mode is not available yet"}` before the caller, the
   account or the manager are touched; `thread.set` with `permMode: plan`
   answers `{ok:false, code:"invalid", error:"plan mode is not available
   yet"}` before the thread is looked up. Test: TestThePilotRefusesPlanMode
   (both entry points; no write call, no event, no receipt, threads
   unchanged; hello says `planMode: false`).
3. **Capabilities.** The first frame of every connection is `{"type":
   "hello", "capabilities": {...}}`, sent before any other goroutine of the
   socket starts. `commandStatus` true; `planMode` from
   `planModeAvailable()`; `steer` = Claude adapter `Capabilities().Steer`
   AND `pilotSteer` (false); `queueEdit` false (the manager refuses
   queue.edit); `attachments` false (no upload route, the manager refuses
   them); `approveHere` = `caller.MayApprove(now)`; `models` from
   `pilotModels`, the one list, until the catalog of document 11. Every
   caller rebuild of the socket (each frame, each queued command, each
   resubscription) and a 30 s ticker (`ChatOptions.NewCapsTicker`)
   recompute `approveHere`; a change sends a new hello. Rebuilds are
   numbered so a slow one cannot overwrite a newer answer. The hub refuses
   what the hello switches off, as `invalid`, before the manager and
   without a receipt: steer sends, `queue.edit`, sends with attachments, and
   plan mode. Tests: TestEveryConnectionStartsWithHello (five callers, whole
   frame compared, no second hello without a change),
   TestApproveHereFollowsTheCallerOnAnOpenSocket (an enrolled device made a
   machine and back, then its session expiring: each a new hello on the
   ticker; an unticked socket learns the expiry on its next frame, before
   the answer; a tick with no change sends nothing),
   TestUnavailableCommandsAreRefusedAsInvalid (steer, queue.edit,
   attachments: exact acks, no write, no event, no receipt; a plain send
   still works).

**Proposed addition to `internal/agent/wire.go`** (the contract owner's
file; the hub defines it locally as `httpapi.HelloFrame` until then):

```go
// FrameHello is the first frame of every /ws/chat connection, and is sent
// again when its content changes.
FrameHello = "hello"

// HelloFrame says what the hub supports for this caller on this connection.
type HelloFrame struct {
	Type         string       `json:"type"` // FrameHello
	Capabilities Capabilities `json:"capabilities"`
}

// Capabilities: the browser offers only what is true here.
type Capabilities struct {
	CommandStatus bool     `json:"commandStatus"`
	PlanMode      bool     `json:"planMode"`
	Steer         bool     `json:"steer"`
	QueueEdit     bool     `json:"queueEdit"`
	Attachments   bool     `json:"attachments"`
	ApproveHere   bool     `json:"approveHere"`
	Models        []string `json:"models"`
}
```

and `"unknown"` added to the `Ack.Code` comment (the answer of
`command.status` with no receipt).

## Commands and results

The required command, three times in a row after the last commit, all exit
0 with `gofmt -l` printing nothing:

```
flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v <worktree>:/src -w /src golang:1.26 sh -c 'gofmt -l cmd internal test | head; go build ./... && go vet ./internal/... ./cmd/... && go test -race -count=1 ./internal/httpapi/... ./internal/hub/... ./internal/setup/... ./internal/tsnode/... ./internal/threads/... ./internal/config/... ./cmd/papaya/... && go test -count=1 ./test/arch/... && go test -race -count=1 ./test/...'
ok  github.com/martoast/papaya/internal/httpapi
ok  github.com/martoast/papaya/internal/hub
ok  github.com/martoast/papaya/internal/setup
ok  github.com/martoast/papaya/internal/tsnode
ok  github.com/martoast/papaya/internal/threads
ok  github.com/martoast/papaya/internal/threads/memstore
ok  github.com/martoast/papaya/internal/config
ok  github.com/martoast/papaya/cmd/papaya
ok  github.com/martoast/papaya/test/arch
ok  github.com/martoast/papaya/test
ok  github.com/martoast/papaya/test/arch
```

The undo checks used the same container form with `go test -race -run
<names> ./internal/httpapi/`. `test/integration`, `test/live` and
`test/tailnet` are behind build tags (a real OpenSSH server, a real host, a
real tailnet) and were not run.

## Known limits

- **A session minted after a socket opened does not reach that socket.**
  The socket's credential is the cookie of its upgrade request; taking any
  live session of the same login and node instead would let any program on
  the device (which can set any Origin) approve. `approveHere` therefore
  turns true on an open socket only when its own session becomes usable
  again (its device stops being a worker); after minting, the page must
  reconnect, and the new connection's hello says true.
- **`command.status` knows only what the manager decided.** A command the
  hub refused before the manager (missing or hidden thread, an unavailable
  feature, a busy socket), a `busy` answer, and a receipt older than the
  store keeps (24 h) all answer `unknown`. The hub's own refusals are
  deterministic (the same command is refused the same way again), but the
  browser cannot tell them from a lost command by status alone.
- **`command.status` does not wait** for a command still running on the
  same socket: asked too early, it answers `unknown` and the command's own
  ack follows.

- **Commands can still commit just after a revocation.** The manager leaves
  `Batch.ExpectPolicy` at 0 (`internal/threads/batch.go`), so a command whose
  caller was built just before a revocation can still commit. The caller is
  now built when a queued command starts (not when it arrived), which
  narrows the window but does not close it. Holding the gate's read side
  across `Do` would close it but would stall every revocation behind a slow
  command.
- **No passkey.** A machine that is both a desk and an agent host cannot
  approve (it is a worker), as 12 T1 Part 3 decides.
- **Sessions are in memory** and lost on restart (the browser mints again).
  At most 256 are kept; the oldest goes first. They are never extended.
- **The sidebar polls.** The manager has no "any thread changed" hook, so
  each socket's sidebar reads `ListEventsAfter` every 250 ms (injectable
  ticker); overflow or a pruned cursor sends a fresh snapshot. A deleted
  thread whose events go with it is not noticed. The machine list is sent
  with the snapshot only.
- **The runner client and the account resolver are stand-ins.**
  `unavailableRunners` fails every call, and the built-in `AccountResolver`
  resolves nothing, so **a hub built today refuses every thread creation**
  with 503 "cannot resolve the account on <machine> yet". Tests inject a
  resolver. The real one must run `id -u` through the runner client.
- **The claim can outlive a failed creation.** The store has no call to
  release a claim (and does not say whether this request created it), so
  the claim is taken last, after every check that can refuse (visibility,
  account rules, full-access authority, the identity, the name being free).
  What remains: `Manager.CreateThread` failing after the claim (a storage
  error, or a concurrent request taking the same name between the check and
  the insert) leaves the claim with the requesting owner. Only that owner
  can then use the account until an admin reassigns it (not built).
- **The canonical machine** for a claim is the setup machine's name (matched
  by its name or full name, any case), else the host as typed, lowercased.
  A host reached by an address and by a name not in setup is two machines.
- **Why a subscription ended is guessed.** `threads.Subscription` does not
  say whether the subscriber fell behind or the actor stopped; the hub
  resubscribes once either way (section "5" above).
- **Tailnet status reads** are cached 10 s; while the source fails, every
  enrolled device is a worker (no approvals) whenever any machine is
  configured. Without any status source (a Server built with none) the same
  holds permanently.
- **`POST /api/setup/join`** bumps the policy but is not gated by a person
  device (see the list of authority-bearing routes).
- **The Secure cookie** is not stored by a browser on a plain-HTTP page, so
  approvals need Papaya served over HTTPS.
- **The host list** for the sidebar is produced by running the existing
  `listHosts` handler on a recorder, to reuse its scope rules without a
  second copy. It should become a `hostsFor(ctx, scope)` function both use.

## Contract problems found

- `internal/agent/wire.go`, `ClosedFrame.Code`: the closed set
  `not_found | behind | forbidden` is now all the hub sends; the 32-thread
  limit is `forbidden` with an explanatory `error`. The comment should say
  that `forbidden` also covers "refused by a per-connection limit".
- `internal/threads`: `Subscription` should expose why it ended (behind,
  thread stopped, manager closed), so `thread.closed` can say so.
- `internal/threads/batch.go`: authority-bearing batches should carry
  `ExpectPolicy = caller.Policy` (the store already enforces it); without it
  the gate of 12 T7 cannot be complete at the commit.
- `internal/threads`: a hook for "a thread's row changed" (or a hub-wide
  event fan-out) would replace the sidebar's polling.
- Visibility: the hub now applies 09-teams 9.1 (an admin sees members'
  threads, never another admin's) before every manager call, but
  `threads.visible` is still "owner or any admin". The manager should take
  the stricter rule (or a visibility function from the hub) so a future
  caller of the manager cannot skip it.
- `store.Store` has no `ReleaseMachineAccount` (or a "created" result from
  `ClaimMachineAccount`), so a claim cannot be undone when the creation
  after it fails; and no call creates a thread and claims in one
  transaction.
- `docs/chat/02-protocols.md` 2.3 says "Auth is unchanged: tailnet identity",
  while 12 T1 requires an allowed browser Origin on the socket; the socket
  now refuses a handshake with no Origin. 2.3 should say so.
- `internal/agent/wire.go` has no frame type for `pong` (only the constant);
  the hub sends `{"type":"pong"}`.

## Second revision, answering reviews/chat-core-b7-5f9aa03.md

Merged `origin/chat` first (no conflicts). Scope as narrowed by
`reviews/b7-scope-ruling.md`. Every change below was checked by undoing it
alone: the named tests then fail, and pass again with it restored (the undo
list and its results are under "Commands and results" below).

| Finding | Change | Tests |
|---|---|---|
| 1. Commit under revoked authority | `internal/threads`: every batch of a mutating command, and the announcement of a new thread, carries `ExpectPolicy = caller.Policy`; the store's refusal answers `forbidden` "your access changed ... retry" with **no receipt**, so the retry is decided for a caller built afresh. Expiry: the manager checks `MayApprove` with its own clock when it builds the decision (unchanged, now tested while a command waits). `internal/httpapi/chat_policy.go`: every change of who may do what (team, machines, join, device enrol and removal, ending a live session, a machine quarantined, a changed identity accepted) takes the gate's write side, **bumps the policy version first**, refuses with 503 and applies nothing if that fails, then applies. Thread creation re-authorises after its remote lookups (visibility and role through the member rules, `MayApprove` for full access, policy version unchanged) under the gate's read side held across the claim and the creation. | threads: TestADecisionCannotCommitUnderARevokedPolicy, TestASendCannotCommitUnderARevokedPolicy, TestCreateThreadRefusedUnderARevokedPolicy. httpapi: TestADecisionHeldBeforeItsCommitDiesWithTheAuthority (member removed, device removed, session revoked: no answer, no receipt, no outbox row), TestADecisionWaitingWhileItsSessionExpiresIsRefused, TestACreationHeldInItsLookupDiesWithTheAuthority (the three, plus session expired: no thread, no claim), TestAFailedPolicyBumpRefusesTheChange |
| 2. Revoked socket drains frames | `hub.Socket.SendGuarded`: an optional guard the single writer asks at dequeue, immediately before the bytes; terminal frames carry none. `chat_guard.go`: snapshots, events, stream, synced, sidebar rows, acks carrying run/item/answerer and command status are queued with the policy generation they were authorised under; same generation costs one atomic load; a newer one re-checks principal and visibility (cached per generation); a failed frame is dropped and its subscription ends `forbidden` (the sidebar resends a snapshot). | hub: TestAGuardIsAskedAtDequeueAndDropsTheFrame. httpapi: TestQueuedFramesOfARemovedMemberAreNeverWritten, TestQueuedFramesOfAThreadNoLongerVisibleAreNeverWritten (writer stalled on the snapshot, an event queued behind it; bytes inspected) |
| 3. First enrolment | `setup/bootstrap.go`: single-use enrolment code (256 random bits, SHA-256 stored in its own file beside the settings, bound to one login, 15 min, constant-time compare, removed on use). `Bootstrap.Consumed` (settings v3) is set by the first enrolment and kept when the last device is removed; from then on team and machine writes need an approving session, devices or not. Codes are issued only by `papaya chat-enrol-code` on the hub host. | setup: TestAnEnrolmentCodeWorksOnceForItsLoginBeforeItExpires, TestRemovingTheLastDeviceKeepsTheBootstrapConsumed, TestAVersionTwoFileWithDevicesHasUsedItsBootstrap. httpapi: TestTheFirstDeviceAndWhoMayEnrolLater (direct self-enrolment, other login, replay, expired), TestRemovingTheLastDeviceDoesNotReopenTheBootstrap (then recovery works once). cmd: TestTheOperatorCommandIssuesAnAuditedSingleUseCode |
| 4. Unresolved workers | `chat_nodes.go`, `tsnode/identify.go`: each configured target (setup machines, PAPAYA_HOSTS, terminal tab hosts, thread machines) has a persisted verified identity from the endpoint actually dialled: the tailnet's WhoIs of the reached address (node id), or, outside the tailnet, the address and SSH host key. A dial or status answer alone never classifies a target. Rule below. | TestAnUnresolvedTargetQuarantinesApprovals, TestAnEnrolledWorkerReachedThroughAnAliasIsAWorker, TestAVerifiedTargetWhoseEndpointChangesIsQuarantinedAgain, TestAnEnrolledDeviceMadeAMachineIsAWorkerAtOnce; tsnode: TestAHostIsIdentifiedByTheAddressItWasDialledAt; setup: TestMachineIDsSayExactlyOneThing |
| 5. Account claim | One canonical target from the verified identity (the setup machine with that node id, else the host first recorded for it) is the account resolution's machine and the thread's `Machine`; the claim is keyed on the identity itself (`node:<id>`, or `ssh:<hostkey>@<address>`) and the resolved uid. Claim last, with a journal (`chat/claims-pending.json`): a failed creation is reported at once (log, audit `machine.claim.stranded`), a crash is found by `Chat.CheckClaims` at start. Accounts used by another person's terminal tabs are refused. Single-person pilot, below. | TestNameAndAddressAliasesAreOneTarget, TestTerminalTabsOfOtherOwnersMakeAnAccountShared, TestAFailedCreationAfterItsClaimIsReportedAndRecovers, TestThePilotRefusesASecondPerson, TestThePilotTurnsChatOffWithASecondPerson; config: TestChatIsOffUnlessAskedFor |
| SHOULD a | With chat on, `PUT /api/team` and `PUT /api/setup/machines` need the page's Origin. Exception: `POST /api/setup/join` is run from a shell on the joining machine (no browser, so no Origin) and can only add or describe that machine, which makes it a worker. | TestTeamAndMachineChangesNeedThePageEvenWithASession |
| SHOULD b | `threads.Config.Visible` narrows the manager; the hub passes its rule (`Chat.Visible`). A hidden thread, and a hidden thread's request, answer exactly as missing ones. | threads: TestAHiddenThreadAnswersAsAMissingOne |

`internal/threads/rules_test.go` asserted `ExpectPolicy == 0` for a decision,
which is the defect; it now asserts the caller's version.

**The finding-4 rule (strict).** While any configured target has no verified
identity, or was verified and now answers differently (other node, address
or host key: `Changed`), no device may approve anywhere, sessions already
minted included, and no thread can be created on that target. Otherwise a
device is a worker exactly when its node id is the verified node id of a
configured target; every alias of that node is the same node. New targets
are identified inline the first time they are needed (retried at most every
30 s while failing), all targets again every 10 minutes, after every save of
the machine list, and on demand (`POST /api/chat/machines/verify`). A
re-verification that finds a different answer quarantines the target as a
policy change; only an admin's `{"accept": [hosts]}` takes the new identity,
from an enrolled device with a live session whose node is neither a
configured machine's (old identities counted) nor one of the new identities:
the one decision that must pass through the quarantine.

**Recovery procedure (lost last device, or the first enrolment).** On the
hub host, as the user Papaya runs as: `papaya chat-enrol-code [-login L]
[-ttl 15m]` (in a container: `docker exec <container> papaya
chat-enrol-code`). It reads the state directory from the same environment
as the server, binds the code to the login Papaya was signed in with
(recorded at start; `-login` for a tagged node), appends
`device.enrol.code.issue` to the audit trail (if that fails the code is
withdrawn), and prints the code on its own terminal. On the phone, signed in
to the tailnet as that login, `PUT /api/chat/devices/<own node id>` with
`{"label": ..., "proof": "<code>"}` enrols it once. The server never prints
a code; at start it prints only the instruction to run the command.

**The pilot gate.** `PAPAYA_CHAT=1` requires `PAPAYA_CHAT_PILOT=single-person`
(config validation). `pilotOnePerson` in `chat_caps.go` is the one place it
is enforced: chat is on only while exactly one authorised human principal
exists across the admin list and the team (a tag admin counts as unknown
people). A team save that adds anyone is refused (409) while chat is
enabled; if the settings reach two people any other way (a reload, an edit,
a start), every chat route answers 503 "chat is off", open sockets end on
their next frame, queued frames are dropped, and terminals are untouched.
Full T3 for several people (shared terminal accounts, new terminal access to
a claimed account, reassignment) is out of this candidate. The built-in
account resolver still refuses, so no thread is created on a real hub yet.

**Contract requests** (not edited here):

- `store.Store`: create a thread and claim its account in one transaction
  (`Batch.Claim *MachineClaim{Machine, Identity, Owner}` applied by a
  `CreateThread(ctx, t, Batch)`), or at least
  `ReleaseMachineAccount(ctx, machine, identity, owner)` and a `created`
  result from `ClaimMachineAccount`. Until then the journal reports; in the
  single-person pilot a stranded claim belongs to the only person and their
  retry uses it (tested).
- `agent.Capabilities`: `CreateThread bool` and a reason, so the hello frame
  says when creation is off (the route refuses with a message meanwhile).
- `internal/runner`: the runner writer's equivalent of the dequeue check
  (12 T7) before an outbox row is handed to the runner, and a check that the
  endpoint dialled for real work still matches the verified identity.

**Limits that remain.** A changed identity is detected by re-verification
(every 10 minutes, on a machine save, on demand), not at each SSH dial of a
terminal tab (`internal/sshx` was out of scope). Frames already handed to the
connection before a revocation took the gate are not recalled (12 T7). The
dequeue check holds the gate's read side for the check, not across the
network write, so a stalled client cannot stall a revocation. A machine
re-verified as a new node does not record the identities it had before
`Changed`; acceptance replaces it. Sessions are still in memory.

### Commands and results (second revision)

Undo checks, each fix removed alone (`.undo/run.sh`, not committed), same
container form with narrow `go test -run`: ExpectPolicy (threads and hub
tests), bump first, creation re-authorisation, session end as a policy
change, dequeue guard (httpapi and hub), single-use code, bootstrap
consumed, quarantine, changed endpoint, alias, canonical target, shared
account, second person refused, chat off, stranded claim report, Origin,
manager visibility: every one failed its tests (exit 1), and passed again
restored.

## Third revision, answering reviews/chat-core-b7-452bf5b.md

Merged `origin/chat` first (the contract follow-ups in `internal/agent/wire.go`;
no conflicts; build and the full test command passed before any change).
Every interleaving the review names is a test that holds the system at that
point with hooks and channels (no sleeps); each fix was undone alone and its
tests failed (list under "Commands and results").

| Finding | Change | Tests |
|---|---|---|
| 1. Old authority with the new version | `chat_caller.go`: one function builds every `agent.Caller` (`authorise`): scope (membership, role), device enrolment, worker standing, approvals paused, the person session, the policy version and the approval state, all under the gate's READ side. Every site goes through it: socket open (hello), per-frame rebuild, a queued command as it starts, the slow hello recomputation, the HTTP routes, the session mint; sites that already hold the gate (policy changes under the write side, creation's re-authorisation under the read side it holds across claim and creation) call `authoriseLocked`. Transitions unchanged: write side, durable bump, raise `gen`, apply, release. The store compare at commit stays. | httpapi: TestACallerCannotBeBuiltInsideAPolicyTransition (member removed, device removed, session revoked: a hook inside the transition between the bump and the change; a command sent then waits for the gate and never builds a caller inside it; the caller it builds after has the new version and cannot approve; the request stays unanswered), plus the second revision's TestADecisionHeldBeforeItsCommitDiesWithTheAuthority (old version) |
| 2. Expiry after the decision check | `store`: `Batch.NotAfter` (unix ms; 0 none), checked against the store's own clock inside the commit's transaction before any write; past it the whole batch is refused with `store.ErrExpired` (equal allowed). `threads`: every batch of a mutating command whose caller may approve when it is decided, and the announcement of a thread created with that authority, carries `NotAfter = SessionExpiresAt - 1` (the last millisecond `MayApprove` holds; it is strict); `ErrExpired` answers `forbidden` "your confirmation expired; confirm it is you and try again", no receipt. **Eviction: refused, never evicted.** A mint at the per-login cap (32; 256 over all logins) answers 429 `{"error", "code": "forbidden"}`; no live session is ever removed except by `DELETE /api/chat/session` or device removal, both policy transitions. | store: TestNotAfterIsCheckedInsideTheTransaction; memstore: TestNotAfterIsCheckedAtTheCommit; threads: TestADecisionCannotCommitAfterItsSessionExpires; httpapi: TestAnApprovalHeldPastItsSessionsEndDoesNotCommit (held after the manager's check, before the commit; clock to the session's end; released: still pending, no respond row, no receipt, no policy move; a fresh confirmation then commits), TestTheSessionCapRefusesAMintAndEvictsNothing (an approval in flight on an existing session commits while the next mint is refused) |
| 3. Dequeue check and handoff | `hub.Guard` is `func() (ok bool, release func())`: the writer keeps what the guard holds until `WriteMessage` returns, then calls release. `chat_guard.go`: the guard takes the gate's read side, checks, and on success keeps it across the write; on failure releases it before ending the subscription. Guarded writes have their own deadline (`ChatOptions.SocketWriteTimeout`, default 5 s; `hub.SocketOptions.HandoffWriteTimeout`); a missed deadline closes the socket and the hold is released. Terminal frames: no guard, same deadline and path as before. | hub: TestAGuardHoldsItsGateFromTheCheckThroughTheWrite (gate held between check and write; the revocation waits; the next frame is dropped), TestAStalledHandoffHitsItsDeadlineAndFreesTheGate (a connection whose write blocks until its deadline: socket closed, gate freed, revocation proceeds); httpapi: TestARevocationWaitsForAFrameBetweenItsCheckAndItsWrite (writer held after the check: the gate is not free, a member removal waits for the write side; released: the transition's bump observes the write already returned; the snapshot is written, the queued event is not, `thread.closed forbidden`) |
| 4. Execution bound to the verified endpoint | A thread's `Machine` (the runner target) is now the verified identity key (`node:<id>` or `ssh:<host key>@<address>`), never a name; the address is resolved at dial time from the recorded identities (setup machine name preferred). `chat_target.go`: `Chat.DialTarget(ctx, target, user)` is the one way to a connection for chat work; it installs an `sshx.ConnVerifier` that checks the connection itself (tailnet: WhoIs of the address the connection reached must name the verified node; plain SSH: presented host key and address). `AccountResolver.EffectiveUser(ctx, *TargetConn)` receives that checked connection (the shared-account check too); the built-in resolver still refuses, and with no `ChatOptions.Targets` nothing is dialled. A mismatch quarantines the dialled host before anything is sent (policy transition) and refuses the work. `quarantine` fails closed: under the write side the in-memory latch is set first; only when the bump and the save both persist is it lifted; while it holds, approvals are paused install-wide and the host is unusable; a later quarantine or verification of that host that persists lifts it. The old fallback (generation raised outside the gate, record possibly left trusted) is gone. Visibility for members maps the key back through their machines' recorded identities. | httpapi: TestARetargetBetweenVerificationAndDialSendsNothing (no connection handed out, quarantined, policy raised, approvals `paused`, mint refused, `DialTarget` refuses the retargeted key and accepts the box; acceptance resumes), TestAQuarantineThatCannotBeRecordedFailsClosed (identity save fails / bump fails: record still trusted on disk, latch keeps approvals off and the target unusable; persistence restored: verification records the quarantine, acceptance recovers), TestAliasesResolveToOneCheckedKey; sshx: TestAVerifiedConnectionIsCheckedBeforeUse, TestARefusedEndpointIsClosedAndTyped |
| SHOULD: claim journal | `CheckClaims` reads the journal without removing it; an entry leaves only once reconciled (thread found, or claim reported); a failed read keeps it and every later one. | TestAFailedReconciliationKeepsTheClaimForTheRetry (a journalled claim, a restarted Chat on the same state dir, reconciliation fails once, the retry recovers the same entry, then it is gone) |

**Contract follow-ups.** `command.status` answers `agent.CommandStatusFrame`
(found with the stored ack / none, also for another login's id / error when
the lookup fails), never an Ack (TestCommandStatusGivesBackTheFirstAck,
TestCommandStatusIsUnknownForOthersAndWritesNothing,
TestCommandStatusLookupFailureIsAnError). `Capabilities.Approval` is computed
in the same authority as the caller: `here` (MayApprove), `paused`
(configured machine unverified or quarantined, machine list unreadable, or the
latch), `enrol` (an admin on a device that is not enrolled and runs no
work), `other_device` (a worker, or a non-admin on a device that is not
enrolled), `confirm` (enrolled person device without a valid session);
re-sent like approveHere, and at once to a node's sockets when it is enrolled
or removed (TestEveryConnectionStartsWithHello,
TestApproveHereFollowsTheCallerOnAnOpenSocket,
TestTheApprovalStateFollowsEveryTransition,
TestEnrolmentAndRemovalReachTheDevicesSocketsAtOnce). "Confirm it is you" is
below, under "What the page relies on" (TestConfirmItIsYouThroughTheRealHandlers).

### What the page relies on

Device enrolment and "Confirm it is you", as the hub implements them now.

- **Whether chat is there at all**: `GET /api/capabilities` carries
  `"chat": true` exactly when chat is enabled on this hub and serving now
  (switched on, and not switched off by the single-person pilot's rule);
  otherwise `false`. The page shows its Devices menu only when it is true,
  so nothing probes chat routes on a hub without chat. (Added in the fourth
  revision; TestCapabilitiesSayWhetherChatIsServing: on, a server without
  chat, switched off by a second person and on again.)

- **The approval state** in every hello (`capabilities.approval`): `here`,
  `confirm`, `enrol`, `other_device`, `paused` as above. `enrol` exactly when
  this device is not enrolled, is not a worker, approvals are not paused,
  and the caller is an admin (only admins reach the enrolment routes).
- **A new hello at once** to every open chat socket of a node after a
  successful enrolment (PUT) or removal (DELETE) of that node: `enrol` moves
  to `confirm` (the PUT mints no session), removal moves back to `enrol` (or
  `other_device`). Other changes still arrive on the next frame or the 30 s
  tick.
- **Refusals are machine-readable.** On `GET/PUT/DELETE /api/chat/devices...`
  and `POST/DELETE /api/chat/session` every 4xx body is exactly
  `{"error": "<words>", "code": "<code>"}`, the code from a closed set defined
  once (`internal/httpapi/chat_codes.go`): `bad_code` (the code is wrong,
  already used or expired; not told apart, one message), `needs_session`
  (needs an approving session on an enrolled device, or to enrol this very
  device a code; also a relabel without a session), `worker` (this device runs
  agents: it can never be enrolled or approve), `not_self` (a code enrols only
  the caller's own node, the path names another), `paused` (approvals paused
  install-wide), `not_enrolled` (a session asked for on a device that is not
  enrolled), `forbidden` (anything else: not an admin, not on the team, no
  page Origin, a malformed body or node id, no such device, the session cap).
  Status codes: 400 malformed, 403 for most, 404 no such device, 409 paused,
  429 the session cap. 5xx bodies are `{"error"}` only (the change could not
  be recorded; retry).
- **The enrolment code's form.** 32 random bytes as unpadded base64url:
  exactly 43 characters of `A-Z a-z 0-9 - _`, the last one canonical (strict
  decoding). The route trims surrounding whitespace and refuses anything else
  as `bad_code` before any lookup (`setup.ValidProofFormat`, which reads
  nothing stored); a well-formed code is compared by its SHA-256 in constant
  time with the stored hash. Single use, 15 minutes, bound to one login,
  issued only by `papaya chat-enrol-code` on the hub host.
- **Enrolling** is `PUT /api/chat/devices/{nodeId}` `{"label", "proof"?}`,
  same origin, admin only: with an approving session (MayApprove) any node;
  with a code only the caller's own node, not a worker, not yet enrolled.
  200 answers the saved device. It mints no session.
- **Relabelling** is a second PUT on an enrolled device and needs an
  approving session on some enrolled device; a code never relabels
  (`needs_session`). Audited as `device.relabel`.
  (TestRelabellingNeedsAnApprovingSession)
- **Confirm it is you** is `POST /api/chat/session`, same origin, body
  ignored: 200 `{"expiresAt": ms}` and the HttpOnly, Secure, SameSite=Strict
  cookie; a socket opened after it says `here`. Refusals: 403 `not_enrolled`,
  403 `worker`, 409 `paused`, 429 `forbidden` (this login holds 32 live
  sessions; none is ever evicted), 403 `forbidden` (off the team, no Origin).
- **The device list**, `GET /api/chat/devices`: an admin gets
  `{"devices": [{nodeId, label, role, enrolledBy, enrolledAt}], "self":
  {nodeId, enrolled, worker}}` (`self.nodeId` says which one is this device);
  a member gets 403 `forbidden`. (TestTheDeviceListForAnAdmin)

Tests: TestEnrolmentRefusalsCarryACode (each code; wrong, malformed, used and
expired give the same `bad_code` message; a malformed attempt leaves the
outstanding code usable; whitespace trimmed), TestEnrolmentAndRemovalReachTheDevicesSocketsAtOnce,
TestRelabellingNeedsAnApprovingSession, TestTheDeviceListForAnAdmin,
TestConfirmItIsYouThroughTheRealHandlers, setup:
TestAnEnrolmentCodeHasOneExactForm.

**Linearisation points.**
- Caller construction: the acquisition of the gate's read side in
  `authorise`; a transition's write side covers its bump and its change, so
  every authority is wholly before or wholly after it.
- Session expiry: the store's clock read inside the commit's transaction
  (`NotAfter`), under the store's writer lock.
- A protected frame: the guard's acquisition of the read side; it is held
  until `WriteMessage` returns, so a revocation is before the check (frame
  dropped) or after the handoff (frame written, not recalled).
- Chat work on a machine: the verifier's check during the SSH handshake of
  the connection that is then used; nothing is sent on a connection before
  it passed.
- A quarantine: the write side's acquisition; the latch is set inside it
  before anything that can fail.

**Bounds.** A slow client delays a revocation by at most the handoff write
deadline (5 s) plus its own check (a settings read, at most one store read
per thread per generation); each socket has its own writer, so slow sockets
write concurrently and the bound does not add up across sockets. While a
revocation waits, new readers wait too (sync.RWMutex), for at most that
bound. An authority build may identify a never-seen machine inline (5 s
identify timeout) under the read side, as before.

**Lock order.** The policy gate before any per-socket (`mu`, `helloMu`,
`authMu`), per-subscription (`cs.mu`), session (`sessMu`), latch, identity
or claim-journal lock. Its write side is never requested while its read
side is held (`writeGate` is called only from transitions, `quarantine` only
outside the gate: creation dials and quarantines before its read-side
section, re-verification never runs under the gate). A guard releases the
read side before it ends a subscription.

**Changes outside the B7 packages.**
- `internal/store/store.go`: `ErrExpired`; `Batch.NotAfter`.
- `internal/store/sqlite.go`: `SQLiteOptions.Now`; the NotAfter check inside
  `CommitBatch`'s transaction. Test: `sqlite_test.go`
  TestNotAfterIsCheckedInsideTheTransaction.
- `internal/threads/memstore/memstore.go`: `SetNow`; the NotAfter check in
  `checkExpectations`. Test: `memstore_test.go` TestNotAfterIsCheckedAtTheCommit.
- `internal/threads/commands.go`, `batch.go`, `manager.go`: `notAfterOf`,
  `batch.notAfter`, the `ErrExpired` mapping (no receipt), `msgExpired`.
  Test: `policy_test.go` TestADecisionCannotCommitAfterItsSessionExpires.
- `internal/sshx/dial.go`: `ConnVerifier`, `EndpointRefusedError`,
  `DialVerified` (Dial calls it with nil). `pool.go`: `AcquireVerified`, the
  pool key carries the verified identity. Existing sshx tests unchanged; new
  `verify_test.go`.
- `internal/tsnode/identify.go`: `Node.IdentifyEndpoint`.

### Commands and results (third revision)

Only the shared container form (`flock ... golang:1.26 ...`), load checked
first. Narrow runs while iterating; then the full command three times in a
row; the new interleaving tests 200 times under `-race`. Results are below.

Baseline (merge only): full command passed. Undo checks, each fix removed
alone, narrow `-run` of its tests: authority under the read side (4 failing),
NotAfter in threads (2), in SQLite (1), in memstore (1), eviction restored
(1), handoff hold in httpapi (1), in hub (1), the endpoint verifier (4), the
fail-closed latch (3), the journal kept until reconciled (1), the enrolment
nudge (1), strict code form (1), the `enrol` state (2), the `worker` code (1),
a code relabelling (1): every one exit 1, and passes restored.

200 runs under `-race` of every new interleaving test (httpapi, hub,
threads, memstore, store, sshx, setup): all ok. The first 200-run found three
test races, fixed in the tests (a revocation signalled before it was queued
on the gate, now awaited with TryRLock; a held call not released on failure;
`pendingRequest` skipping an event that came before its ack). Then the full
command three times in a row:

```
ok  github.com/martoast/papaya/internal/httpapi
ok  github.com/martoast/papaya/internal/hub
ok  github.com/martoast/papaya/internal/setup
ok  github.com/martoast/papaya/internal/tsnode
ok  github.com/martoast/papaya/internal/threads
ok  github.com/martoast/papaya/internal/threads/memstore
ok  github.com/martoast/papaya/internal/store
ok  github.com/martoast/papaya/internal/sshx
ok  github.com/martoast/papaya/internal/agent
ok  github.com/martoast/papaya/internal/agent/claude
ok  github.com/martoast/papaya/internal/config
ok  github.com/martoast/papaya/cmd/papaya
ok  github.com/martoast/papaya/test/arch
ok  github.com/martoast/papaya/test
ok  github.com/martoast/papaya/test/fakeagent
```

gofmt and vet clean each time.

**Limits that remain.**
- No `TargetDialer` is wired in `cmd/papaya` yet: `DialTarget` refuses on a
  real hub, as does the built-in account resolver, so no thread can be
  created there. The runner wiring must obtain its connections through
  `Chat.DialTarget` (the pool is the dialer) and keep the resolver refusing
  until that is proven end to end.
- Terminal tabs still dial without the verifier (unchanged by design); a
  changed endpoint is noticed for them only by re-verification.
- (Closed by the fourth revision, finding 1: a decision whose caller was
  built before a quarantine whose bump failed can no longer commit; the
  commit gate refuses it.)
- A quarantine on mismatch marks the dialled host; other aliases of the same
  node stay trusted (their names still reach the verified node).
- Sessions are still in memory (a restart ends them all).
- Contract requests: unchanged from the second revision (atomic create and
  claim; `CreateThread` capability; the runner writer's dequeue check), plus:
  the runner client must accept a `*TargetConn` (or dial through
  `Chat.DialTarget`) rather than a `runner.Target{Host}`, since
  `Thread.Machine` is now an identity key.

## Fourth revision, answering reviews/chat-core-b7-974546e.md

Every interleaving the review names is a test that holds the system at that
point with hooks and channels (no sleeps). Each fix was undone alone and its
tests failed (see "Commands and results").

| Finding | Change | Tests |
|---|---|---|
| 1. A failed quarantine bump leaves decisions already authorised able to commit | `threads.Config.CommitGate func(ctx) (release func(), ok bool)`. The manager calls it immediately before `Store.CommitBatch` for every batch that carries ExpectPolicy (a mutating command's batch; a creation's announcement) and holds it until CommitBatch returns (release in a defer). `ok == false`: nothing written, no receipt, Ack `forbidden` "approvals are paused; try again" (a creation fails as forbidden); the request stays pending. Nil gate: as before. The hub supplies `Chat.CommitGate`: the policy gate's READ side; latch set or chat closed: released, not ok. Every transition (quarantine included) takes the WRITE side. A creation already holds the read side across its claim and creation; it marks its context (`withReadSideHeld`) so the gate checks the latch without locking again (RWMutex is not reentrant; a waiting writer would deadlock a second read lock). | httpapi: TestAnApprovalHeldBeforeTheGateDiesWithAFailedQuarantine (approval held after its decision check and before the gate; quarantine with an injected bump failure, version unchanged; released: pending, no receipt, no respond row), TestACommitHoldingTheGateFinishesBeforeAQuarantine (approval held inside CommitBatch with the gate held; the quarantine queues on the write side and has done nothing; released: the commit succeeds, and at the quarantine's bump the answer is already stored), TestALatchClearedAfterRecoveryLetsANewCallerCommit (persistence restored: the quarantine is recorded, the admin accepts, a new caller commits); threads: TestTheCommitGateFencesEveryCommandCommit (the gate is held across every command commit, never asked for the agent's progress, a refusal writes nothing) |
| 2. An in-flight refresh can silently clear quarantine | Each identity record has an in-memory generation (`Chat.recGen`, guarded by `recMu`), raised by every write and every transition of it (a quarantine raises it even when nothing could be persisted). A verification snapshots record and generation, does its remote lookup outside the gate, then saves only if both are unchanged (`saveRecordIf`); otherwise its answer is discarded. A refresh saves under the write side. `Changed` is left only by the acceptance route: no verification result (periodic, on demand, after the machines are saved, matching or not) writes over it. A latched host (quarantine not recorded) is never lifted by a matching verification any more: a verification records the quarantine again, then the admin accepts. The acceptance looks up outside the gate, then under the write side authorises (coded refusals: 403 `needs_session`, 403 `worker`, 403 `forbidden`), re-checks every snapshot (409 `forbidden` when one moved), bumps the version first (503 when it cannot: nothing changed), saves, lifts the latch, audits. | httpapi: TestAStaleVerificationCannotClearAQuarantine (a healthy periodic verification held after its lookup and before its save; a dial mismatch quarantines the same host; released: the record is still Changed, approvals paused, no mint), TestOnlyAnAcceptanceClearsAQuarantine (matching verifications on demand and periodic leave Changed; acceptance refused without a session (`needs_session`), from a node among the new identities (`worker`), with the bump failing (503); then accepted: Changed cleared, version raised, approvals back) |
| 3. SQLite can cross the session deadline inside the transaction | The first check stays; a second check of `NotAfter` against the store clock runs immediately before `tx.Commit()`, after every query and write of the batch; on expiry the deferred Rollback undoes everything and the batch is `ErrExpired`. It is documented as the last cancellable point before the database commit itself. memstore: the same second check after all validation, immediately before the apply. | store: TestNotAfterIsCheckedAgainJustBeforeTheCommit (a clock before the deadline on its first read and after it on its second: ErrExpired; no item, no new request, no answer, no run, no events, no new outbox row, no outbox state change, no receipt, no audit, thread row unchanged (patch, runner seq, last seq), policy unchanged, event sequence not consumed; both reads before the deadline: it commits); memstore: TestNotAfterIsCheckedAgainJustBeforeTheApply |

**The commit gate.** Linearisation point of a decision's commit against the
policy: the acquisition of the gate's read side in `Chat.CommitGate`. A
transition holds the write side across its latch, bump and change, so it is
entirely before the commit's gate (the commit is refused by the latch, or by
ExpectPolicy when the bump succeeded) or entirely after the commit returned.

**Lock order.** Unchanged at the top: the policy gate before any
per-socket, per-subscription, session, latch, identity or claim-journal
lock; the write side never requested while the read side is held. Added:
- The manager calls the gate holding none of its own locks: an actor's
  goroutine holds no mutex at its commit (the handoff mutex is taken only
  briefly elsewhere), and `Manager.mu` is never held across a commit.
  No transition waits on the manager or on an actor, and no holder of the
  read side waits on an actor (Do and Subscribe are always called without
  the gate), so an actor waiting for the gate blocks nobody who holds it.
- `recMu` comes after the gate (either side, or none) and before `ids.mu`
  and the settings store's own lock; it is never held while the gate is
  requested.

**Bound.** The gate is held across a database commit. A transition waits at
most for the commits that already hold the read side when it asks, each
bounded by the store's commit time (SQLite: its writer lock and an fsync);
readers that arrive after it wait for it (sync.RWMutex). An actor waiting
for the gate waits at most for one transition.

**Writers of identity records, audited** (all in `internal/httpapi`, all
through `saveRecordIf`, which raises the generation):
- First identification of a host with no record (`verifyHost`, verifyNew;
  inline, possibly under the read side): create-only, under `recMu`, against
  its snapshot; discarded if a record appeared.
- Refresh of a record that still answers the same (`verifyHost`,
  verifyAgain: the periodic ticker, the kick after `PUT /api/setup/machines`,
  `POST /api/chat/machines/verify`): under the write side, against its
  snapshot; never over a Changed or latched record.
- Quarantine on a verification mismatch (`verifyHost`) and on a dial
  mismatch (`dialTarget`): `quarantine` under the write side re-reads the
  record; if it was meanwhile accepted as another identity the stale
  evidence is discarded, if already Changed nothing is done, otherwise the
  latch and the generation go up first and the CURRENT record is saved
  Changed after the bump.
- Acceptance (`acceptIdentities`): lookup outside the gate, then the write
  side, snapshot re-check, bump first, save.
- No other writer: settings updates are read-modify-write under the
  settings store's lock, so other setup routes never rewrite the records.

**Interface addition.** `GET /api/capabilities` gains `chat` (see "What
the page relies on"); test TestCapabilitiesSayWhetherChatIsServing.

**Existing tests changed.** One encoded an interleaving the fence now
forbids: TestADecisionHeldBeforeItsCommitDiesWithTheAuthority (second
revision) held the decision INSIDE `CommitBatch` and ran a revocation
there; with the commit gate that point is inside the fence, where the
revocation waits for the commit to return (the test deadlocked). It now
holds the decision just before the gate, the last point a revocation can
land before the commit; its assertions are unchanged. Fixture additions:
the manager gets the hub's `CommitGate` (as `OpenChat` wires it), and the
periodic verifier's ticker is reachable (`verifyTicks`); the threads harness
can carry a `commitGate`.

**Changes outside the B7 packages.** `internal/store/sqlite.go` (the second
NotAfter check), `internal/threads/memstore/memstore.go` (the same),
`internal/threads/{manager,commands,batch}.go` (`CommitGate`,
`gatedCommit`, `msgPaused`). The spec named `CommitGate func() (release,
ok)`; it takes a context so a creation, which already holds the read side,
can say so.

### Commands and results (fourth revision)

Only the shared container form (`flock ... golang:1.26 ...`), load checked
before each run. Narrow `-run` while iterating.

The first full httpapi run with the gate deadlocked in
TestADecisionHeldBeforeItsCommitDiesWithTheAuthority (see "Existing tests
changed"); after moving its hold point, every package passed.

Undo checks, each fix removed alone, narrow `-run` of its tests, every one
exit 1, and passing again once restored:
- the latch check in `Chat.CommitGate`: TestAnApprovalHeldBeforeTheGateDiesWithAFailedQuarantine (the approval committed);
- the read side in `Chat.CommitGate`: TestACommitHoldingTheGateFinishesBeforeAQuarantine;
- the gate call in `gatedCommit`: TestTheCommitGateFencesEveryCommandCommit;
- the snapshot check in `saveRecordIf`: TestAStaleVerificationCannotClearAQuarantine (the stale verification wrote over the quarantine);
- the "Changed is left only by acceptance" branch of `verifyHost`: TestOnlyAnAcceptanceClearsAQuarantine;
- the second NotAfter check in SQLite: TestNotAfterIsCheckedAgainJustBeforeTheCommit;
- the same in memstore: TestNotAfterIsCheckedAgainJustBeforeTheApply.

200 runs under `-race` of every new interleaving test (and the moved
second-revision test): httpapi, threads, store, memstore all ok. Then the
full command three times in a row, gofmt and vet clean each time:

```
ok  github.com/martoast/papaya/internal/httpapi
ok  github.com/martoast/papaya/internal/hub
ok  github.com/martoast/papaya/internal/setup
ok  github.com/martoast/papaya/internal/tsnode
ok  github.com/martoast/papaya/internal/threads
ok  github.com/martoast/papaya/internal/threads/memstore
ok  github.com/martoast/papaya/internal/store
ok  github.com/martoast/papaya/internal/sshx
ok  github.com/martoast/papaya/internal/agent
ok  github.com/martoast/papaya/internal/agent/claude
ok  github.com/martoast/papaya/internal/config
ok  github.com/martoast/papaya/cmd/papaya
ok  github.com/martoast/papaya/test/arch
ok  github.com/martoast/papaya/test
ok  github.com/martoast/papaya/test/fakeagent
```

**Limits that remain.** As in the third revision, less the one finding 1
closes:
- No `TargetDialer` is wired in `cmd/papaya`: `DialTarget` refuses on a
  real hub, as does the built-in account resolver.
- Terminal tabs still dial without the verifier.
- A quarantine on mismatch marks the dialled host; other aliases of the
  same node stay trusted.
- Sessions are in memory (a restart ends them all); record generations are
  in memory too, which is enough because no verification survives a restart.
- While the latch holds, every mutating chat command is refused, not only
  approvals (the gate cannot tell them apart); it lifts once the quarantine
  is recorded.
- An acceptance of several machines whose saves fail partway leaves the
  ones already saved accepted (the version has moved; the answer is 503).
- Contract requests unchanged from the third revision.

## Fifth revision, answering reviews/chat-core-b7-d3111be.md

The finding: a quarantine that could not be persisted lived only in the
in-memory latch; a restarted hub trusted the unchanged record on disk, and
its verifier waited for a tick or a kick, so a new session could authorise
work first. Both parts asked for are in `internal/httpapi/chat_restart.go`
(new), with small changes in `chat.go`, `chat_nodes.go`, `chat_policy.go`,
`chat_target.go`, and a new operator command in `cmd/papaya`.

| Part | Change |
|---|---|
| A. Start-up is fail closed | A record read from disk is trusted only once its host was verified in THIS process (`Chat.runVerified`, under `recMu`, set only by a verification of the actual endpoint that matched, a first identification, or an acceptance; cleared by every quarantine). Trusted = recorded, not Changed, not latched, verified this run (`Chat.trusted`). In `EnableChat`, before the verifier starts and before the hub serves, every configured machine with a record goes into `Chat.startPending` under the gate's write side (`seedStartup`). While it holds any host, approvals are paused install-wide like the latch: `machineStanding` says `paused` (hello `paused`, mint 409 `paused`), `CommitGate` refuses (`approvalsHeld` = latch or pending), and `DialTarget`/`canonicalTarget` refuse the host. The verifier's first act is a start-up pass over those hosts and every latched one (`startupVerify`), not the first tick. A host leaves the pending state only when its verification matches (the refresh, under the write side), when it is accepted, or when it is no longer configured. A failed verification leaves it pending; a mismatch quarantines it (Changed, or the latch if that cannot be recorded). A record that becomes relevant later in the run (a stale alias that is configured again) is not trusted either: `identityOf` kicks the verifier, at most once per `verifyRetry` while the host does not answer. A machine with no record is identified inline on first need, as before: it was never trusted without a verification in this process. When a pass makes a host trusted that was not, every open socket is nudged and gets a new hello (`nudgeAll`). |
| B. Quarantine markers | When `quarantine` cannot record (the save or the bump fails), it also writes `<chat state>/quarantine/<host, path-escaped>.marker`: a temporary file, mode 600, fsync, rename, fsync of the directory (`writeFileSynced`). `NewChat` loads every marker into the latch before anything can hold the gate, whatever the settings say. The verifier then records the quarantine (the latched case comes first in `verifyHost`, also for a host with no record, recorded quarantined as it answers now); only acceptance clears that. The marker is removed after the quarantine is durably recorded, or when the host is accepted (route or operator), or removed (operator, or a machine save that drops it). If the marker write also fails, the live hub keeps its latch and part A covers the restart. A marker directory that cannot be read latches a special key: approvals stay paused until a restart reads it. A marker that cannot be removed errs on the safe side (quarantined again at the next start). |
| The way out | While approvals are paused no session can be confirmed, so nothing over HTTP that needs an approving session works: not saving the machines (403, tested), not the acceptance route. That held before this revision for a Changed record after any restart, since sessions are in memory. New operator command on the hub host, in the `chat-enrol-code` family: `papaya chat-machine remove NAME...` takes a setup machine out of use (it is removed from the settings and from the team's machine lists; its latch, marker and pending state go too); `papaya chat-machine accept NAME...` records what answers for the machine now as its identity (looked up outside the gate; under the write side the snapshot is re-checked, the version bumped first, saved as verified this run, latch, pending and marker cleared). Each queues a request file (`<state>/chat/operator/<time>-<nonce>.json`, written like a marker). The hub applies the requests, oldest first, as policy transitions audited with actor and role `operator` (`machine.remove`, `machine.identity.accept`, outcome `ok` or `not_found`), at the start of every verification pass: at start, on the periodic tick, after the machines are saved, and on `POST /api/chat/machines/verify` (admin only, allowed while paused). A request that cannot be applied yet (an acceptance whose machine does not answer, a record that moved, a failed bump) stays queued. A name that is not a setup machine (`PAPAYA_HOSTS`, an open terminal's host) is audited `not_found` and removed there instead. |

Gate discipline and lock order are unchanged. The pending seed is taken under
the write side. Every widening, meaning a host leaving pending or being
accepted, happens under the write side: the refresh, `prunePending`,
`forgetRemovedLocked` (called from the machines barrier, which holds it),
and the operator transitions. `latchMu` stays a leaf; `startPending` shares
it. `runVerified` is under `recMu`, after the gate and before `ids.mu`. No
new path requests the write side while holding the read side: the request
pass and the start-up pass run in the verifier goroutine or the verify
route, never under the gate.

**Operator-facing consequences.**
- Every hub restart pauses approvals until each configured machine that had
  a recorded identity answers its start-up verification. With every machine
  online this takes one identification each, done at once. Open pages get a
  new hello (`paused`, then `confirm`) without doing anything, and the person
  confirms again (sessions never survived a restart).
- A machine that does not answer at start keeps approvals paused for the
  whole install until it answers. Any later verification lifts the pause:
  the periodic check (10 min), a machine save, or an admin's
  `POST /api/chat/machines/verify`. To get out without it: on the hub host
  run `papaya chat-machine remove NAME`, then restart Papaya (or wait for the
  next check). A machine that answers as a different identity is recovered
  with `papaya chat-machine accept NAME` (or, during the same run, through
  the acceptance route by an admin who still holds a session).
- A quarantine marker means the machine stays quarantined across restarts
  until it is accepted.

**Tests** (`internal/httpapi/chat_review5_test.go`; the fixture gained
`restart()`, which keeps the same settings file, store and state directory
and builds a new manager and Chat that read the settings from disk again,
plus `fakeIdentify.hold`, which holds one host's next identification):
- TestAnUnrecordedQuarantineDoesNotDisappearOnRestart (the reviewer's
  sequence: the settings save and the marker both fail; restart; a mint is
  refused `paused` before the start-up pass reaches spare and while spare's
  identification is held, and `DialTarget` refuses; released, spare answers
  as another node: recorded Changed, still paused (mint `paused`, hello
  `paused`, commit gate shut), and a later verification changes nothing; the
  operator's acceptance resumes approvals, audited.)
- TestAQuarantineMarkerHoldsAcrossARestart (the save fails, the marker is
  written, mode 600; spare answers as recorded again; first restart with the
  save still failing: the marker stays, paused; second restart: the
  quarantine is recorded although verification matches, and only then is
  the marker removed; matching verifications leave it; acceptance clears it.)
- TestACleanRestartPausesUntilEveryMachineIsVerified (a socket opened during
  start-up says `paused`; with spare's identification held, every face is
  paused; released, the same socket receives `confirm` with nothing sent,
  so the sequence is paused then confirm; then the gate is open and a mint
  gives `here`.)
- TestAMachineUnreachableAtStartKeepsApprovalsPaused: "it answers again"
  (a later verification resumes approvals); "the operator removes it" (the
  page's machine save is refused 403 while paused; `chat-machine remove
  spare` is applied on the next pass: spare out of the settings and of the
  team's lists, version raised, audited, request file gone, approvals back.)
- cmd/papaya TestTheOperatorCommandQueuesMachineRequests (one request file
  per machine, mode 600, names normalised, bad names and actions refused.)
- Chat off: no terminal or setup path changed; every existing test passes
  unchanged. The fixture now keeps the chat state in `<hub>/chat`, as
  OpenChat does.

### Commands and results (fifth revision)

Only the shared container form, one run at a time. I checked the load
before runs and waited while it was above 5, but three narrow runs started
with the 1-minute load at 5.15 to 6.33 because I did not wait.

Undo checks (narrow `-run`, each fix removed alone, then restored):
- Part A removed (`verifiedRun` always true, pending not counted in
  `approvalsHeld`): TestAnUnrecordedQuarantineDoesNotDisappearOnRestart
  fails at the first mint, which returns a session ("before start-up
  verification completes: {"expiresAt":...}"). TestAQuarantineMarker... and
  TestACleanRestart... also fail.
- Part B removed (`loadMarkers` a no-op):
  TestAQuarantineMarkerHoldsAcrossARestart fails (the mint after the first
  restart succeeds). Test 1 still passes, as it should: part A covers it.
- An earlier version of test 1 waited without a bound for the held
  identification. Under the part-A undo the hub never verifies, so the test
  hung to the 10-minute timeout. It now waits with a 10 s failure guard and
  checks the mint first.

The four new httpapi tests 100 times under `-race`, and the cmd test 100
times: ok (26.5 s, 1.6 s). Then the full command twice in a row; the results
are below.

Both full runs: gofmt and vet clean, and every package ok:

```
ok  github.com/martoast/papaya/internal/httpapi
ok  github.com/martoast/papaya/internal/hub
ok  github.com/martoast/papaya/internal/setup
ok  github.com/martoast/papaya/internal/tsnode
ok  github.com/martoast/papaya/internal/threads
ok  github.com/martoast/papaya/internal/threads/memstore
ok  github.com/martoast/papaya/internal/store
ok  github.com/martoast/papaya/internal/sshx
ok  github.com/martoast/papaya/internal/runner
ok  github.com/martoast/papaya/internal/agent
ok  github.com/martoast/papaya/internal/agent/claude
ok  github.com/martoast/papaya/internal/config
ok  github.com/martoast/papaya/cmd/papaya
ok  github.com/martoast/papaya/test/arch
ok  github.com/martoast/papaya/test
ok  github.com/martoast/papaya/test/fakeagent
```

**Limits that remain.** Those of the fourth revision, plus:
- The hub applies operator requests only at a verification pass. Nothing
  wakes it when a request is queued, so the command tells the operator to
  restart Papaya or wait up to 10 minutes.
- An operator acceptance whose machine never answers stays queued until it
  is superseded (for example by a removal); it is retried on every pass.
- A machine with no record at start is still identified inline on first
  need rather than in the start-up pass. It is untrusted until then, exactly
  like a machine with a record.

## Follow-up: the session cap has its own code

Found when the interface checked its stand-in routes against the merged
handlers: at the session cap the mint answered 429 with the generic
`forbidden` code, so the page could only offer "Try again", which cannot help
until a session ends. It now answers 429 with `too_many_sessions`
(chat_codes.go). Test: the existing cap test asserts the new code.
