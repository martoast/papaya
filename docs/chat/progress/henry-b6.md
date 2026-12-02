# B6, thread manager, first slice: merge candidate

Branch `chat-core-b6`: the integration branch `chat` plus exactly
`internal/threads/**` (the manager and the in-memory reference store it is
tested with). Nothing else changes.

## What it is

`internal/threads`: one actor per live thread that serialises commands from
browsers and lines from the runner. Every change a browser can see is one
`Store.CommitBatch`. `internal/threads/memstore`: an in-memory `store.Store`
that enforces the rule block in `internal/store/store.go`; the SQLite store
must behave the same.

Not in this slice (stated at the top of the package too): HTTP and WebSocket
handlers, attachments, the policy gate (T7), idle hints, agent-to-agent, git,
tools, the model catalog, force stop, the history paging endpoint.

## What the reviewer asked for, and the test that proves it

| Requirement | Test |
|---|---|
| A decision is compared and committed in one transaction with its audit and outbox rows (T6) | TestConcurrentAnswersOneWins, TestAnswerLosingToAnotherWriterIsAlreadyAnswered, TestDecisionBatchChecksPendingAndProcess; memstore: TestExpectPendingMeansUndecided, TestExpectProc, TestExpectPolicy, TestExpectPendingRace |
| A decided request cannot be reopened and answered again | memstore: TestDecisionCannotBeRepeatedAfterAStaleUpsert, TestRequestStatusMovesOnlyForward; manager: TestAdapterResolvedUpdateKeepsTheDecision, TestCancelLeavesAFinalRequest |
| Requests are immutable and attribution is kept | memstore: TestRequestIsImmutable, TestRequestAttributionIsKept |
| The receipt commits with the effects (R1) | TestReceiptIsCommittedWithItsEffects, TestReceipts |
| Fatal: an answer still queued at the violation is never dispatched, including across a restart; the process is stopped; a new one works | TestFatalRetiresTheProcess, TestFatalAcrossARestart (both orders), TestStaleStopDoesNotReachTheNewProcess |
| Outbox states change only inside batches, only forward, sent needs a runner sequence | TestRestartDerivesOutboxStatesFromTheLog, TestProcessExitMidTurn, TestOutboxRowsCarryTheirReason; memstore: TestOutboxRowsStartPending, TestOutboxTransitions, TestOutboxRefusalRollsBackTheBatch |
| Unknown and undeliverable rows are never re-sent; pending rows are re-sent after a restart and deduped by id | TestRestartResendsPendingRows, TestProcessExitMidTurn |
| Replay distinguishes current, overflow and pruned (R2) | TestSubscribeResume, TestSubscribePrunedCursor, TestCatchUpOverflowRestartsFromASnapshot; memstore: TestReplayOutcomes |
| Snapshot in one read view, then live with no gap or duplicate | TestSubscribeSnapshotThenLiveUnderAConcurrentTurn (4 subscribers joining during a turn), memstore snapshot consistency test |
| Streaming text is never stored | TestStreamFramesAreLiveOnly |
| A slow subscriber is dropped without blocking the turn | TestSlowSubscriberIsDroppedWithoutBlocking |
| Restart mid-turn ends in the same stored state, no duplicates | TestRestartMidTurn, TestThreadStateSurvivesARestart |
| Attach generation is stored first and rises | TestAttachGenerationIsStoredFirstAndRises |
| A replaced runner log is not applied | TestReplacedLogIsNotApplied |
| Replay starts at the right process, never feeding an earlier process's lines | TestAttachFromTheRunningProcess, TestResumeFromTheProcessOfTheFirstUncommittedLine |
| Scope: another owner gets not_found | TestScopeIsNotFoundForOtherOwners |
| Authority: an approval needs a caller who may approve; a question does not | TestForbiddenApprovalWritesNothing, TestQuestionAnsweredByAnyCallerOfTheThread |
| A refused or unverified mode change leaves the stored mode | TestPermissionModeRefusedOrUnverified |
| Real recordings end in the adapter's golden state | TestPlainTurnFromRecording, TestApprovalAllowedAndDenied, TestSteerDelivered, TestInterrupt |
| No goroutine leaks; nothing written after Close | TestCloseLeaksNoGoroutines (a race where a write could follow Close, about 1 in 100 runs, was found and fixed in this slice; 600 race runs clean) |

67 tests in `threads`, 39 in `memstore`.

## Evidence on this candidate

In the Go 1.26 container on the hub box, exit 0, gofmt prints nothing:
`go build ./... && go vet ./internal/...`
`go test -race -count=1 ./internal/threads/...` three times in a row: pass.
`go test -race -count=1 ./internal/agent/... ./internal/hub/... ./test/arch/...`: pass
(7 architecture checks).

## Revision answering reviews/chat-core-b6-c454efd.md

| Finding | Change | Tests |
|---|---|---|
| 1. A worker could send through a full-access thread | A send or steer to a thread in full access from a caller who may not approve (a worker machine, an agent, a missing or expired person session) is refused with `forbidden` before any run, item or outbox row exists. Each run records the highest mode its sender may run (`Run.SenderMode`). A queued run does not ride a later raise: at dispatch the agent is set to the lower of the thread's mode and the run's, confirmed, and restored afterwards; a new process is launched in the run's mode, with full access allowed only for an entitled run | TestSendToAFullAccessThreadNeedsAnApprovingDevice, TestQueuedRunDoesNotRideARaiseToFull |
| 2. An unconfirmed downgrade did not fence execution | While a change that lowers the effective mode is outstanding, no turn or steer is dispatched. Dispatch resumes only on a confirmed outcome naming the requested mode. Refused, unverified, a different mode, or no outcome before the deadline: the waiting work is failed with a notice that says how to retry. A process exit voids the change and the work starts in a new process launched in the right mode | TestLoweringHoldsTheWorkBehindIt (delayed success, refused, no mode, different mode, deadline, process exit) |
| 3. Fatal versus the manager's own send queue | Retirement is recorded under the lock the sender takes immediately before `Write`, so no write for a retired process can begin once the Fatal is recorded. A row still queued in the manager becomes undeliverable; one already handed to the transport becomes unknown | TestRetirementWithholdsARowStillQueuedInTheManager (a response paused just before Write, the Fatal committed, the sender released before Stop completes: zero writes) |
| 4. Reconnect could call Start forever | Attach first and read hello; check the log identity; start an agent only when there is no runner or hello shows no process. The fake runner's Start now fails when an agent is already running, so the old behaviour would be caught | TestReconnectToALiveAgentDoesNotStartIt, TestForeignLogIsRefusedBeforeAnyStart |
| 5. Quiet lines did not advance the durable cursor | Lines with no visible effect advance the stored cursor, coalesced (with the next batch, or alone after 64 lines or 250 ms, and always before a stop, a detach or the acknowledgement of a turn end). The rule is documented at the top of batch.go | TestQuietLinesAdvanceTheStoredCursor |
| Should: creation is not one transaction | If the announcing batch fails, the thread is deleted again and the error returned; a second create succeeds | TestCreateThreadLeavesNothingWhenTheAnnouncementFails |

Each fix was also checked by removing it: its test then fails.

### Evidence on this revision

In the Go 1.26 container on the hub box, exit 0, gofmt prints nothing:
`go build ./... && go vet ./internal/...`; `go test -race -count=1
./internal/threads/...` three times in a row: pass; `go test -race -count=1
./internal/agent/... ./internal/hub/... ./test/arch/...`: pass. The four
permission and retirement tests were also run 200 times under -race: pass.

## Second revision, answering reviews/chat-core-b6-50bf3d0.md

| Finding | Change | Tests |
|---|---|---|
| 1. A timed-out mode write could still leave the sender | One handoff reservation, taken by the sender immediately before `Conn.Write` under one lock, decides between a row's reservation and its cancellation or its process's fence (the protocol is documented at the top of actor.go). At the deadline a row not yet reserved is cancelled and undeliverable; a row already reserved is unknown and becomes sent only on an acknowledgement | TestModeDeadlineWithdrawsAWriteNotYetHandedOver, TestModeDeadlineAfterTheReservationLeavesTheOutcomeUnknown, TestLateAnswerToATimedOutRaise (same hub, and across a restart) |
| 2. An unexpected mode response could become the saved setting | The stored permission mode is the owner's SETTING and changes only on a verified answer that matches a person's change, or at once when no process runs. What the agent reports is the OBSERVED mode of that process, kept in memory and rebuilt from the log, never stored as the setting. If the observed mode is above what the next run may execute at, that process is stopped by name and the run starts in a new process launched in the allowed mode | TestUnconfirmedLoweringForARunStartsAFreshProcess (wrong mode, refused, timeout), TestLoweringAnsweredWithAHigherMode, TestAgentsOwnModeReportIsNeverTheSetting |
| 3. Fatal fenced after its commit | The process is fenced the moment the Fatal is seen, rows are classified under that same lock, then the batch commits; a failed commit leaves the process fenced and replay recovers the classification | TestFatalFencesBeforeItsCommit (the commit held open, Stop delayed, the sender released first: zero writes), TestFatalCommitFailureKeepsTheProcessFenced |
| 4. A stopped runner relaunched before its log tail was read | The connection to a stopped runner is kept through catch-up; whether a process is needed is decided only at the synced point | TestStoppedRunnerTailIsReplayedBeforeAnyLaunch (the tail already holds the delivery and the completion: zero launches, no repeat dispatch, completed; the tail shows the row never written: one launch, one delivery) |

Each fix was checked by undoing it: its tests then fail. Stated exactly, as
the helper that wrote the fix reported it: for finding 3 the earlier code
already set the fence inside the row classification before the commit, so
`TestFatalFencesBeforeItsCommit` fails when the fence is moved after the
commit, and the commit-failure test fails only when the early fence is
removed and the failing actor also keeps its link.

Three existing tests changed their expectation, because finding 2 changes
what is correct: `TestPlainTurnFromRecording` and one case of
`TestLoweringHoldsTheWorkBehindIt` now expect the stored setting to stay what
the owner set (previously they expected the mode the agent reported), and
`TestPermissionModeRefusedOrUnverified` creates its thread in the supervised
mode and runs its confirmed case on a second process, since an unverified
raise now stops the process. All their other checks are unchanged.

### Evidence on this revision

In the Go 1.26 container on the hub box, exit 0, gofmt prints nothing:
build, vet, `go test -race -count=1 ./internal/threads/...` three times in a
row, agent, hub and 7 architecture checks: pass. The nine new timing tests
were run 300 times under -race: pass.

## Third revision, answering reviews/chat-core-b6-368de05.md

The one blocking finding: both safety paths called the store before
installing the sender fence.

| Path | Change | Tests |
|---|---|---|
| Fatal | On observing a Fatal for the running process the first step, under the sender lock, installs the fence and records the row the sender had already reserved. Only then is the outbox read, and rows are classified from that recorded reservation | TestFatalFencesBeforeTheOutboxRead (the first outbox read stalled, the sender released while it is blocked: zero writes; then undeliverable with the retirement reason), TestFatalKeepsTheRowReservedBeforeItUnknown |
| Mode deadline | The timed-out mode row is withdrawn by its known id through the reservation first (cancel wins: never written; already reserved: uncertain), from memory only; then the outbox is read and the batch committed | TestModeDeadlineCancelsBeforeTheOutboxRead |
| A failed outbox read | The fence or cancellation stays in place, the actor fails visibly, and a fresh actor completes the classification | TestFatalOutboxReadErrorKeepsTheProcessFenced, TestModeDeadlineOutboxReadErrorKeepsTheRowCancelled |

The rule is now stated once, in the reservation protocol at the top of
actor.go: on any event that must stop dispatch, the fence or cancellation is
installed, and the current reservation captured, before any call that can
block.

The same audit over the rest of the package found the flaw in two more
places, both fixed: the fence decided after an unverified or too-high mode
outcome ran after store reads (now `fenceIfOver` fences first), and `detach`
wrote progress to the store before dropping the link (now it drops the link
first). Checked and already correct: a replaced log, the manager's Close, the
actor's shutdown and its failure path. A process exit needs no fence: every
write names its process and the runner refuses a write for an ended one.

Restoring the old order (store read first) makes the Fatal and deadline tests
fail. One small behaviour change: a mode row settled without ever being sent
no longer counts as "may have reached the agent".

### Evidence on this revision

In the Go 1.26 container on the hub box, exit 0, gofmt prints nothing: build,
vet, `go test -race -count=1 ./internal/threads/...` three times in a row,
agent, store, hub and 7 architecture checks: pass. The five new tests were
run 300 times under -race: pass.

Carried forward as gates, not claimed here: plan mode stays out of the pilot
and must be refused at the entry points (B7 and the interface); the run
against the real runner (causal order, a process-qualified stop, no approval
dispatched after retirement) is its own candidate once the runner client and
the fake agent are merged.

### Added to the known limits (second revision)

- **Plan mode is not usable through this manager yet.** Plan is not ranked
  among the permission modes, so when the agent leaves plan mode after a
  person approves the plan, its observed mode is above "plan" and the manager
  would stop the process. The adapter must link that mode change to the
  approved plan request. No test covers it, and plan mode must stay out of
  the first pilot until it does.
- The case "the stopped runner's tail shows the mode changed" has no test.
- An answer addressed to a fenced process is refused; an unknown outbox row
  moves to sent on a late acknowledgement (the store allows it).

### Added to the known limits (first revision)

- Creating a thread is two store calls with a compensating delete, not one
  transaction: that needs the store contract to accept the thread inside a
  batch. To be added to the contract with B7.
- The purpose and requested mode of a mode-change line are encoded in its
  outbox row id so they survive a restart; an outbox column would be cleaner.
- A steer requeued after a hub restart does not know its sender and runs at
  the auto ceiling: it can run lower than it might, never higher.
- No test covers a hub restart while a mode change is outstanding (the code
  rebuilds it from the log and the outbox).
- Raising a thread to full access while a run from a sender who may not run
  it is active is refused with `conflict`.
- Agent kinds that cannot switch mode without a restart are not handled.

## Known limits, stated plainly

- The fake runner in the tests is in-memory. Causal order, bounded writes and
  confirmed stops of the REAL runner are B2's evidence; the end-to-end run of
  this manager against the real runner and the fake agent is a later
  candidate (needs B2, B3 and the hub-side runner client).
- `ExpectPolicy` is left at zero: the policy gate (T7) is a later package.
  The caller passed to `Do` is trusted as constructed; building it from the
  connection, and session expiry on an open socket, belong to B7.
- A late acknowledgement moves a row from unknown to sent (implemented in
  the second revision). A row that is undeliverable stays so: the manager
  does not act on a late acknowledgement for it, though the store would
  allow it. No test claims otherwise.
- A thread whose runner log was replaced refuses sends until it is recreated;
  there is no "start a new session from here" yet.
- The reason "the runner refused the line for an earlier process" is covered
  by a test that drives the actor directly: in a full run the process's exit
  settles the row first.
- The `busy` code and the reattach backoff timing have no test of their own.
- `ResumeSeq` is 0 when nothing follows the cursor; the manager then uses the
  running process's start record.
