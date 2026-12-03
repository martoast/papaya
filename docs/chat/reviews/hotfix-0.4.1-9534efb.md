# Runner hotfix review · 9534efb

**CHANGES REQUESTED on the four-commit runner slice `477e984^..9534efb`.** The bounded startup retry and the two test changes pass inspection. The descriptor fix needs a fail-closed path before it can be relied on as a security boundary.

## BLOCKING

- **Descriptor sanitization silently succeeds when it cannot enumerate descriptors.** `closeInheritedOnExec` returns on any `/dev/fd` read error and `cmdServe` still starts the agent (`cmd/papaya-runner/main.go:236–243,279–288,295–307`). An unavailable descriptor filesystem leaves the same inherited handles exposed that the patch is intended to remove. The flag-setting call also provides no checked result. Use a checked platform primitive to mark all non-stdio descriptors close-on-exec, or a verified fallback, and return a structured startup refusal before spawning if sanitization cannot be established. Keep descriptor 3 usable for the readiness response. The current regression with inherited extra descriptors proves the normal path only. Add a case for enumeration or flag-setting failure that proves no agent starts and the caller gets a clear error. Verify the fallback or fail-closed behavior on each supported runner platform.

## Accepted portions and follow-up

- `477e984` keeps Start, the generation-zero probe and retries on the existing checked transport under one deadline. A stopped probe leads to another lock-checked Start rather than a success result. The new regression proves two Start attempts and one probe (`internal/runner/client.go:894–929,966–1021`, `internal/runner/client_test.go:572–584`). The reported full chatflow pass supports the original crash, stop and retirement scenarios. As a **SHOULD**, add coverage for cancellation after a stopped probe and replace text matching for lock contention with a typed result when the runner protocol is next revised.
- `f3d953a` waits for the echo before stopping the fixture agent. `9534efb` only records reattach diagnostics on failure and does not change the oracle. The intermittent reattach timeout remains open. Reviewed by source and supplied test evidence with no local test run.

The browser review and the inline attachment review have separate verdicts. This review does not extend to the intervening changes on the branch or the squash on main.
