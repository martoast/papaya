# Release 0.4b: the branch that ships to the main instance (`release-0.4b`)

## What this branch is

`release-0.4b` starts at `14e23a7`, the integrated release before the
attachments merge: hub wiring revision 5 (accepted), chat-core-b11 (thread
status fields, idle close, settle/unsettle, thread deletion), the terminal
route with `{thread}` (chat-infra-termcwd) and the web interface (chat-ui-5,
chat-ui-6). The fuller `release-0.4` (`f868998`) also merged chat-core-b12
(attachments), which the reviewer keeps out of tonight's release.

On top of `14e23a7` this branch fixes the two blocking findings on thread
deletion (`reviews/chat-core-b11-921c8e5.md`), switches the linked terminal
off (`reviews/chat-infra-termcwd-5ccd769.md`, `reviews/switch-tonight.md`)
and enforces the main-instance account check
(`reviews/chat-wire-r5-3da36e0.md`, "Main-instance gate"). Plain commits
only; nothing pushed; no history rewritten.

## Step 0: non-attachment integration fixes

`git diff 14e23a7 f868998` was read file by file. Every change in it belongs
to the attachments feature (b12's commits `6ddc705` to `e86967a`, its merge
`0a71827`) or is the `release-0.4` note itself. The integration fixes that
are independent of attachments were all made BEFORE the attachments merge,
so this branch already has them:

- the data race in the linked-terminal acquirer (a hub session's connection
  released twice; `acquireLinkedTarget` returns a `sync.Once` release):
  merge commit `8d5a893`, `internal/httpapi/chat_target.go`;
- the termcwd test-stub adjustments (`HomeDir` on the stub account
  resolver; its two machines selected for chat) and the step showing a
  linked terminal still opens on a de-listed machine: `8d5a893`,
  `test/termcwd_test.go`;
- `TestIdleCloseResumeIsAnOrdinaryGatedLaunch` and
  `TestDeleteMeetsAQuarantineOutsideTheGate`: `5d9f408`,
  `internal/threads/idle_delete_gate_test.go`.

Nothing was brought over. Deliberately not brought over (all need the
attachments code): store schema v5 and its migration test, the attachments
directory launch flag (`--add-dir`, `TestEveryLaunchGetsTheAttachmentsDirAndTheIdleGrace`
and the spec rebuild that kept the idle grace), `RemoveThreadAttachments`
and `Config.RemoveAttachments` in the deletion, `RemoveState` removing the
machine's attachments directory, the upload and serve routes, the sweeper,
the attachments capability and limits in hello, `test/chatflow/hub_attach_test.go`
and `hub_delete_attach_test.go`. The store schema here ends at v4.
`TestDeleteMeetsAQuarantineOutsideTheGate` was changed by step 1 (a
quarantine met during a deletion now leaves it pending).

## Step 1: thread deletion

### Finding 1: owner authority, and the marker through the command path

`threads.Manager.DeleteThread` (`internal/threads/delete.go`) needs OWNER
authority: the caller's login owns the thread, the caller is not an agent
using that login (`AgentOf` empty), and the hub's visibility rule still
shows it to them. An admin who can see a member's thread, an agent, another
person: `ErrNotFound`, answered by the route exactly as a missing thread
(`404 {"error":"no such thread"}`), before anything is stopped, cleaned or
written.

The deleting marker (`deleting_at`, the attention `deleting`, a thread
event, the audit entry `thread.delete`/`started`) is one batch committed
through `gatedCommit`, the path of every mutating command:
`ExpectPolicy` = the caller's policy version, `NotAfter` = one millisecond
before the person session ends when the caller holds person authority
(`notAfterOf`), the commit gate held through the commit. Nothing happens
before it: the thread's actor is ended, the writer generation raised and
the machine reached only after the marker is committed. A revocation, a
refusing gate or an ended session at the marker's commit answers
`ErrForbidden` (route: `403 {"error": "<why>"}`) with nothing changed.
Marks are serialised (`Manager.markMu`), so a thread is marked once.

### Finding 2: a durable state machine on positive evidence

| State | Entered when (evidence) | Recorded | Next |
|---|---|---|---|
| marked | the marker committed with the caller's authority | `thread.delete`/`started` | stop (or released, for a thread never launched) |
| stop requested | hello names a running process; `Conn.Stop(proc)` graceful, then forced after `StopConfirmTimeout` | `thread.delete.step`/`stop_requested` | exit confirmed |
| exit confirmed | the log's exit record for that process (or the runner's stale-process answer), AND the runner's own stop (`runner.Client.Stop`: `papaya-runner stop` answers `stopped` only when the process group has drained; forced when the graceful one is not confirmed, killing a verified surviving group) | `thread.delete.step`/`exit_confirmed` | state removed |
| state removed | `RemoveState`, then `runner.Client.List` no longer shows the thread | `thread.delete.step`/`state_removed` | released |
| released | `Config.ReleaseThread` (the claim, when no other thread of the owner is on that machine, deleting ones included) | `thread.delete.step`/`claim_released` | deleted |
| deleted | `store.DeleteThread` | `thread.delete`/`ok` | (gone; open sidebars get `shell.removed`) |
| forgotten (operator) | `thread.delete.forget`/`requested` in the audit trail | `thread.delete.runner`/`forgotten` | released |

A thread that was never launched (writer generation 0: one is stored before
any runner start) has nothing on its machine and goes from marked to
released.

While a step is unconfirmed (machine unreachable or quarantined, stop not
confirmed, a surviving descendant, removal not confirmed, the hub's release
failing) the thread stays marked with its claim and its runner state. It
takes no command and no subscription (answered as missing), but is listed
in the sidebar with `attention: {"kind": "deleting", "text": "Deleting:
waiting for <machine>"}` (or `"Deleting: retrying"` for a hub-side
failure); the first wait for each reason is audited
(`thread.delete.runner`/`unresolved`, or `thread.delete`/`unresolved` for
the hub). It is retried after 5 s, doubling to at most 2 min
(`Config.DeleteBackoff`), at once when the owner sends DELETE again, and at
every start (`Resume`). The audit trail is how a restart finds its step: a
completed step is never carried out again. The claim release and the store
deletion run under one lock (`Manager.releaseMu`), so of the owner's last
threads on a machine the last to leave releases the claim; and
`Chat.ReleaseThread` now counts another thread being deleted as still using
the account.

Route (`DELETE /api/threads/{id}`): `204` when the deletion completed within
the request; `202 {"status":"deleting","machine":"<machine>","text":"Deleting:
waiting for <machine>"}` when accepted and pending; `404` missing, not the
caller's own, or already deleted; `403 {"error"}` when the caller's access
changed or ended before the marker. A completion after the request (a
retry, a start, an operator's forget) removes the thread from open sidebars
through `threads.Config.Deleted` -> `Chat.ThreadRemoved`.

### The operator command

    papaya chat-thread forget THREAD...

Run on the hub host (in the container: `docker compose -f
deploy/docker-compose.chat-pilot.yml exec papaya-chat papaya chat-thread
forget <id>`). It is refused for a thread that is not being deleted. It
records `thread.delete.forget`/`requested` (actor and role `operator`) in
the audit trail; the hub applies it at the deletion's next attempt (within
two minutes, at once on a repeated DELETE, or at start): it records
`thread.delete.runner`/`forgotten`, skips the machine's steps, releases the
claim and deletes the records. Whatever still runs for the thread on that
machine is no longer tracked and must be stopped there by hand. Documented
in `docs/chat/pilot-try-out.md` (operator recovery).

### Tests

`internal/threads/delete_test.go`: `TestDeleteAnIdleThread` (every
transition audited, the stop by name and the runner's confirmation),
`TestDeleteARunningThread`, `TestDeleteNeedsTheOwner` (an admin who can see
it, an agent with the owner's login, another person: not found, zero stop,
zero runner stop, zero removal, the thread, its events and audit trail
unchanged, the agent still running), `TestDeleteRefusedWhenAuthorityMovesBeforeTheMarker`
(policy moved with the commit held, the commit gate refusing, the person
session ended at the store's clock: forbidden and nothing changed),
`TestDeleteOnAnUnreachableMachine` (pending, claim and state kept, the wait
audited once, retried after the backoff, completes when reachable, the
sidebars told), `TestDeleteWaitsForASurvivingDescendant` (graceful and
forced runner stops not confirmed: pending; completes on a repeated DELETE
once a forced stop is confirmed), `TestDeleteRestartResumesAtTheRightStep`
(a restart after the exit was confirmed does not attach or stop again; one
after the removal does nothing on the machine; each step recorded once),
`TestDeleteForgottenByTheOperator`, `TestDeleteRepeatedWhilePending`
(idempotent: no second marker, an immediate retry, the same answer).
`internal/threads/idle_delete_gate_test.go`
`TestDeleteMeetsAQuarantineOutsideTheGate` (now pending, nothing acquired
under the gate). `internal/httpapi/chat_delete_test.go`:
`TestDeleteThreadNeedsTheOwner` (admin: 404, the thread and audit trail
unchanged, zero runner calls), `TestDeleteThreadPendingIsAccepted` (202 and
its body, listed with the deleting attention, history 404, a repeat 202,
then 204, `shell.removed`, then 404), and the existing `TestDeleteThreadRoute`.
`cmd/papaya`: `TestTheOperatorCommandForgetsADeletionsRunner`.
`test/chatflow/delete_test.go` `TestDeleteEndToEnd` (real runner) unchanged
in substance.

## Step 2: the linked terminal is off

`pilotLinkedTerminal = false` in `internal/httpapi/chat_caps.go`, beside the
other pilot switches. While it is off, `POST /api/sessions` with a `thread`
is refused before any lookup or check: `403 {"code":"linked_terminal_off",
"error":"..."}`. The hello carries it: `agent.Capabilities.LinkedTerminal`,
JSON name **`linkedTerminal`** (false in this release). The override
`PAPAYA_CHAT_LINKED_TERMINAL=1` (`config.ChatLinkedTerminal` ->
`chatwire.Options.LinkedTerminal` -> `httpapi.ChatOptions.LinkedTerminal`)
is documented as for testing only, not for production until accepted.
Ordinary terminals (`{host,user,...}`, with or without `cwd`) are untouched.

Tests: `internal/httpapi/sessions_thread_test.go` `TestLinkedTerminalOff`
(three `{thread}` requests refused with the code, zero remote exec, the
hello false; with the override, true), `TestCreateSessionFromThreadVisibility`
(override on, unchanged); `test/termcwd_test.go`
`TestLinkedTerminalIsOffInThisRelease` (real hub and SSH: four `{thread}`
requests refused with the code, zero execs on both machines, no session;
an ordinary terminal with a folder opens there) and
`TestTerminalSessionFromThreadAlone` (override on, unchanged);
`internal/agent` `TestHelloFrameShape`; `internal/config`
`TestChatLinkedTerminal`.

## Step 3: only the configured account

In the single-person pilot a thread is created only with the SSH user
configured for its machine in the hub's settings (`Server.sshUserFor`: the
account its terminals use). Any other login, root included, is refused with
`403 {"code":"account_not_allowed","error":"chat on <machine> runs only as
the account it is set up with in Papaya, not as \"<login>\""}`. For a
configured machine named by its name or full name the check runs right
after the request's shape and scope checks, before the machine is
identified or dialled; any other spelling is checked against the machine it
resolves to, before any connection to it (`resolveAccount`, the first SSH
login, runs after). The rule is `Server.pilotAccount`
(`internal/httpapi/chat_http.go`).

Test: `internal/httpapi/chat_accounts_test.go`
`TestPilotChatOnlyAsTheConfiguredAccount`, through the real handler: root,
another person's login, an admin's login and a different case of the
configured login, by name and by full name, are refused with the code and
the machine, with zero writes, zero identification, zero connections and no
policy change; the configured login named, trimmed or left empty passes;
another machine's own account is required there.

## Found by the walkthrough: an idle-closed chat was reported offline

On a real hub with the real runner and agent, every chat whose agent had
been closed for idleness (or stopped cleanly) was served
`{status: "idle", offline: true}` until its next message, so the sidebar
read "Offline" for every idle chat.

Cause. `cmd/papaya-runner` ends every connection once its agent process has
exited: the daemon logs the exit record, then closes all subscribers and
exits (`daemon.go`, after `EventExit`); an attach to a stopped runner
(`attachStopped`) also ends right after its replay. On the hub, the reader
hands that end to `handleFrame` as an error, which calls `detach`
(`internal/threads/actor.go`, line 1177 at `5a7aa16`): `a.setOffline(true)`
and `scheduleRetry()`, as for a lost machine. The retry then found nothing to
do (`connect` returns at once for a warm thread with no process and nothing
pending), so nothing ever set the flag back until a message attached again.
Offline was also stored as a thread change, which moved the thread in the
sidebar.

Fix. `detach` tells an expected end from a lost connection: a connection
that has replayed the log to its end (`linkSynced`) and whose log shows no
process running (`a.proc == ""`, the exit record applied) has not been lost.
`expectedEnd` then sets nothing offline and starts no outage. With nothing
pending and no run active it arms no retry: the hub has no process for the
thread until a command needs one, and attach-then-provision runs as before.
A start of ours that succeeded while the stopped runner's connection ended
is attached to at once (to read its start record); anything else still
pending gets the usual first wait, quietly (an outage begins only if that
attempt fails, in `connFailed`). A connection that drops while a process is
believed running, mid-replay, or an attach or dial that fails, still sets
offline, writes its one notice, backs off and clears on recovery. The F4
start-failure path and the launch gate are unchanged (their tests pass).

If the exit record were lost before the connection ended, the hub would
see a process still running and take the outage path: offline for one
retry wait, then the reattach replays the exit and clears it, without a
notice. Not observed; the runner writes the exit before closing.

Restart. (a) A thread with no process (idle-closed before the restart):
not offline, and nothing is dialled. The fix never stores the flag for an
expected end, and `Resume` starts no actor for such a thread. A flag an
older hub stored (this defect) is cleared by `Resume` for every thread it
leaves without an actor (`Manager.clearOffline`), without a dial and without
moving the thread (`updated_at` kept): offline means this hub tried and
could not, and for such a thread it has not tried. (b) A thread whose
process still runs: `Resume` reattaches it (idle close on) and it is not
offline. (c) A thread whose machine cannot be reached: offline with its
notice when it has a process (or work) to reattach to; a thread with no
process there is not offline until a command needs the machine, which then
sets it.

Tests. `internal/threads/offline_test.go` (fake runner, now able to end
connections as the real one does, `endOnExit`): `TestIdleCloseIsNotOffline`,
`TestCompletedStopIsNotOffline`, `TestConnectionLossMidRunIsOffline`,
`TestAttachFailureForAMessageIsOffline`, `TestOfflineAfterARestart` (a, b,
c). `test/chatflow`: `TestIdleCloseEndToEnd` asserts the stored flag after
the close; new `TestHubIdleCloseIsNotOffline` reads the thread from
`GET /api/threads` after the real runner closed the agent (idle, no
`offline`), then a message resumes and completes. With the fix undone, all
of them fail but `TestConnectionLossMidRunIsOffline` and restart case (b)
(which pin the real outage and must pass either way); the hub test fails
with `offline:true` served, the defect as observed.

Also: `TestLaunchGateJudgesEachQueuedRunAndStartsNothingUnasked` counted
attaches after `Resume`, whose actor may already have attached (2 failures
in 40 runs on the base, before any change here); it counts before `Resume`
now.

## Found by the walkthrough: the owner read too early at start-up

The first start of a new image once exited with "this papaya node is
tagged..." and the restart that followed succeeded with the same node:
`cmd/papaya/main.go` read `node.Owner` once, right after the node came up,
and took an empty answer for a tagged node. The tailnet status tells the
two apart: a tagged node shows tags on its own entry, while a status that
does not know the owner yet has no self entry or no profile for its user.
`tsnode.OwnerKnown` returns the owner and whether the status settles it;
`resolveOwner` (main.go) decides at once for an owner or a tagged node (the
same tagged error as before), and otherwise asks again every 500 ms for up
to 15 s (context-aware, the clock injected), logging one line if it had to
wait. A status that never names the owner fails with its own message
(`errOwnerUnknown`: "the tailnet did not say who owns this papaya node")
when only the owner may use papaya, and goes on without an owner otherwise,
as before. Tests: `TestOwnerKnown` (tsnode); `TestResolveOwnerKnownAtOnce`,
`TestResolveOwnerWaitsForAnOwnerNotKnownYet` (unknown twice, then known),
`TestResolveOwnerTaggedFailsAtOnce`,
`TestResolveOwnerNeverKnownGivesUpAfterTheBound` (30 waits),
`TestResolveOwnerStopsWhenCancelled` (cmd/papaya).

## Found by the browser walkthrough: a deleted chat stayed listed

On every delete the page kept the row, shown as deleting, until a reload.
The shell subscription sent the thread's `shell.thread` and then its
`shell.removed` with the same `seq`, and the page's store drops a shell
frame whose seq is not above the last one it applied. The shell frames'
seq was the hub's global event sequence: a row took the seq of the newest
event of its thread, and a removal, which has no event of its own (a
deleted thread's events go with it; a thread that became invisible has
none), took the poller's cursor, the last event read: the seq of the row
just sent, or of the snapshot when nothing came between. The same held for
the pending deletion (the deleting row, then the removal) and for a policy
change, where a row sent at its thread's `LastSeq` could even go back.

The rule (stated at `agent.ShellSnapshotFrame`): every shell frame of a
subscription has a seq strictly greater than the shell frame before it. It
follows the event sequence (a row after an event carries at least that
event's seq) but is neither a thread's `LastSeq` nor a replay cursor; a
removal takes one past the previous frame. `shellState.frameSeq`
(`internal/httpapi/chat_ws.go`) numbers every snapshot, row and removal
the poller sends; the poll cursor stays the store's sequence. Every
`shell.subscribe` starts with a snapshot, which the page applies whatever
its seq, so a reconnect gets a list without a thread removed meanwhile.
Tests (`internal/httpapi/chat_shell_seq_test.go`, two subscribers each, a
new subscription's snapshot checked afterwards):
`TestADeletedThreadsRemovalRisesPastItsLastRow` (204, with a row before it
and with nothing since the snapshot; a row after the removal; a
resubscribe on the same socket), `TestAThreadThatBecomesInvisibleIsRemovedAboveItsLastRow`,
`TestAPendingDeletionsRemovalRisesPastTheDeletingRow` (202, then 204).

## Chat titles

Every chat stayed "New chat · time": nothing set `thread.title`. The
cheap version, with no model call: when a thread's first message is
accepted (its run is the thread's first) and the thread has neither a name
nor a title, `decideSend` sets the title from the text (`titleFrom`,
`internal/threads/title.go`): the first line with text (code-fence lines
skipped), without control or format characters, Markdown heading, quote,
list, task, emphasis, code and link markers, or the slash-commands and
@-mentions it starts with (a message that is only a command keeps it),
whitespace collapsed, cut at a word boundary (inside a word only when
there is no space past the first third) to at most 60 characters, the
ellipsis included; unset when no letter, digit or other symbol remains. It
is in the batch that commits the message, so it is stored with it and
reaches the sidebar in that batch's thread event; later messages never
change it, and a name set by the person is shown before it. A message from
another agent cannot reach a thread in this branch (every sender is
human); the rule checks the sender kind anyway, so one will not title a
thread. Tests: `TestTitleFrom` (22 inputs), `TestTheFirstMessageTitlesTheThread`
(the title in the message's batch and its thread event, a second message,
a restart), `TestANamedThreadIsNotTitled`, `TestOnlyTheFirstMessageTitles`
(threads); `TestHubFirstRun` checks the title in `GET /api/threads`
(chatflow).
Two scope tests (`TestScopeIsNotFoundForOtherOwners`,
`TestAHiddenThreadAnswersAsAMissingOne`) took an empty title for an
unchanged thread; they now expect the title of the owner's first message.

Results for these two findings (same container and load rule): the three
shell tests FAIL with `frameSeq` made to return the event seq as before
(removal seq 3 after [2 3], 2 after [1 2], 3 after [1 3]) and pass
restored; the full command once on the final code: `gofmt:[]`, build and
vet silent, 21 `ok` lines, exit 0 (httpapi 5.8 s, threads 5.6 s, chatflow
64 s); `go test -race -count=30 ./internal/httpapi/` ok (111 s) and
`./internal/threads/` ok (100 s).

## Commands and results

Every run in the prescribed container (`golang:1.26`, `--cpus 1.5`, the
shared cache volume, under the build lock), the 1-minute load checked
before each and waited out above 5.

- Full command (gofmt, `go build ./...`, vet, `go test -race -count=1
  ./internal/... ./cmd/... ./test/chatflow/...`, `go test -count=1
  ./test/arch/...`, `go test -race -count=1 ./test/...`) on the final code,
  twice: `gofmt:[]`, build and vet silent, 25 `ok` lines, no failure, exit
  0 both times (threads 6.4 s / 5.1 s, store 33 s / 33 s, chatflow 60 s +
  65 s / 60 s + 66 s, test 32 s / 31 s).
- `go test -race -count=5 ./test/chatflow/`: ok (287 s), exit 0.
- The deletion tests 100 times under -race: `-run "TestDelete|TestSettle"
  ./internal/threads/` ok (11.8 s); `-run TestDeleteThread
  ./internal/httpapi/` ok (7.5 s); `-run TestTheOperatorCommandForgets
  ./cmd/papaya/` ok (79 s).
- Undo checks (narrow runs, each restored with `git checkout` afterwards):
  - step 1, ownership replaced by visibility, the marker committed without
    `ExpectPolicy`/`NotAfter`/gate, and unconfirmed stop/removal only
    logged: `TestDeleteNeedsTheOwner`, `TestDeleteRefusedWhenAuthorityMovesBeforeTheMarker`,
    `TestDeleteOnAnUnreachableMachine`, `TestDeleteWaitsForASurvivingDescendant`,
    `TestDeleteRestartResumesAtTheRightStep`, `TestDeleteForgottenByTheOperator`,
    `TestDeleteRepeatedWhilePending`, `TestDeleteMeetsAQuarantineOutsideTheGate`,
    `TestDeleteThreadNeedsTheOwner`, `TestDeleteThreadPendingIsAccepted` FAIL;
  - step 2, the refusal removed and the switch on: `TestLinkedTerminalOff`,
    `TestLinkedTerminalIsOffInThisRelease` FAIL
    (`TestCreateSessionFromThreadVisibility`, override on, passes as it should);
  - step 3, `pilotAccount` always passing: `TestPilotChatOnlyAsTheConfiguredAccount` FAIL.

Failures met on the way, both fixed and committed:

- One full run showed a data race in `test/chatflow`
  `TestHubRevokedLaunchStartsNoAgent`: a hub restart's `hub.New` wrote
  `sshx.Pool.OnDeath` while an earlier connection's watcher read it
  (this branch does not change the code involved; not reproduced on the base,
  where it was not tried). The watcher now reads the hook under the pool's lock and
  `hub.New` sets it with `Pool.SetOnDeath` (`d4724e4`); that test 5 times
  under -race and both packages clean afterwards.
- One full run failed `TestDeleteWaitsForASurvivingDescendant` and the first
  100-run repeat hung in `TestDeleteRepeatedWhilePending`: the request that
  starts a deletion job could miss the job's first attempt (published
  before it read the counter: a hang) or kick a needless second attempt.
  Fixed in `b9c2e36` (the starting request answers with the first attempt;
  only a request for a running job asks for an immediate retry); the 100
  runs above and both full runs are after it.

## Private data

`git diff origin/chat...HEAD`, added lines, searched with a pattern of the
private names known to the operator (machine names, people's names,
hostnames, tailnet names, home paths): 2 lines, both from the chat-ui-5
web commit `5ac696a` already on this branch's base (a computer model name
used as an example in a badge function's comment and its unit test,
`web/src/chat/sidebar/navModel.js`, `navModel.test.js`); web files were not
to be edited here, so it is left for the page's builder. The commits of
this branch (`git diff 14e23a7..HEAD`) add 0 such lines. Fixture paths
under `/home/dev`, `/home/tester` and `/home/alice` were not counted.

## What the web page must change

- `DELETE /api/threads/{id}` may answer `202` with
  `{"status":"deleting","machine","text"}`: the page treats any `res.ok` as
  done and leaves the chat. It should keep the row, show `text`, and wait
  for `shell.removed` (which follows when the deletion completes).
- A thread with `attention.kind == "deleting"` is being deleted: it cannot
  be opened (subscribe answers not found) or used. `navModel.js` shows any
  attention as Failed with its text; it should show a deleting state with
  `attention.text`, offer no actions on the row except, perhaps, Delete again
  (which retries at once), and not count it as unread or failed.
- The capability `linkedTerminal` (false in this release): hide the chat's
  terminal action when it is false. A `403` with code `linked_terminal_off`
  is the hub's refusal if the page asks anyway.
- A creation may be refused with `403` code `account_not_allowed`; show its
  `error` (it names the machine).

## Not done

- The two linked-terminal findings (account binding at the first open,
  fencing a PTY in use on revocation): the feature is off instead.
- A surviving descendant is detected only as far as the runner's stop can
  verify the process group (`cmd/papaya-runner` `verifyAgentGroup`): a
  member that left the group (a new session or process group) or cleared
  its environment is not seen by it; a member that cleared its environment
  makes the group unverified, which keeps the deletion pending until a
  person acts. A `papaya-runner stop` that cannot prove the group drained
  keeps the thread deleting; the operator command is then the way out.
- No end-to-end test with a real surviving descendant (the fake agent has
  no option to leave one); the runner's group-drain logic has its own tests
  in `cmd/papaya-runner`, and the hub side is tested with the fake runner.
- The operator command takes effect at the deletion's next attempt (up to
  two minutes), not at once; a running hub is not signalled.
- The account rule binds the login, not the effective uid behind it: an
  operator who configures a login that maps to a shared or privileged uid
  on the machine is not stopped by it (the existing claim and shared-account
  checks still apply). The principal and residual terminal-access checks,
  the isolated walkthrough and the rollback rehearsal of
  `reviews/switch-tonight.md` are not part of this branch.
- No web file was edited; no browser test was run.

## Deletion, second pass

Review `reviews/release-0.4b-5a7aa16.md` (on `chat-qa`), blocking: "A
missing runner binary is treated as proof that its agent stopped." The
attach client returned `ErrNotFound` for exit status 127, deletion took it
as absent runner state, audited the exit confirmed and called
`RemoveState`, a shell `rm -rf` of the thread's directory; the runner's
attach and stop reported any Stat failure as missing.

### First: a switch (`8ffbb3c`, shippable alone)

`pilotDeleteThread` in `internal/httpapi/chat_caps.go`, overridden either
way by `PAPAYA_CHAT_DELETE` (1 or 0; `config.Config.ChatDelete`,
`chatwire.Options.DeleteThread`, `httpapi.ChatOptions.DeleteThread`). Off:
`DELETE /api/threads/{id}` answers `403 {"error":"deleting chats is
switched off on this hub","code":"delete_off"}` before anything else (no
lookup, no write, no remote command); a thread already deleting still
completes or stays pending (the switch gates new requests only); the
operator's `forget` still works; the hello carries
`capabilities.deleteThread`. Committed off; turned on by default in
`1006dfe` once the rest below was complete (`PAPAYA_CHAT_DELETE=0` is the
fallback). Tests (`internal/httpapi/chat_delete_switch_test.go`):
`TestDeleteSwitchedOffChangesNothing` (own, missing and someone else's
thread: same 403, thread, audit trail and runner calls unchanged, hello
false), `TestDeleteSwitchedOnDeletes`, `TestDeleteSwitchDefault`,
`TestDeleteSwitchedOffLetsAPendingDeletionComplete` (202 with the switch on,
a hub restarted with it off refuses a new DELETE and still completes the
pending one); `internal/config` `TestChatDelete`; the hello shape test.

### The three states

The runner client (`internal/runner`) keeps three answers apart, end to end:

| answer | when | proves |
|---|---|---|
| `ErrRunnerMissing` | the remote shell's exit 127 or 126: the executable is missing or cannot run | nothing |
| `ErrNotFound` | papaya-runner ran and found the thread's state directory absent (`papaya-runner: runner: thread not found`, exit 1, or attach's `err` frame) | absence |
| `ErrUninspectable` | papaya-runner ran but `Lstat` failed otherwise (permission, I/O, a component that is not a directory) | nothing |

`cmd/papaya-runner` `inspectThreadDir` gives the last two for attach, stop
and remove. A start on a machine whose runner is missing still installs it
(`actor.dial` provisions on `ErrRunnerMissing` as on `ErrNotFound`; the start
finds a runner still alive and changes nothing), but `ErrRunnerMissing` is
never taken as "no runner state".

### What counts as evidence

Only an answer of the papaya-runner binary, on the hub's checked
connection (`runner.Client`). For a thread that was launched
(`AttachGen > 0`): the drain is `papaya-runner stop` answering stopped (the
process group drained; graceful, then forced), recorded as
`exit_confirmed`. Absence (`ErrNotFound`) counts as confirmed only for a
thread that never ran a process (`ranAProcess`: no `RunnerLogID`,
`RunnerProc`, `RunnerSeq` or `NativeOpened`) or after `exit_confirmed` is in
the audit trail; otherwise it is unknown and the deletion waits ("Deleting:
waiting for <machine>: its runner state is gone from there while its agent
may still run, so whether it stopped is unknown"; the way out is to check
the machine and use `forget`). Uninspectable: waits ("…: its runner state
there could not be inspected"). Executable missing: the hub reinstalls it
(`EnsureBinary`, the normal idempotent path) and goes on only after a
confirmed drain; while that fails it waits ("Deleting: waiting for
<machine>: Papaya's runner is not installed there any more") and removes
nothing. The pending thread keeps its claim; the machine keeps the socket,
metadata and log, across a hub restart.

### The remove subcommand

`papaya-runner remove --thread ID` (`cmd/papaya-runner/remove.go`) replaces
the hub's `rm -rf`: the state root, its `threads` folder and the thread's
directory must be real directories owned by the account with mode 0700 (no
symlink); it takes the thread's `runner.lock` (waiting up to 3 s for a
runner finishing its exit, never for a live one); it requires the group in
`meta.json` verified drained (`verifyAgentGroup`, as `stop`) and neither
the recorded agent nor runner alive; it removes only that directory and
answers `{"k":"removed","thread":ID}` once it is gone. A refusal changes
no file (a missing lock file is created only when the removal goes ahead).
`RemoveState` treats its answer as the confirmation (the `List` check after
it is gone); `ErrNotFound` from it is accepted because the drain is
recorded by then. A papaya-runner older than `remove` (answering `unknown
subcommand "remove"`) is replaced through `EnsureBinary` first
(`TestDeleteWithARunnerOlderThanRemove`).

### The SHOULDs

The final `thread.delete`/`ok` is committed with the thread's removal in one
transaction (`store.Store.DeleteThreadAudited`, SQLite and memstore); a
failure leaves the thread deleting and the attempt is retried. The `forget`
text in `docs/chat/pilot-try-out.md` (and `threads/delete.go`) now says to
isolate or retire the old account before relying on the released claim.

### Tests

- `test/chatflow` `TestDeleteWaitsWhileTheRunnerExecutableIsMissing` (real
  runner): an agent with a live descendant (new fake agent flag
  `--descendant`: a `sleep` in its process group); the executable renamed
  away and the hub's binary provider failing; DELETE pending with the
  not-installed text, the thread deleting, no claim release, no removal
  report, the state directory's files byte for byte (socket, `meta.json`,
  log, lock, stderr) and agent, descendant and runner alive; the same after
  a hub restart (once the resumed attempt has tried an install) and a
  repeated DELETE; executable restored: the repeated DELETE completes, the
  directory is gone, no pid of the agent, runner or descendant is left, the
  records are gone, one claim release and one removal report, the audit
  steps in order.
- `internal/threads/delete_evidence_test.go` (fake runner): executable
  missing (pending, nothing stopped or removed, an install tried; completes
  after a reinstall), never-run thread with absent state (completes),
  launched thread whose state vanished (pending, unknown, twice), absence
  after a recorded drain (completes, no second stop), uninspectable state
  (pending, then completes), the atomic end (store failure: still deleting,
  no `ok`; then exactly one).
- `internal/store` `TestDeleteThreadAuditedIsAtomic` (SQLite triggers fail
  the audit insert, then the thread delete: neither happens; then both).
- `cmd/papaya-runner/remove_test.go`: absent and uninspectable distinct for
  attach, stop and remove; remove refuses a live runner (files unchanged)
  and removes after its stop; refuses a live group without a runner; refuses
  symlinks (thread directory and threads folder), targets untouched.
- `internal/runner` `TestRunnerCommandAnswersStayDistinct` (stop and remove:
  127, 126, uninspectable, absent, other; no shell removal is ever sent);
  the fresh-machine attach now expects `ErrRunnerMissing`.
- Undo check: `internal/runner/client.go` and `internal/threads/delete.go`
  put back as in `8ffbb3c`, the end-to-end test fails with "accepted: the
  runner's state directory was erased" (`lstat …/threads/<id>: no such
  file or directory`); restored.

### Runs (`2f509f5`)

- The full command (gofmt, build, vet, `go test -race -count=1
  ./internal/... ./cmd/... ./test/chatflow/...`, `./test/arch/...`):
  `gofmt:[]`, every package ok (chatflow 67 s).
- `-race -count=30 ./internal/threads/ ./internal/runner/`: runner ok;
  threads 29 of 30 passes of the package: one `TestDetachAndReattach`
  timeout ("the thread offline, then online again"). It is not caused by
  this pass: the same test failed 1 of 40 runs on `8ffbb3c` (before any of
  it) under the same load. An earlier 30-run also caught a race in the new
  `TestDeleteANeverRunThreadWithNoState` (it read the removal report before
  the job sent it), fixed in `2f509f5`.
- `-race -count=3 ./test/chatflow/`: ok (191 s).

### Not done

- `TestDetachAndReattach` stays flaky (above); not investigated here.
- The runner's own `list` does not report a drained group; drain evidence
  comes from `stop` only.
- `remove`'s path checks are done before the removal, not with
  `openat`-style handles: a process of the same account racing to swap a
  directory for a symlink between the check and `RemoveAll` is not
  excluded (`RemoveAll` itself does not follow symlinks inside the
  directory).
- The page's side (hide Delete on `deleteThread: false`, the `delete_off`
  code) came with the chat-ui-5 merge (`af3195e`); no web file was edited
  here and no browser test was run.
