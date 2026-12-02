# B2 re-review of `4353d02`

**CHANGES REQUESTED.** Verified the isolated candidate on `a220692`. Only the progress note changes after tested code commit `29a0afe`. Reported vet, 23 suites and 33 race-enabled cases, seven architecture checks, hub death and seven terminal regressions passed. QA did not run tests here.

The dispatch reservation and takeover now share a boundary, and the new test covers the previously missing interval after reservation. Log quarantine prevents sequence reuse after a physical append failure, and the torn-tail test checks reopen and gap rejection (`cmd/papaya-runner/runner_test.go:1728–1837,1923–2001`). The descendant coverage addresses the previous leader-only confirmation case under normal group identity.

## BLOCKING

- **Fallback Stop can signal an unrelated process group after PID reuse or reboot.** The fallback sends a signal when either the recorded identity matches **or any group exists at the stored numeric PID** (`cmd/papaya-runner/main.go:519–547`). The second condition bypasses boot and start-time checks. Checking group existence does not establish ownership by the old runner. Retain a trusted group/scope identity across leader exit, or refuse to signal an unverifiable group and return unconfirmed. Handle a verified reboot separately. Test metadata with a mismatched boot ID and with a reused leader ID, asserting zero signals to the unrelated group. Preserve the positive test where the original group's surviving descendant is verifiably owned.
- **A process group can be reported empty after an inconclusive scan.** After the kernel indicates the group exists, `pgidAlive` skips unreadable or malformed process records and reports false if it finds no visible live member (`cmd/papaya-runner/meta.go:214–260`). A restricted process view cannot establish that only zombies remain. Treat incomplete evidence as unconfirmed or use a kernel-managed scope that reports drain authoritatively. Test denied or incomplete process inspection and require no positive confirmation.

## SHOULD

- B7 should verify that process-qualified fatal Stop uses the expected-process path throughout any retry/fallback, and that a resume watermark from the wrong log identity forces resynchronization.

Provide exact-SHA runner race, vet, architecture and terminal regression results on the runner-only revision, with the negative stop cases.
