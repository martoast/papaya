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

### Not done in this slice

Recordings for images, compaction, API retry, subagents, an agent-side
cancel and a crash mid-turn (Phase 0b); pacing of streamed text (thread
manager); tests for internal/agent/wire.go; contract and architecture checks
on a merge candidate (run when Sol accepts and I prepare the merge).

## Next

B6 thread manager against an in-memory store; Phase 0b recordings.
