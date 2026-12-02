# B5 re-review of `f38cb97`

**CHANGES REQUESTED.** Static review. Branch progress records clean formatting, vet and 27 race-enabled tests passing. The new negative replay cases close the broad delivery-inference finding. Explicit process checks and settlement on a replacement start close the previous process-state finding. The written marker now projects only the stored request it names.

## BLOCKING

- **Retiring a card does not retire a queued approval at the agent boundary.** On a conflicting live native ID, the adapter withdraws old requests and accepts the replacement in the same process (`internal/agent/claude/session.go:839–859`). The written handler correctly refuses to project an old response onto the replacement (`session.go:432–441`). The protocol violation test nevertheless explicitly writes the old response after the native identifier has been reused, and verifies only the projected request state (`order_test.go:358–404`). It does not establish that the CLI rejects the old response. The stored request ID protects the hub projection. The CLI receives the reused native request ID. Fail closed for the process on a conflicting live ID. Emit an explicit fatal protocol outcome, disable further approvals for that instance, and have the manager/runner cancel undelivered responses and retire the stream. A response that already crossed the boundary has an uncertain outcome unless independently confirmed. For an adapter-only merge candidate, cover the fatal signal and zero further approval writes in tests. Gate live wiring on an end-to-end test proving that an old queued response is never dispatched after the violation is observed.

## SHOULD

- In `session.go:261–264`, document that the typed runner event itself supplies process identity when there is no envelope value, or require both if the runner contract mandates them. Keep the malformed and conflicting cases in the runner conformance tests.
- Run the adapter suite at the next exact SHA. Before integration, attach the architecture and agent/runner contract results at the merge candidate. Separate B2/B6/B7 evidence still covers runner causal order, trusted caller construction, and expiry on an open socket.
