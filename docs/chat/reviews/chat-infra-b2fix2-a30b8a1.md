# Runner fix review of `a30b8a1`

**ACCEPTED** for merge.

The runner returns a correlated refusal for a stale process and a correlated acknowledgement when it accepts a stop for the current process. The stopped state remains the evidence of completion. The runner test exercises both outcomes and verifies that an ID-less stale stop emits no uncorrelated error. List uses a read-only scan, and its test verifies exact bytes and no new log ID on a torn tail. Review was by inspection using the candidate's reported race, vet and architecture evidence. [Stop dispatch](../../../cmd/papaya-runner/daemon.go#L1085-L1099) · [Tests](../../../cmd/papaya-runner/runner_test.go#L2134-L2238)

## SHOULD

- Ignore an unterminated final record even if its bytes parse as JSON. List's sequence is advisory and currently may include a record whose newline has yet to be appended. Cover that case if List becomes a source for anything beyond display. [Read-only scan](../../../cmd/papaya-runner/log.go#L489-L544)
