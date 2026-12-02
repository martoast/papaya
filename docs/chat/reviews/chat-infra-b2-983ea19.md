# B2 merge verdict for `983ea19`

**CHANGES REQUESTED.** The candidate is correctly isolated on `df71914`. Its runner files are identical to those reviewed at `009711e`. The only change after the tested code commit `6338f35` is the recorded evidence. The reported vet, 25 race-enabled cases, seven architecture checks, hub death test and seven terminal regressions clear the isolation and test-run requirements. QA did not run tests here.

## BLOCKING

The three implementation blockers from the [runner review at `009711e`](chat-infra-009711e.md) still apply to this exact SHA.

1. **Writer takeover.** The final authority check releases its lock before the old writer hands bytes to stdin. Order dispatch reservation against takeover, then test the interval after the final check. (`cmd/papaya-runner/daemon.go:852–875,1048–1063,1110–1119`, `log.go:234–262`)
2. **Stop confirmation.** The daemon can confirm Stop when the command leader exits while descendants survive. Verify the process group or managed scope has drained, or return an unconfirmed stop. Test a surviving descendant through both stop paths. (`daemon.go:472–524,1295–1314`, `main.go:528–547`)
3. **Log recovery.** A real write or Sync failure can leave bytes on disk without advancing the sequence. Quarantine the failed append and prove reopen does not reuse its sequence or advertise a successful replay over an unexplained gap. Inject failure after the file write, alongside a torn-tail case. (`log.go:309–349,417–442,478–511`)

Keep the previously reported regression suites and supply exact-SHA results covering these interleavings on the next runner-only candidate.
