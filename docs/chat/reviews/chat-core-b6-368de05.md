# B6 re-review of `368de05`

**CHANGES REQUESTED.** Static review. The progress note reports three passing race runs, 300 focused timing runs, and passing build, vet, agent, hub and seven architecture checks. QA did not run tests here.

The revision separates the saved permission setting from observed process mode, and the new tests cover late and mismatched replies. The stopped-runner tests now read through the synced point before deciding whether to provision. The reservation lock correctly distinguishes work that was already reserved from work still waiting once a fence or cancellation has been installed.

## BLOCKING

- **Both safety paths still call the store before installing the sender fence.** Fatal is recognized in `internal/threads/actor.go:1090–1107`, but `fenceWithOutbox` calls `PendingOutbox` before `a.fence` takes the sender lock (`actor.go:999–1038`). A queued approval can reserve and call Write while that read is blocked, after the violation has been observed. The new test stalls CommitBatch, which happens after the fence is installed (`fence_test.go:441–454,489–526`). The mode deadline has the same gap: it reads `PendingOutbox` before trying to cancel the known mode row (`mode.go:310–339`). Fix both at the existing reservation boundary. Fence the process and capture any existing reservation before the store read. Cancel the timed-out row by its known ID before reading its persisted state. Use the captured reservation to classify uncertainty. Add deterministic tests that stall the first outbox read after Fatal and after the deadline, release the sender while the read is still blocked, and prove zero Write calls for unreserved rows. Cover an outbox read error as well.

## SHOULD

- Keep plan mode out of pilot entry points. `internal/threads/manager.go:206` still accepts it, so the B7/UI pilot gate must explicitly disable it until the approved plan-exit transition is implemented.
- Keep the B2/B6 live-runner gate for process-qualified Stop and causal ordering. Update the progress note's older late-ACK limitation to reflect the newly implemented transition from unknown, while distinguishing other terminal outbox states.

Provide exact-SHA race evidence for the pre-read interleavings and retain the existing timing and architecture checks.
