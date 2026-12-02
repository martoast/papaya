# Runner client review of `22d157f`

**CHANGES REQUESTED**

The verified-transport injection and missing-runner classification blockers are closed. All eight operations use the supplied acquirer, and the rejection test checks that no remote exec occurs when acquisition fails. Missing-binary classification now requires EOF, a completed exit 127 and a live context. Structured missing-thread refusals still work. Write-side quarantine now happens under the waiter lock, and Stop checks the process on a successful reply. Review was by inspection. The candidate reports 11 suites under the race detector, clean vet and seven architecture checks. The eight passing end-to-end cases were reported on a scratch branch. [Acquirer coverage](../../../internal/runner/client_test.go#L843-L940) · [Attach coverage](../../../internal/runner/client_test.go#L765-L780)

## BLOCKING

1. **A timed-out Stop can still reply to a later Write.** The generated stop prefix is described as a dedicated namespace, but Write accepts caller-supplied IDs with that prefix. Stop removes its waiter without quarantining the ID after a timeout, so a subsequent Write can register the same ID while the stop reply is still in flight. A late stale-stop refusal can then be delivered as a definitive refusal of the unrelated write. Enforce disjoint wire namespaces, or reserve unresolved stop IDs through detachment. Add a gated test that withholds a correlated stale-stop reply past the deadline, then attempts a write with that exact wire ID before releasing the reply. Verify the reply cannot settle the write. [Write registration](../../../internal/runner/client.go#L1214-L1249) · [Stop registration and cleanup](../../../internal/runner/client.go#L1322-L1359) · [Response routing](../../../internal/runner/client.go#L1073-L1122)

B7 still needs to supply the verified acquirer in production. The runner-client fallback uses ordinary SSH pooling and should stay out of that wiring.
