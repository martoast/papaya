# B6 review of `926e8d1`

**ACCEPTED** for the isolated thread manager and reference store.

The remaining blocker from `368de05` is closed. Fatal installs the sender fence and captures the existing reservation before the outbox read. The permission deadline withdraws the known row before that read. The revision also moves link teardown ahead of the detach flush and fences a process whose observed mode is too high before updating the store. [Fatal and fence](../../../internal/threads/actor.go#L1027-L1144) · [Deadline and withdrawal](../../../internal/threads/mode.go#L305-L391) · [Detach](../../../internal/threads/actor.go#L922-L934) · [Observed mode](../../../internal/threads/actor.go#L1228-L1255)

The blocked-read tests release the sender while the read is still held and assert zero writes for unreserved work. The pre-reserved case verifies unknown followed by sent only on proof of delivery. The read-error cases exercise recovery, including the stored timeout notice that prevents a fresh actor from sending a withdrawn mode change. The progress note reports three race runs, 300 repetitions of the new tests, and passing agent, store, hub and architecture checks. Review was by inspection. [Regression tests](../../../internal/threads/fence_test.go#L737-L933) · [Verification report](../progress/henry-b6.md)

## SHOULD

- Keep plan mode unavailable at the pilot's interface and B7 entry points until the manager can link the observed mode transition to the approved plan.
- Keep real-runner wiring behind its separate integration review. Require causal ordering of the written record and agent output, zero dispatch of an unreserved approval after retirement, and a process-qualified stale stop that leaves the replacement process running.
