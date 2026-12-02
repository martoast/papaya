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
| `internal/httpapi/chat_http.go` | Visibility (T2), `POST/GET /api/threads`, history, items. |
| `internal/httpapi/chat_ws.go` | `/ws/chat`: per-frame caller, subscriptions, the sidebar poller. |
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

## Commands and results

The required command, three times in a row, all exit 0:

```
flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v <worktree>:/src -w /src golang:1.26 sh -c 'gofmt -l cmd internal test | head; go build ./... && go vet ./internal/... ./cmd/... && go test -race -count=1 ./internal/httpapi/... ./internal/hub/... ./internal/setup/... ./internal/tsnode/... ./internal/threads/... && go test -count=1 ./test/arch/...'
ok  github.com/martoast/papaya/internal/httpapi
ok  github.com/martoast/papaya/internal/hub
ok  github.com/martoast/papaya/internal/setup
ok  github.com/martoast/papaya/internal/tsnode
ok  github.com/martoast/papaya/internal/threads
ok  github.com/martoast/papaya/internal/threads/memstore
ok  github.com/martoast/papaya/test/arch
```

Same container form, once: `go test -race -count=1 ./internal/config/...
./cmd/papaya/... && go test -race -count=1 ./test/...`: all ok
(`test`, `test/arch`). `test/integration`, `test/live` and `test/tailnet`
are behind build tags (`integration`: a real OpenSSH server; `live`: a real
host; `tailnet`: a real tailnet) and were not run.

## Known limits

- **The sidebar polls.** The manager has no "any thread changed" hook, so
  each socket's sidebar reads `ListEventsAfter("", lastSeq, 512, 1 MB)` every
  250 ms (injectable ticker); overflow or a pruned cursor sends a fresh
  snapshot. A deleted thread whose events go with it is not noticed. The
  machine list is sent with the snapshot only.
- **Sessions are in memory** and lost on restart (the browser mints again).
  At most 256 are kept; the oldest goes first.
- **No passkey.** A machine that is both a desk and an agent host cannot
  approve (it is a worker), as 12 T1 Part 3 decides.
- **No runner client.** `unavailableRunners` fails every call; a send on a
  thread fails visibly, and an actor that tries to attach retries with the
  manager's backoff.
- **The Secure cookie** is not stored by a browser on a plain-HTTP page, so
  approvals need Papaya served over HTTPS.
- **The race between building a caller and the manager committing.** A
  command whose caller was built just before a revocation can still commit:
  the manager leaves `Batch.ExpectPolicy` at 0 (`internal/threads/batch.go`).
  Holding the gate's read side across `Manager.Do` would close it but would
  stall every revocation behind a slow command, so it is not done here.
- **Worker detection matches names**, not node ids: a node is a worker when
  its MagicDNS name, hostname or tailnet address matches (first label is
  enough) a setup machine, a `PAPAYA_HOSTS` entry, an open terminal tab's
  host or a chat thread's machine. Lenient on purpose; a machine reached by a
  name Papaya cannot relate to the node would be missed.
- **The machine-account claim** uses the account name given, not the
  effective OS identity (no runner resolves it yet), and stays if the thread
  creation that followed it fails.
- **Commands on one socket are sequential.** A command parked by the manager
  (waiting for the agent to catch up) holds up later frames on that socket
  for up to 30 s.
- **`thread.closed` "behind"** is also what a browser gets when the manager
  ends a subscription because the thread stopped: `threads.Subscription`
  does not say why it ended.
- **The host list** for the sidebar is produced by running the existing
  `listHosts` handler on a recorder, to reuse its scope rules without a
  second copy; `internal/httpapi/sessions.go` was outside this slice. It
  should become a `hostsFor(ctx, scope)` function both use.
- **`PUT /api/team` and `PUT /api/setup/machines`** now bump the chat policy
  version (when chat is on), but they are still guarded only by the admin
  role, not by worker denial (12 T1 lists team and roles as authority-bearing).

## Contract problems found

- `internal/agent/wire.go`, `ClosedFrame.Code`: the comment lists
  `not_found | behind | forbidden`. A subscription refused because the
  socket follows 32 threads needs its own code; this slice sends `limit`
  (`httpapi.ClosedLimit`). Add it to the comment.
- `internal/threads`: `Subscription` should expose why it ended (behind,
  thread stopped, manager closed), so `thread.closed` can say so.
- `internal/threads/batch.go`: authority-bearing batches should carry
  `ExpectPolicy = caller.Policy` (the store already enforces it); without it
  the gate of 12 T7 cannot be complete at the commit.
- `internal/threads`: a hook for "a thread's row changed" (or a hub-wide
  event fan-out) would replace the sidebar's polling.
- Visibility: the task and `threads.visible` say an admin sees every thread;
  `docs/chat/09-teams.md` 9.1 (and the terminal rule in `scope.go`) say an
  admin sees members' threads, never another admin's. One should be chosen
  and both places made to agree.
- `docs/chat/02-protocols.md` 2.3 says "Auth is unchanged: tailnet identity",
  while 12 T1 requires an allowed browser Origin on the socket; the socket
  now refuses a handshake with no Origin. 2.3 should say so.
- `internal/agent/wire.go` has no frame type for `pong` (only the constant);
  the hub sends `{"type":"pong"}`.
