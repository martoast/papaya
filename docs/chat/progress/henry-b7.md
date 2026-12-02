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
