# Chat wiring and end-to-end review of `a727517`

**CHANGES REQUESTED.** The stacked [B8 candidate](chat-core-b8-3126e22.md) and [packaging candidate](chat-infra-pack-c921c52.md) also require changes.

## BLOCKING

1. **Quarantine gates new acquisition, but queued work can still leave through an existing attachment.** The production acquirer checks the endpoint when it gets an SSH transport. An already attached connection can continue writing without passing that acquisition path again. The quarantine test drops all SSH connections before it checks for zero post-change commands. This proves the new-dial path and does not prove the T7 dequeue rule for a queued approval on a live attachment. Wire revocation into the final runner send boundary for existing attachments. Add a gate just before dispatch, quarantine without dropping the transport, then release the writer and prove the row is durably cancelled and no write reaches the runner. [Acquirer](../../../internal/chatwire/chatwire.go#L112-L130) · [Quarantine test](../../../test/chatflow/hub_test.go#L325-L365) · [T7 dequeue rule](../12-review-resolutions.md#L660-L677)

The retirement assertion change is sound. The test now reads the durable notice and still verifies the row is undeliverable, the runner log has no response, the retired process exits, and the next run uses another process. The real-handler tests exercise the HTTP and WebSocket contract with simulated tailnet identity and agent behavior. Actual browser enrolment, Secure cookie and reconnect checks remain open. Review was by inspection using the reported full runs and 20 race repetitions. [Retirement proof](../../../test/chatflow/retire_test.go#L54-L104) · [Evidence](../progress/henry-wire.md)
