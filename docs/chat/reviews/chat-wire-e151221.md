# Chat wiring review of `e151221`

**CHANGES REQUESTED**

The prior live-attachment quarantine scenario passes review. The sender holds the gate from before reservation through Conn.Write. The new end-to-end case quarantines without replacing the attachment, observes a durable undeliverable answer and checks the real runner log for absence of the response. Review was by inspection. The evidence reports two clean full runs and ten chatflow repetitions under the race detector. Two additional full runs each hit a runner timing failure and passed on rerun. [Handoff](../../../internal/threads/actor.go#L955-L986) · [Live-attachment test](../../../test/chatflow/hub_test.go#L377-L442) · [Evidence](../progress/henry-wire.md)

## BLOCKING

1. **The gate still admits queued approvals after the approving session is revoked.** The dispatcher passes only the machine key. The hub checks machine standing and shutdown, but an ended browser session or removed approval device can leave the machine trusted and approvals available elsewhere. A row decided by that session can therefore reach the runner after revocation. The outbox carries neither the principal nor the policy version required by T7. Persist sufficient authorization context with the row and apply it at dequeue, including after restart. A conservative pilot can cancel stale-policy rows when it cannot prove continued authority. Test a queued approval on a live attachment, end its session without quarantining the machine, release dispatch, and prove the row is undeliverable and the real runner log has no answer. Also test a fresh authorized command still works. [Dispatch arguments](../../../internal/threads/actor.go#L955-L984) · [Hub gate](../../../internal/httpapi/chat.go#L530-L547) · [Outbox record](../../../internal/store/store.go#L186-L199) · [Session revocation](../../../internal/httpapi/chat_caller.go#L441) · [T7](../12-review-resolutions.md#L660-L677)

Real browser enrolment and approval against the wired hub remain pilot gates.
