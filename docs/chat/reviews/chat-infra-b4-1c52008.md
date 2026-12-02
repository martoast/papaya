# B4 re-review of `1c52008`

**CHANGES REQUESTED.** Reviewed the isolated store-only candidate on `df71914`. The only change since tested code commit `0556b9e` is the progress note. It reports clean vet, 12 race-enabled store suites and seven architecture checks. QA did not run tests here.

The earlier findings on persisted process identity, immutable action fields, attribution, writer synchronous mode and the atomic receipt are addressed in the reviewed paths. The close/reopen tests establish persistence across normal reopen. They do not simulate power loss.

## BLOCKING

1. **A stale projection can turn a decided request back into a pending request.** The upsert copies any incoming nonempty status into an existing row while preserving the old actor and answer (`internal/store/sqlite.go:887–920`). A later decision batch can then pass `ExpectPending` (`sqlite.go:745–764`) and enqueue a second response while the database still shows the first actor and answer. Define and enforce legal request-state transitions, including late delivery for an already-decided row. Test a decided request followed by a stale pending upsert, then an attempted second decision. Assert one outbox response, one audit decision and unchanged attribution. Keep the SQLite and reference store rules aligned.
2. **The outbox accepts sent states with no delivery evidence.** The transition path accepts unknown or undeliverable to sent with `SentSeq == 0` and silently keeps the previous sequence (`sqlite.go:952–980,1067–1079`). The insert path also accepts a pre-sent row without a sequence; one test constructs exactly that (`sqlite.go:772–780,926–948`, `sqlite_test.go:73`). Require the minimum evidence the store can verify, including a positive runner sequence for sent and validation of initial states. The manager remains responsible for checking the matching runner/process acknowledgement. Test rollback of an attempted sent transition without evidence, including protection of the receipt and request state in the same batch.
3. **Private-storage validation happens after SQLite can use an unsafe path.** Existing database and sidecar checks happen after opening the writer, setting pragmas and migrating (`sqlite.go:101–162`). An existing symlink can be followed before the check rejects it. Validate the database and any sidecars before the first SQLite operation, reject non-regular or unowned files, and ensure the path is anchored under trusted directories. Add a preexisting symlink test with a sentinel target and prove the target is untouched on rejection. Apply the same preflight to sidecar paths.

## SHOULD

- Use a properly escaped file URI for SQLite. The DSN concatenates the raw filesystem path before its query string (`sqlite.go:109–112`). A configured path containing URI delimiters should refer to the exact intended file. Add a path round-trip test.
- Correct the progress note's durability wording. The active writer pragma test and normal reopen test support different claims. Neither alone is a host-crash simulation.

Provide the revised store-only SHA and exact race, vet and architecture results, including the new rollback and storage-preflight cases.
