# B11: the sidebar's status fields, idle close, settle and delete

Branch `chat-core-b11`, from `origin/chat-wire` at `d039b30`. Three pieces:
the fields the sidebar's status slot needs on a thread (`17-layout.md`
17.3); settling and deleting a thread (the owner on the real page: "I
don't see a way to delete sessions"); and closing idle agent processes, a defect found on the first real
instance (each idle thread kept a `claude` process and its tool servers,
about 320 MB, alive indefinitely; three idle threads exhausted a small
server's memory).

## A. Wire additions (`agent.Thread`)

Every field travels in the existing `shell.thread` frame (and the thread
snapshot and `thread.event`) as part of the thread. Each change is part of a
committed thread event, so a shell subscriber gets it with the sidebar
poll's usual coalescing; nothing ticks: the page counts the time itself.

| JSON | Type | Omitted when | Driven by |
|---|---|---|---|
| `activeRunStartedAt` | int64 ms | no active run, or it has not begun running | the active run's `startedAt`, set when the agent reports the turn started (`RunUpdate{running}`), never when it was queued; kept through waiting for approval |
| `lastRunStatus` | `completed` \| `interrupted` \| `failed` \| `cancelled` | no run has finished | the finished run with the latest `completedAt` (ties: the later ordinal) |
| `lastRunEndedAt` | int64 ms | as above | that run's `completedAt` |
| `machineName` | string | the hub never knew one | the display name configured on the hub for the thread's verified identity key (`machine`, unchanged) |
| `queuedCount` | int | 0 | the number of queued runs. This field already existed and meant exactly "how many runs wait behind the active one", so no second `queued` field was added |
| `attention` | object `{"kind": ..., "text": ...}` | nothing to show | see below |

Example: `{"machine":"node:n1","machineName":"desk","status":"running",
"activeRunId":"r2","activeRunStartedAt":1700,"lastRunStatus":"interrupted",
"lastRunEndedAt":1600,"queuedCount":2,"attention":{"kind":"not_sent","text":"Your message was not sent: the session that sent it ended or its access changed before it was sent."}}`.

`attention.kind` is a closed set (`agent.Attention*`); `text` is one short
sentence built from the reason the hub already has. One shows at a time;
`quarantined` goes over the others and is never replaced by them.

| kind | Set | Cleared |
|---|---|---|
| `quarantined` | the hub's state of the thread's machine (`threads.Config.Machine`) says its identity is quarantined (`Changed`) or latched; applied by `Manager.RefreshMachines` after every verification pass, the pass a dial's quarantine kicks, and the first pass at start | the next refresh that finds the machine verified again (an admin's acceptance) |
| `not_ready` | the agent could not be started: the F4 limit reached (`giveUpStart`), or its launch was refused (`failStart` from `LaunchSpec`) | an agent process starts for the thread (its start record, `processStarted`) |
| `not_sent` | a message, steer, approval answer, or the permission change made for a message, was withdrawn by the dispatch gate before it was written (`refuseDispatch`, also at launch) | the next `message.send` accepted in that thread (chosen over "opened": opening is not a command the manager sees, and a person who sends again has acted on it) |

What is stored and what is derived. The run fields are derived in
`batch.syncStatus` from the runs each batch leaves, and stored with the
thread so a sidebar is read without its runs. `machineName` and `attention`
are stored (they must survive a restart; `quarantined` is also re-derived by
the first verification pass). Store-only, never on the wire: `RunnerProc`,
the agent process the applied runner log last showed running (part B).

SQLite schema v4 (forward only, defaults): `machine_name`, `attention_kind`,
`attention_text`, `runner_proc`, `active_run_started_at`, `last_run_status`,
`last_run_ended_at`. A thread stored at v3 gets its run fields from its runs
in the migration. v4 is new in this branch and was extended there with the
attention columns before any release.

Where the machine name comes from: `httpapi.Chat.MachineState(key)` (the
manager does not import httpapi; `chatwire` injects it as
`threads.Config.Machine`). The name is the setup machine whose recorded
identity has that key (the first by name, as `canonicalTarget` chooses),
else the static or terminal host configured as it. A machine no longer
configured, or quarantined, has no name, and the thread keeps its last one.
A rename refreshes through the thread's actor when one runs it, otherwise
under the manager's lock (no actor can start meanwhile; an actor reads its
thread again as it starts). A new name is an event but does not move the
thread in the sidebar (`threadTouched`: `updated_at` stays).

## B. Idle close (`internal/threads/idle.go`)

Rule. A thread is idle when its runner log shows an agent process on a
connection that has replayed to its end, the session has caught up, no run
is active or queued, no request is pending, nothing is with the sender
(`inflight`: before or after its reservation), no hub line is logged without
its written record, delivery is not on hold, no start, permission change,
forced stop or retirement is in progress, and (read from the store just
before the hint) no outbox row is pending. After `Config.IdleCloseAfter`
(default 2 minutes; negative disables; timers from `Config.NewTimer`)
measured from the last activity, the actor sends the runner's idle hint
`SetIdleOK(true, proc, seq)` with the running process and the last sequence
applied. Activity: a runner line not applied before (a catch-up line counts
from its own log time), a command, any change that moves the thread.

Mechanism used: the hint alone. The runner (`cmd/papaya-runner`
`setIdleOKLocked`, `onIdleTimeout`) honours it only for the running process
with its log still ending at `seq` and nothing being read or written, then
closes after its own wait unless a write it accepts or an agent line clears
the hint first. The manager sets that wait (`Spec.IdleCloseSec`) to 1 s at
every launch, since the hub has measured the idle time already. No stop,
graceful or forced, is ever sent by idle close. A refused hint is not
answered: the hub learns of it from the line that made it stale, which is
activity, so the wait starts again and a new hint follows.

Linearisation point of a message against the close: the runner's daemon
lock, under which `handleWrite` checks `closing` and clears the hint, and
`onIdleTimeout` sets `closing`. Write first: the hint is cleared, the process
lives and gets the message. Close first: the write is refused with
`ErrClosing` before anything is logged; on the hub that reserved row's
refusal is definite (never unknown), delivery holds until the exit record
(`holdLifecycle`, as for a stale process), and the turn, addressed to no
process in particular, starts process N+1 with `--resume` and is delivered
once (`processEnded` does not fail a run whose turn never reached the
ended process).

What the person sees: nothing. The exit has nothing open to settle, so no
notice, error or run outcome; no event is committed (only `runner_proc` is
cleared); the status is kept.

Restart. The thread stores `RunnerProc`; `Resume` also reattaches idle
threads that have one while idle close is on. Their idle time counts from
the stored `updated_at` (the last activity recorded), so they are closed
when what remains of it has passed, or as soon as they have caught up.

Setting: `PAPAYA_CHAT_IDLE_CLOSE`, a duration, default `2m`, `0` disables
(`config.Config.ChatIdleClose`, documented in `pilot-try-out.md`).

## C. Settle, unsettle, delete

Commands on the chat socket, carried like `thread.set` (receipt, policy
version, commit gate, visibility, audit entry with the command type):

    {"type":"thread.settle","clientId":"c1","threadId":"t_..."}
    {"type":"thread.unsettle","clientId":"c2","threadId":"t_..."}

Answered with the usual `ack`. Settling a thread with an active or queued
run or a pending request is refused: `{"code":"conflict","error":"the
thread is working, has messages waiting or a question open: stop it
first"}`. Settling sets `settledAt` (the thread stays in the shell snapshot
with it) and closes its agent at once by the idle-close path (the hint,
with no wait), also when idle close is off; settling a settled thread is
ok and changes nothing. A `message.send` accepted in a settled thread
unsettles it.

Deletion is one route, no socket command:

    DELETE /api/threads/{id}      (the page only: browser Origin)
    204                           deleted
    404 {"error":"no such thread"}  missing, not visible to the caller, or already deleted
    500                           a step failed; the thread stays marked and a repeat (or the next start) goes on

Steps (`internal/threads/delete.go`), each safe to repeat: (1) the thread is
marked deleting (`deleting_at`, durably, with the writer generation the
next steps attach with and an audit entry `thread.delete`/`started` naming
the caller); its actor ends, which ends its subscriptions (the socket then
answers them `not_found`), and no command or subscription reaches it from
then on; (2) its agent process, named by instance, is stopped gracefully,
then forced after `StopConfirmTimeout` (15 s) without its exit record; (3)
`runner.Client.RemoveState` removes the runner's state on the machine, over
the checked connection; a machine that cannot be reached, or a process that
does not end, is recorded `thread.delete.runner`/`unresolved` and does not
block the deletion; (4) the hub releases the account claim
(`Chat.ReleaseThread`, `ReleaseMachineAccounts`) when the owner has no other
thread on that machine and the claim journal has no claim of theirs there
being taken, all under the journal's lock, so a creation either keeps the
claim or claims afresh; (5) `store.DeleteThread`, then `thread.delete`/`ok`.
Every open sidebar that showed the thread gets `shell.removed` at its next
poll (the thread's events go with it, so the route tells the sockets). A
hub that stops after step 1 completes the deletion at its next start.

What deletion does not remove: files the agent wrote in the thread's folder
or anywhere else on the machine (never touched); the audit entries (the
record of what was done); command receipts, which carry no thread id and
expire after 24 hours; the agent's own session files in its configuration
directory on the machine (the runner's state is removed, not the agent's).
The claim is keyed by the account's effective uid, which a thread does not
record, so all of the owner's claims on that machine are released together,
and only once none of their threads is left there.

## Files changed in accepted packages

- `internal/agent/types.go`: the fields above, `Attention`, its kinds,
  `RunnerProc`; `wire_test.go`: the fixture checker's rules and negative
  cases, a shape test.
- `internal/store`: `ThreadPatch` fields, schema v4, round-trip and
  migration tests; `internal/threads/memstore` the same.
- `internal/threads`: `batch.go` (derivation, attention helpers, patch,
  activity), `actor.go` (machine messages, the thread read again at load,
  idle hooks, `RunnerProc`, `ErrClosing`, launch grace, `failStart`'s
  not-ready), `manager.go` (`IdleCloseAfter`, `Machine`, `Resume`),
  `retry.go` and `commands.go` (attention), new `idle.go` and
  `machinename.go`.
- `internal/httpapi`: `chat_nodes.go` (`MachineState`, refresh after each
  pass), `chat_restart.go` (refresh after the first pass), `chat_target.go`
  (a pass kicked after a dial's quarantine).
- `internal/chatwire`, `internal/config`, `cmd/papaya`: the wiring and the
  setting.
- Part C: `internal/agent/wire.go` (the two commands), `types.go`
  (`DeletingAt`, store only); `internal/store` (`DeleteThread` also removes
  attachments and agent messages, `ReleaseMachineAccounts`, `deleting_at`);
  `internal/threads` (`delete.go`, `decideSettle`, `Config.ReleaseThread`,
  no actor for a thread being deleted); `internal/httpapi` (the route, the
  sidebar's removal, `ReleaseThread`, threads being deleted answered as
  missing).

Existing tests changed: one helper, `retryWaits` in
`internal/threads/retry_test.go`, now skips the idle deadline like the
manager's other deadlines. Test infrastructure gained a clock, the hub
lookups and a fake runner that models the idle hint and `ErrClosing`.

## Tests

- `internal/threads/sidebar_test.go`: `TestSidebarFieldsFollowTheRuns`
  (idle, running, waiting, running, completed, interrupted, failed, a
  queued message; frames in order; same after a restart),
  `TestSidebarAttentionFollowsTheThread` (each kind set, kept over a
  restart, cleared; quarantine not replaced; frames in order),
  `TestMachineNameIsResolvedAndRefreshed`.
- `internal/threads/idle_test.go`: `TestIdleCloseAfterTheIdleTime`,
  `TestIdleActivityRestartsTheWait`, `TestIdleNeverClosesABusyThread`
  (pending request, queued run, row before its reservation, reserved row),
  `TestIdleCloseRacingAMessage`, `TestIdleHintClearedByAMessage`,
  `TestIdleCloseLateOutputIsKept`, `TestIdleCloseAfterARestart`,
  `TestIdleCloseDisabled`.
- `internal/httpapi/chat_machinename_test.go`:
  `TestThreadMachineNameFollowsTheSettings` (name at creation, quarantine
  noted and cleared by the acceptance, rename, removal).
- `internal/threads/delete_test.go`: `TestSettleAndUnsettle`,
  `TestDeleteAnIdleThread`, `TestDeleteARunningThread` (graceful, then
  forced), `TestDeleteOnAnUnreachableMachine`, `TestDeleteResumesAtStart`.
- `internal/httpapi/chat_delete_test.go`: `TestDeleteThreadRoute` (not
  visible, removal frame, second delete, claim released with the last
  thread only), `TestDeleteThreadNeedsThePage`.
- Store: `TestDeleteThreadLeavesNothing` (every table counted),
  `TestReleaseMachineAccounts`; memory store
  `TestDeleteThreadRemovesAttachmentsAndMessages`.
- `test/chatflow/delete_test.go`: `TestDeleteEndToEnd` (state directory
  gone, no process left, folder untouched).
- `test/chatflow/idle_test.go`: `TestIdleCloseEndToEnd` (real runner, fake
  agent, 300 ms: exit reason `idle`, the runner reports no agent and the pid
  is gone, the next message resumes and completes once, history intact).
- Store: `TestThreadSidebarFieldsRoundTrip` (SQLite and memory),
  `TestThreadSidebarMigrationFromV3`. Config: `TestChatIdleClose`. Agent:
  `TestThreadSidebarFieldsShape`, new checker cases.

## Commands and results

Every run in the prescribed container (golang:1.26, `--cpus 1.5`, the
shared module and build cache volume), after checking the load:

    gofmt -l cmd internal test; go build ./...;
    go vet ./internal/... ./cmd/... ./test/chatflow/...;
    go test -race -count=1 ./internal/... ./cmd/... ./test/chatflow/...;
    go test -count=1 ./test/arch/...

Two full runs, clean: `gofmt:[]`, build and vet silent, every package `ok`
(threads 4.5 s and 5.1 s, httpapi 5.2 s and 7.3 s, store 34.9 s and
32.6 s, chatflow 59.4 s and 57.3 s, arch 0.8 s and 0.7 s). The first ran
before the last commit, which changed only a test helper (below); the
second on the final tree.

The new threads tests 100 times under -race:

    go test -race -count=100 -run "TestSidebar|TestMachineName|TestIdle|TestSettle|TestDelete" ./internal/threads/
    ok  github.com/martoast/papaya/internal/threads  25.5s

Two earlier 100-run attempts each failed once, in the model-change
subtests of `TestIdleNeverClosesABusyThread`: the test fired an idle timer
that the actor then replaced (a commit is visible before the actor re-arms
its timer for it), so the firing was lost. A test race, not a product one:
a timer that fires while activity arrives is meant to be discarded. Fixed
by waiting for the agent's last line and a round trip through the actor
(`waitAnswered`); the third attempt above is clean.

## Not done

- Background work does not pin an agent: the adapter does not expose
  running background tasks to the manager, so an agent idle between turns
  with a background command still running is closed after the idle time.
- The memory-pressure close, the per-machine cap and a per-thread override
  (10.2) are not implemented.
- An agent started by an earlier hub keeps the 600 s runner wait from its
  launch spec: it closes ten minutes after the hint.
- A hint the runner ignores without any later line (none is known: every
  reason to refuse comes with a line or an exit) is not re-sent until the
  next activity or connection.
- `quarantined` covers a recorded identity that is quarantined or latched.
  After an admin accepts a machine as a different node, its old threads
  target an identity no record has: they show no attention, though no work
  reaches them.
- The hello frame has no capability for settle or delete: a page built
  with this version offers them; an older hub refuses the commands as
  unknown and does not serve the route.
- Deletion holds the request until the agent is confirmed stopped (up to
  twice the stop's 15 s on a stubborn agent); there is no progress frame.
