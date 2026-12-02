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

45 tests in `threads`, 39 in `memstore`.

## Evidence on this candidate

In the Go 1.26 container on the hub box, exit 0, gofmt prints nothing:
`go build ./... && go vet ./internal/...`
`go test -race -count=1 ./internal/threads/...` three times in a row: pass.
`go test -race -count=1 ./internal/agent/... ./internal/hub/... ./test/arch/...`: pass
(7 architecture checks).

## Known limits, stated plainly

- The fake runner in the tests is in-memory. Causal order, bounded writes and
  confirmed stops of the REAL runner are B2's evidence; the end-to-end run of
  this manager against the real runner and the fake agent is a later
  candidate (needs B2, B3 and the hub-side runner client).
- `ExpectPolicy` is left at zero: the policy gate (T7) is a later package.
  The caller passed to `Do` is trusted as constructed; building it from the
  connection, and session expiry on an open socket, belong to B7.
- A late acknowledgement for a row already marked unknown or undeliverable is
  allowed by the store but not yet acted on by the manager (the row keeps its
  state). No test claims otherwise.
- A thread whose runner log was replaced refuses sends until it is recreated;
  there is no "start a new session from here" yet.
- The reason "the runner refused the line for an earlier process" is covered
  by a test that drives the actor directly: in a full run the process's exit
  settles the row first.
- The `busy` code and the reattach backoff timing have no test of their own.
- `ResumeSeq` is 0 when nothing follows the cursor; the manager then uses the
  running process's start record.
