# Henry: progress

## B5, Claude adapter (first slice)

Reviewed at 449e233: changes requested (reviews/chat-core-449e233.md). This
commit answers the four blocking findings.

| Finding | Change | Test |
|---|---|---|
| 1. A withdrawn or settled request could still be answered | Respond requires the request to be pending; cancel, turn end and process exit clear all three maps; decisions are checked against the request kind; "always allow" is offered and honoured only with a session-scoped suggestion | TestRespondRefusesClosedRequests (3 cases, zero writes), TestRespondRejectsWrongShape |
| 2. A rejected control command could look successful | Every answer to a host control request becomes a ControlOutcome with OK and Error; a refused interrupt clears the interrupting flag; a late duplicate changes nothing; full access needs explicit authorization at launch | TestControlFailuresAreVisible, TestLaunchSpec |
| 3. Command ids diverged after replay; ids not scoped | The id counter is rebuilt from the log's host lines; every item and request id carries the thread; request ids carry the line sequence | TestCommandIDsContinueAfterReplay, TestIDsAreScopedToThread |
| 4. Replay tests did not exercise commands | A capturing writer; at every host line of every recording the session produces the command itself and it is compared with what the real host sent; Apply is asserted never to write; truncated or mis-labelled recordings fail the loader | TestCommandsReproduceRecordings (initialize 8, user 9, interrupt, set_model, set_permission_mode, mcp_set_servers, allow 2, deny 2), TestWriterFailureIsReturned |

Should-fix items done: the inline budget is applied to the whole serialized
line (TestInlineBudget); the retry row is tracked to the end of the turn.

### Evidence

Command, in the Go 1.26 container on the hub box:
`go vet ./internal/agent/... && go test -race -count=1 -v ./internal/agent/claude/`

Result: exit 0. 11 tests, all pass: TestCommandsReproduceRecordings,
TestRespondRefusesClosedRequests, TestRespondRejectsWrongShape,
TestControlFailuresAreVisible, TestCommandIDsContinueAfterReplay,
TestIDsAreScopedToThread, TestLaunchSpec, TestWriterFailureIsReturned,
TestInlineBudget, TestReplayGolden (8 recordings), 
TestReplayDeterministicAndSettled.

Scrub report for recordings and goldens: a case-insensitive search for the
owner's machine, project, tool and account names, home paths, and token
shapes (bearer strings, provider key prefixes) over
internal/agent/claude/testdata finds 0 matches. The one bearer header
in the recordings is the literal placeholder "[redacted]".

## B5, second revision (answers reviews/chat-core-8bb77b4.md)

The four findings share one root: the adapter treated "the hub logged a line"
as "the agent received it". The contract now tells them apart
(12-review-resolutions.md, Part 4, R1) and the adapter follows it.

| Finding | Change | Test |
|---|---|---|
| 1. An old decision could answer a replacement request | Respond takes the **stored** request id and the process instance; a request belongs to the process that asked; every process exit (idle included) closes its requests and clears its state; cancellations carry stored ids | TestOldDecisionCannotAnswerReplacement (same process; replacement process; a decision naming the old process), zero writes asserted |
| 2. Replay conflated intent with delivery | A hub line registers intent only; its effect is applied at the runner's `written` record; an interrupt marks the turn only when the agent confirms one issued during that same, still open turn; a mode or model success that names no value is reported unverified | TestLoggedOnlyResponseIsNotDelivered, TestInterruptOutcomes (5 orders, including result before refusal and logged-only), TestControlOutcomes |
| 3. The id counter only saw logged commands | No counter: every command takes its id from the caller (the outbox row); it is the write id and the correlation id | TestCommandIdentityIsTheCallers (a committed-but-not-logged id, then the next) |
| 4. A malformed question response could become an allow | Answers with deny, cancel or allow are refused; refusing a question sends deny; cancelling a plan is deny with interrupt; all refusals write nothing | TestRespondRejectsWrongShape |

Should-fix: a message whose text alone exceeds the line budget is refused
before any write (TestInlineBudget).

### Evidence

`go vet ./internal/agent/... && go test -race -count=1 -v ./internal/agent/...`
in the Go 1.26 container on the hub box: exit 0. Package agent: 5 tests pass
(command validation, request fit, authority, mode rank, fixtures against the
contract). Package agent/claude: 14 tests pass, all eight recordings
replayed as a runner log with start and written records.

Contract and architecture checks on a merge candidate: run when this SHA is
accepted.

## B5, third revision (answers reviews/chat-core-9bf2006.md and chat-core-853f683.md)

| Finding | Change | Test |
|---|---|---|
| 9bf2006 #1. Agent output could precede the written record | The runner now logs in causal order by contract (12 Part 5, R1: one append lock across the stdin write and its written record). The adapter still converges on a log that breaks it: an agent line that presupposes an undelivered hub line delivers it first, in log order, and leaves a notice; the late written record then finds nothing to do | TestOutOfOrderLogConverges (early result; early question completion; early steer receipt), with final run and request state asserted |
| 9bf2006 #2. Process identity was received but not checked | Agent and hub lines for another process are ignored; written and write_failed must match the intent's process; an exit for another process changes nothing | TestStaleProcessRecordsAreIgnored (7 stale records after a replacement; the live request still answerable) |
| 9bf2006 #3. A repeated live request id could change the action behind a decision | What was asked is stored under the request's own id and never changes; an identical repeat is ignored; a conflicting repeat closes the first as withdrawn and opens a second with its own id | TestDuplicateLiveRequestID (approving the first writes nothing; the second's answer carries the second's action) |
| 853f683 #1. A login counted as enrolment | Caller.MayApprove needs a login, a node id, the person role and an unexpired person session, and no agent identity | TestAuthority (12 denied callers: login only, unknown, worker, admin on worker, mixed-use, no session, expired, no node, no login, agent, agent claiming a person node, unrecognised role) |
| 853f683 #2. The fixture test proved little | One strict decoder, agent.DecodeCommand (unknown fields and trailing data rejected); fixtures are checked by strict decoding into the contract's own types with required fields per frame type; missing or too few fixtures fail; expected commands in fixtures are exact, clientId included | TestDecodeCommand (9 rejected inputs), TestFixturesMatchContract, TestFixtureCheckerRejects (19 negative fixtures, one per decoding boundary) |

### Evidence

`gofmt -l internal/agent; go vet ./internal/agent/... && go test -race -count=1 -v ./internal/agent/...`
in the Go 1.26 container on the hub box: gofmt prints nothing, exit 0.
Package agent: 7 tests pass. Package agent/claude: 17 tests pass.

Still open on this branch, stated plainly: recordings for PDF blocks,
compaction, API retry, subagents and an agent-side cancel; pacing of streamed
text (thread manager); architecture checks on a merge candidate; two new
recordings from Phase 0b (a stdio tool server, an inline image) are made but
not yet added to testdata.

## B5, fourth revision (answers reviews/chat-core-699414a.md)

| Finding | Change | Test |
|---|---|---|
| 1. The fallback could mark an undelivered decision delivered | No inference from uncorrelated output. A hub line counts as delivered only on proof tied to it: a receipt or a result naming the message uuid, or the tool result of the tool a pending request was about. A result does not deliver answers logged during the turn; a result that cannot be placed is left out with a notice | TestOutOfOrderLogInfersNothing (logged-only answer plus terminal result: request cancelled, intent kept, late written record resolves nothing; uncorrelated output opens no turn; an unplaceable result is left out and the turn then runs once), TestOutOfOrderLogConverges kept as the positive cases |
| 2. Process validation failed open | Agent and hub lines with no process are ignored; a runner record must name its process and agree with its envelope; a start while an earlier process still holds state settles that process as an exit first | TestProcessIdentityFailsClosed (8 ignored records; a start without a recorded exit settles the old turn and request, which can then not be answered) |
| 3. A written answer could resolve the wrong stored request | Delivery is bound to the stored request the write id names, never looked up by the agent's id; a conflicting repeat of a live id retires every open request of that process before the new one is accepted | TestEnqueuedAnswerCrossingARepeat (live and replayed), TestDuplicateLiveRequestID |

### Evidence

`gofmt -l internal/agent; go vet ./internal/agent/... && go test -race -count=1 -v ./internal/agent/...`
in the Go 1.26 container on the hub box: gofmt prints nothing, exit 0.
Package agent: 7 tests pass. Package agent/claude: 20 tests pass.

Needs integration evidence, not available from this package alone: causal
ordering shown by the real runner (Neon's B2), live construction of the
caller and session expiry on an open socket (B6/B7), architecture checks on
a merge candidate.

## B5, fifth revision (answers reviews/chat-core-f38cb97.md)

| Finding | Change | Test |
|---|---|---|
| Retiring a card did not retire a queued approval at the agent boundary | A different request under a request id that is still open now retires the process in the adapter: every open request of it is closed, the conflicting request is NOT accepted, an error item is shown, and a `Fatal` update (new in the contract, `agent.FatalOutcome{Proc, Reason}`) tells the thread manager to cancel undelivered answers and stop the process. `Respond` returns `ErrProcessRetired` for every request of that process from then on, and later requests of it are ignored. Only a new process clears it | TestConflictingLiveRequestIDRetiresTheProcess (fatal signal; all open requests closed, including an unrelated one; zero writes for allow and deny on both; the crossing answer resolves nothing when written; a later request is not accepted; a new process works), TestViolationReplaysTheSame |
| (should) where process identity comes from | Documented at the check: the typed runner event carries the identity; the envelope must agree when set | TestProcessIdentityFailsClosed (unchanged) |

Gate stated for live wiring, as the review asks: the thread manager and
runner must prove end to end that an answer still queued when the violation
is observed is never dispatched. That test belongs to B6 with B2 and is not
claimed here.

### Evidence

`gofmt -l internal/agent; go vet ./internal/agent/... && go test -race -count=1 -v ./internal/agent/...`
in the Go 1.26 container on the hub box: gofmt prints nothing, exit 0.
Package agent: 7 tests pass. Package agent/claude: 21 tests pass.

### Not done in the first slice

Recordings for images, compaction, API retry, subagents, an agent-side
cancel and a crash mid-turn (Phase 0b); pacing of streamed text (thread
manager); tests for internal/agent/wire.go; contract and architecture checks
on a merge candidate (run when Sol accepts and I prepare the merge).

## Next

B6 thread manager against an in-memory store; Phase 0b recordings.

## B5 merge candidate (adapter only)

Branch `chat-core-b5`: the integration branch `chat` (with B1 merged) plus
exactly `internal/agent/**` as accepted at e8275f6. The in-memory store is
not in it; it goes with B6 as a separate candidate.

One change against e8275f6, found by the repository's own architecture test
on this candidate: `mustJSON` in the adapter panicked on an encoding error,
and `TestArchNoPanicsInProduction` forbids panics. It now returns a JSON
object naming the error instead (the values it encodes are this package's own
structs, so the path cannot be reached; nothing else changed).

### Evidence on the candidate

In the Go 1.26 container on the hub box, exit 0, gofmt clean:
`go build ./... && go vet ./internal/...`
`go test -race -count=1 ./test/arch/...`: 6 architecture checks pass
(single socket writer, no multipart form parsing, no net.Listen, no insecure
host key callback, no panics in production, secrets never logged).
`go test -race -count=1 ./internal/agent/... ./internal/sshx/... ./internal/hub/...`:
agent 7 tests, agent/claude 21 tests, sshx and hub pass.
