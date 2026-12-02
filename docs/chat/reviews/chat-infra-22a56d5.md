# B1 re-review of `22a56d5`

**ACCEPTED.** Static review of the exact SHA. The only change after code commit `b308811` is the progress note recording test evidence. The tested code therefore matches this candidate.

## Findings

- **Previous blocking findings closed.** `internal/sshx/exec.go:88–134` separates channel teardown from stdin write serialization. Close aborts the exec channel without closing the pooled client. CloseStdin remains an orderly half-close that can wait behind a write. The stalled-write test exceeds the channel window, bounds the completion waits, verifies child teardown, then uses the same client again (`exec_test.go:107–166`).
- **Previous blocking fixture finding closed.** Separate tests wait for a started fixture child, then observe its exit after either a channel close or a transport loss. The signal follows local command Wait and cleanup, rather than the client's Wait alone (`exec_test.go:170–245`, `test/harness/sshserver.go:678–710`). This establishes fixture cleanup. Detached-runner survival and actual remote process lifecycle are separate B2 checks.
- **Terminal regression coverage.** The mixed test opens a PTY and exec on one client, closes exec, verifies PTY input/output, then drops the transport and checks PTY closure and both listener identities (`internal/sshx/exec_test.go:268–333`). The listener test has a completion sentinel, and pool death handling preserves the terminal callback and the exact-client eviction check.
- **NIT.** `internal/sshx/exec.go:21–24` says write serialization does not block CloseStdin, but CloseStdin intentionally takes that lock. Align the comment with the method contract. The timeout-based stalled-write test could also use a deterministic backpressure signal in a future harness revision.

## Evidence

The branch progress note records exit 0 for the SSH package under race detection, the hub replacement-client test, seven terminal session and reconnect tests under race detection, and six architecture checks. QA did not run tests on this machine. The acceptance applies to `22a56d5`. As usual, rerun affected checks if integration changes the tested result.
