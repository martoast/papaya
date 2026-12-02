# Runner test synchronization review of `d0b6758`

**ACCEPTED** for merge.

The transport test waits for the large write to begin before cancelling it and still distinguishes cancellation before and after handoff. The acknowledgement tests use server receipt and a separate write to order cancellation after handoff, and retain the same-ID checks. The runner test waits for the shell's ready line after installing its signal trap. The test-only candidate reports 30 race runs per package, clean vet and seven architecture checks. Review was by inspection. [Transport tests](../../../internal/runner/client_test.go#L1079-L1118) · [Reply tests](../../../internal/runner/client_test.go#L1283-L1449) · [Signal readiness](../../../cmd/papaya-runner/runner_test.go#L1358-L1377)

## SHOULD

- The saturated-reader test waits for server sends and receipt of a write. Those signals alone do not prove the client's frame queue is full, since SSH can buffer the frames. Use a client-side barrier at the queue boundary so the test guarantees Close exercises the blocked-reader path. [Saturation test](../../../internal/runner/client_test.go#L1123-L1197)
