# B8: forced stop, reconnect backoff, unmatched runner errors

Branch `chat-core-b8`. Only `internal/threads` changed (plus one assertion in
an existing test, see "Contract gaps"). The reservation protocol at the top of
`actor.go` is unchanged and is what the forced stop uses.

## What changed and why

The end-to-end test (`chat-e2e`, `henry-e2e.md`) found three gaps on the
manager's side.

### 1. Forced stop (`forcestop.go`)

`run.interrupt` with `force` was refused. It now asks the runner to stop the
process the active run belongs to: `Conn.Stop(ctx, proc, true)`, always naming
that process (`a.proc` when the stop is decided), never the empty "whatever
runs".

Order of events, and why:

1. **Decide and commit** the stop's record (interrupt item
   `thread/interrupt:force.<proc>`, status running, `Interrupt{By, Forced}`),
   the audit entry, thread status `stopping`, with `ExpectPolicy`. The commit is
   the authorisation point (same rule as a normal stop: the caller must see the
   thread; the policy version is checked at the commit). A refused caller gets
   nothing fenced, sent or written.
2. **Fence first**: right after the commit, before any call that can block,
   `fenceNow(proc)` fences the process and captures the sender's reservation.
   The stopped process becomes the actor's retired process, so pump, steer,
   answer and settings already refuse it, the fence is copied onto every new
   link, and `stopRetired` asks Stop once per connection.
3. **Stop** is sent on its own goroutine (`stopRetired`).
4. **Classify**: the outbox is read only now; rows of the process not reserved
   become undeliverable with reason `"stopped"`, the reserved (or logged) one
   unknown until its ack or written record. A permission change in flight to
   the process is void (as for a protocol violation).

Outcome, whichever comes first:

- the process's `exit` (or a `start` that replaces it) in the log: the run ends
  `interrupted` (`agent.RunInterrupted`, "You stopped"): the session's turn end
  becomes the interruption. A run whose turn the session never saw open ends
  interrupted too if its message may have reached the agent (logged, with the
  sender, or stored sent/unknown), and `cancelled` (`agent.RunCancelled`, the
  contract's status for work that never reached the agent) only if it did not;
  its unsent message row is then undeliverable "stopped". Requests of the process are cancelled by the
  session as at any process end. The item becomes completed with `Done`.
  Queued work starts in process N+1, launched with resume.
- `ErrStaleProcess` from Stop: the process had already ended. Nothing about
  the running process changes: the fence names only the stopped process, no
  detach. The item becomes failed, the thread no longer shows stopping, and the
  run ends as the log says.

The command is answered when Stop returns (an attached Stop only submits the
request): nil gives ok; stale gives ok false. With no connection, or a Stop
already submitted on this connection, it is answered ok at once (the fence is
in force; Stop goes out with the next connection).

Deadline: 15 s (`Config.StopConfirmTimeout`; the interrupt timeout in
`10-performance-memory.md`, the force-stop delay in `03` 3.4), started at the
decision, on `Config.NewTimer`. When it fires before the process ends, the
thread gets the notice `thread/notice:stop:<proc>` and its last error, a
command still waiting is answered ok false, and the fence stays until that
process ends. A late exit still ends the run interrupted.

Idempotent: until the process ends, another forced stop for it sends nothing,
gets the same answer (waiting for it if needed), with its own receipt and
audit entry. With no process for the run at all (none started, e.g. the
machine unreachable), the run ends at once with nothing sent: cancelled when
its message never reached an agent (`TestForcedStopBeforeAnyProcess`),
interrupted if it was handed to an earlier process. `RunCancelled` is used only
through `stoppedStatus`, from `cancelUnstarted` and from the exit path.

Restart: a fresh actor finds the in-flight item (`loadSteers`), fences the
process when the log replays its start, and asks Stop again; the deadline runs
again unless its notice is stored.

### 2. Backoff (`retry.go`)

Every retry now waits on `Config.NewTimer` (previously `time.NewTimer`): 250 ms
doubling to a 30 s cap, each wait shortened by up to 20 % (`Config.Rand`), so
the jitter never exceeds the cap. The schedule resets when a connection has
caught up (`synced`), a start succeeds, or a write is acknowledged; a link that
attaches and breaks before `synced` keeps backing off. `Config.Backoff`, when
set, is used as given (tests and the e2e harness use it); a zero wait still
goes through the select loop.

From the first failed attempt to reach the runner (attach, or provisioning)
the thread shows offline and one notice per outage
(`thread/notice:offline:<id>`), rewritten only when the reason's text changes.
A broken connection alone only shows offline (a notice per dropped connection
that reattaches at once would be noise, and an existing test pins that).

`runner.ErrNotFound` from an attach that may start the agent provisions and
attaches again, as before (no wait). A provisioning failure waits like any
other failure and the notice shows the provisioning error (not the
`ErrNotFound` of the attach that follows it).

A command that needs the runner (one that commits a line for the agent, a
forced stop, a command parked until the session catches up) retries at once,
at most once per wait: the flag clears when a timer-driven retry fires or the
runner is reached.

### 3. Unmatched error frames (`retry.go` `runnerErr`, `actor.go` `handleStopResult`)

An `err` frame from `Next` no longer always detaches. It detaches only when its
message is one of the terminal contract errors (matched by the error's text,
as the runner client's `mapRunnerError` does):

| Detaches | Why |
|---|---|
| transport error from `Next` | the stream is gone |
| `ErrReadOnly` | a newer attach generation owns the writes: this connection can never write again (already a detach on a write) |
| `ErrClosing`, `ErrStopped` | the agent is closing or has exited: the runner's state must be read again from a fresh attach |

Anything else (`ErrStaleProcess` from an older client's stop, "invalid hub
frame", an id conflict) keeps the connection: it is logged once per distinct
message (`Config.Logf`, message clipped to 300 characters, never an outbox
line) and shown as one notice. At most 16 distinct messages per actor.

`ErrStaleProcess` returned by `Conn.Stop` is the outcome described in 1. A
non-stale Stop error still drops the connection while the stopped process
runs, as before: it is a correlated result, and a fresh connection asks again.

## Requirement → test

| Requirement | Test |
|---|---|
| fence before Stop; unreserved row "stopped", zero writes; reserved row unknown then sent; exit → interrupted, who stopped, receipt; N+1 with resume | `TestForcedStopFencesBeforeStopping` |
| stale: replacement untouched, completes a turn, no detach; Ack conflict "that process already ended"; repeat same answer | `TestForcedStopOfAnEndedProcess` |
| confirmation deadline: notice, last error, waiting command told, fence stays; late exit interrupts the run, open request cancelled | `TestForcedStopConfirmationDeadline` |
| double forced stop: one Stop, same answer, two receipts | `TestDoubleForcedStop` |
| racing the turn end, both orders: one terminal status | `TestForcedStopRacingTheTurnEnd` |
| other member: not_found; revoked policy: forbidden; nothing written, no fence | `TestForcedStopRefusedWritesNothing` |
| stop survives a restart | `TestForcedStopSurvivesARestart` |
| no process for the run: cancelled, message row "stopped" | `TestForcedStopBeforeAnyProcess` |
| delay sequence with fixed jitter, reset after success, notice once | `TestReconnectBacksOffAndResets` |
| a command retries at once, once per wait | `TestCommandRetriesAtOnceOncePerWait` |
| ErrNotFound provisions instead of backing off | `TestNotFoundProvisionsWithoutBackoff` |
| provisioning failure backs off and is visible | `TestProvisioningFailureBacksOff` |
| unmatched error: no detach, one notice, one log line; terminal errors detach | `TestUnmatchedErrorFrameKeepsTheConnection` |

Test helpers (new, in the test files only): `tapRunner` wraps the fake runner
to fail `EnsureBinary`, withhold a connection's frames and inject frames;
`harness.rebuild` builds the manager with an edited `Config`.

## Decisions

- Stale stop Ack: `ok: false`, code `conflict`, message `that process already
  ended`. Conflict is the existing code for "contradicts the current state";
  not_found is reserved for hidden or missing threads and requests.
- Deadline: 15 s.
- Undeliverable reason for a stopped process's rows: exactly `stopped`.
- Jitter: subtract up to 20 %, so the 30 s cap holds.
- The forced stop's receipt is stored when its answer is known, on its own;
  its effects were committed at the decision (see gaps).

## Commands and results

Load checked before every run (waited while above 5). Every run:

```
flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v <worktree>:/src -w /src golang:1.26 sh -c 'gofmt -l internal/threads; go build ./... && go vet ./internal/threads/... && go test -race -count=1 ./internal/threads/... && go test -count=1 ./test/arch/...'
```

Three runs in a row, each:

```
ok  	github.com/martoast/papaya/internal/threads	3.3s-3.6s
ok  	github.com/martoast/papaya/internal/threads/memstore
ok  	github.com/martoast/papaya/test/arch
```

New tests 200 times under race (same image and flags):
`go test -race -count=200 -run "ForcedStop|Reconnect|CommandRetries|NotFoundProvisions|ProvisioningFailure|UnmatchedErrorFrame" ./internal/threads/`
→ `ok  github.com/martoast/papaya/internal/threads 36.126s`.

Undo checks (each change reverted, its tests run, then restored):

- forced stop routed back to the old refusal: all 8 forced-stop tests fail.
- old schedule (500 ms doubling, no jitter) and no kick: the three backoff
  tests that assert waits fail (timed out waiting for the 225 ms wait);
  `TestNotFoundProvisionsWithoutBackoff` passes, as expected: it guards
  behaviour that did not change.
- kick alone disabled: `TestCommandRetriesAtOnceOncePerWait` fails.
- every err frame detaches again: `TestUnmatchedErrorFrameKeepsTheConnection`
  fails ("3 attaches after the error, want 2").

## Other retry loops (audit)

| Loop | Bounded by |
|---|---|
| reconnect after attach/provision failure, detach | backoff (now) |
| write failure other than stale/read-only (`holdRetry`) | the same backoff; a write ack resets it |
| failed Stop of a retired process | detach, then the backoff |
| `handleConnResult` re-attach after a start, or from an earlier point (`check`) | once each per attempt |
| `Manager.Do` / `Subscribe` | two attempts |
| `loadSteers` paging, `pump` loop, `Subscription.pump` | finite data / channel waits, no retry |

No loop retries without a timer or a bound.

## Contract gaps

- `TestInterrupt` (`manager_test.go`) asserted that force stop is refused
  (`CodeInvalid`). Requirement 1 removes that; the three lines are deleted.
  Nothing else in existing tests changed.
- `agent.Run` has no field for who stopped it; the run's interrupt item
  (`Interrupt{By, Forced, Done}`) carries it.
- 12 R1 says a command's receipt commits with its effects. A forced stop's
  outcome is not known at its decision, so its effects commit first and the
  receipt follows with the answer; a retry in between finds the stop and joins
  it.
- `RunnerFrame` has no error code: terminal errors are recognised by the
  sentinel's text inside `Msg`, as the client does.
- `requeueSteers` tells the person a steer "reached the agent" when its row
  was made undeliverable by a fence (forced stop or protocol violation). It
  predates this change; left alone.
- e2e bug 1 (a fresh machine's attach fails with `read hello: EOF`, not
  `ErrNotFound`) is in the runner client; with it, the manager now backs off
  and shows the error instead of retrying ten times a second, but still never
  provisions.

## Revision: interrupted, not cancelled

A started run that is force-stopped ends `RunInterrupted`; `RunCancelled` is
kept for a run whose message never reached the agent. Tests updated. Three
clean runs of the required command again (threads 3.2 s each, memstore and
arch ok), and `-race -count=200 -run ForcedStop`: `ok ... 18.985s`.

## Known limits

- The exit-path case that ends `cancelled` (a run whose message was never
  logged or handed to the stopped process) has no test of its own; it shares
  `stoppedStatus` with the tested no-process case.

- A forced stop for a process whose stop is decided already joins it even if
  the active run changed meanwhile (the first run ended and a queued one
  started); the later run continues in the next process.
- After a stale outcome, the stopped process's rows keep the reason `stopped`
  although that process ended on its own.
- The outage notice is not marked resolved when the connection comes back; the
  offline flag clears.

## Second revision, answering reviews/chat-core-b8-3126e22.md

### Blocking 1: a retried stop could stop a replacement after a restart

The forced stop's receipt is now part of its decision batch (12 R1). The
store keeps one receipt per (person, clientId) and never changes it
(`Batch.Receipt`, `PutReceipt`), and its result is an `agent.Ack`, which has
no "pending" state; the store contract is unchanged. So the receipt records
what is known at the decision: the stop accepted for the process it names,
`{ok: true, runId, itemId}`, where `itemId` is `forcedItemID(thread, proc)`
and so names the process. The decision batch carries the client id, the
payload hash (both in the receipt), the process (the item id and the
receipt's `itemId`), the run, and the outcome pending (the interrupt item,
status `running`).

- The command is answered with that ack at its decision; it no longer waits
  for `Conn.Stop`. A retry with the same clientId, at any time (after a
  crash, after the old process's exit has been replayed, with a replacement
  running), is answered from the receipt by `execute` before anything is
  decided: never a new stop. Another payload under the same clientId is the
  usual conflict.
- The final outcome reaches the thread as events: the stop's item completes
  when its process ends (the run interrupted); a stale refusal fails the item
  and adds a notice (`staleNoticeID`, "that process already ended"); the
  confirmation deadline keeps its notice and last error.
- A second forced stop (another clientId) of the same process sends nothing
  and is answered with the outcome as known now (accepted, or conflict with
  `msgStopStale` / `msgStopUnconfirmed`), its receipt and audit entry in one
  batch (`conclude`).
- The waiter list, `answerIfSubmitted`, the deferred receipt and the
  close-time "busy" answers are gone.

### Should: refusals at the decision's commit

The decision commits through `commitDecided`/`commitWith`, shared with every
mutating command: `store.ErrExpired` is forbidden `msgExpired`, a commit-gate
refusal forbidden `msgPaused`, neither leaves a receipt nor a stop item.

### Tests

- `TestRetriedForcedStopAfterACrashLeavesTheReplacementRunning`: the
  reviewer's scenario. A store wrapper lets the decision batch commit and
  holds every later write; the manager is closed right after the decision;
  the old process exits while the hub is down; a fresh manager on the same
  store replays the exit; a new message starts run1.2 with a request open;
  the retry of `c-force` gets the recorded ack, no Stop names run1.2, no stop
  item for run1.2 exists, the stored receipt equals the ack, the same
  clientId with another command is a conflict, and run1.2's request is
  answered and its run completes.
- `TestRetriedForcedStopAfterACrashStopsOnlyTheOriginalProcess`: the same
  crash with run1.1 still alive: the fresh hub asks the runner again naming
  run1.1; a retry while it is in flight and another once run1.2 runs both get
  the recorded ack; every Stop ever sent names run1.1.
- `TestForcedStopRefusedAtTheCommitIsForbidden`: session expired by the
  store's clock, and the commit gate refusing: forbidden with the usual
  messages, no receipt, no stop item, no event, no Stop; the retry once
  allowed is decided afresh.
- Undo check: with `forcestop.go`, `commands.go`, `actor.go` at the previous
  commit, `TestRetriedForcedStopAfterACrashLeavesTheReplacementRunning`
  fails: "the retry was decided as a new forced stop of the replacement".
  (The second scenario passes there: with run1.1 still running, the old code
  joins the stop found in flight.)

Existing tests changed because they encoded the deferred receipt (the
defect): `TestForcedStopFencesBeforeStopping`, `TestDoubleForcedStop`
(answered at the decision instead of after `Stop`), `TestForcedStopOfAnEndedProcess`
(the command is accepted; the stale outcome is read from the item and its
notice, and a later stop of that process is told `msgStopStale`),
`TestForcedStopConfirmationDeadline` (a stop after the deadline is told
`msgStopUnconfirmed`). The contract-gap bullet above about the receipt
following the answer no longer holds.

### Commands and results

The required command with `./internal/threads/...`, three runs in a row:
`gofmt:[]`, build and vet clean, `ok internal/threads 3.466s / 3.434s /
3.639s`, `ok internal/threads/memstore`, `ok test/arch`. The new tests 200
times under `-race` (`-count=200 -run 'AfterACrash|RefusedAtTheCommitIsForbidden'`):
`ok internal/threads 12.046s`.
