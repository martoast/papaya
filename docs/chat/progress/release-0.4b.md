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
