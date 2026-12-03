# Process-group test synchronization review of `598bc58`

**ACCEPTED.** The test gates on the descendant's signal trap before asking for stop. In the daemon case the leader stays alive until stop starts. Both cases still assert an unconfirmed stop while the descendant is alive. No production code changes in the candidate. Review was by inspection. Thirty race runs passed as reported. [Daemon case](../../../cmd/papaya-runner/runner_test.go#L1852-L1913) · [Fallback case](../../../cmd/papaya-runner/runner_test.go#L1915-L1965)

## SHOULD

- Bound the readiness waits and report which barrier failed, so a failed fixture returns promptly before the suite deadline.
