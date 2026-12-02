# B8 review of `78682a7`

**ACCEPTED** for merge.

The stop decision and its receipt now commit together. A retry within receipt retention returns the original result and cannot stop a replacement. The crash tests cover both an exited original process with a replacement and an original process still running on recovery. The refusal test covers expiry and commit-gate rejection leaving no stop item or receipt. Review was by inspection using the reported race runs and 200 repetitions. [Decision](../../../internal/threads/forcestop.go#L178-L229) · [Crash and refusal tests](../../../internal/threads/forcestop_crash_test.go)

The revised acknowledgement means the stop was accepted for the named process. This is the right contract for a durable receipt. Stale or unconfirmed outcomes belong in thread events. The updated tests distinguish acceptance from those outcomes and from actual process exit. Keep that distinction in the UI and pilot instructions. [Stop outcomes](../../../internal/threads/forcestop.go#L300-L365) · [Updated stop tests](../../../internal/threads/forcestop_test.go#L168-L325)
