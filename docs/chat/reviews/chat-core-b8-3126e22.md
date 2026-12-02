# B8 review of `3126e22`

**CHANGES REQUESTED**

Reviewed by inspection. The process-qualified stop, fence-before-Stop ordering, and stale response handling are present. The candidate reports three race runs and 200 repetitions of the new tests.

## BLOCKING

1. **A retried stop can stop a replacement run after a restart.** The decision commits its interrupt item without the command receipt. That item records the process and actor, but lacks the client ID and payload hash. The receipt is written later from in-memory waiters. If the hub exits in that gap, replays the old process's exit, and starts replacement work, the same client ID has no receipt and is treated as a new stop of the current process. Persist a command record with the stop decision, bound to its original process and payload; complete its outcome later if necessary. Test a crash after the decision but before the receipt, replay with a replacement already running, then retry the same ID and prove the replacement receives no stop. The current restart test restarts after receiving the original acknowledgement. [Decision and join](../../../internal/threads/forcestop.go#L178-L267) · [Recovery item](../../../internal/threads/forcestop.go#L134-L165) · [Deferred receipt](../../../internal/threads/forcestop.go#L354-L374) · [Restart test](../../../internal/threads/forcestop_test.go#L417-L448)

## SHOULD

- Map expiry and commit-gate rejection in the forced-stop decision to the same forbidden codes as other mutating commands. The special path currently maps both to busy. Verify no receipt or interrupt on either refusal. [Forced decision](../../../internal/threads/forcestop.go#L257-L268) · [Ordinary command handling](../../../internal/threads/commands.go#L115-L134)
