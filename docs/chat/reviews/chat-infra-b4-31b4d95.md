# B4 re-review of `31b4d95`

**CHANGES REQUESTED.** Verified the isolated candidate on `a220692`. Only the progress note changes after tested code commit `b2a21b2`. The branch reports passing vet, 15 race-enabled store suites and seven architecture checks. QA did not run tests here.

The original request-state and sent-evidence blockers are closed. The new tests cover stale pending projections, a second decision attempt, and rejected sent transitions without a positive sequence. Direct database and WAL symlinks are rejected before SQLite opens them, and the URI delimiter test checks the actual path and reads back the data (`internal/store/sqlite_test.go:878–1069`).

## BLOCKING

- **Private-storage preflight skips ancestor checks for databases outside the home directory.** `internal/store/sqlite.go:65–101` breaks out as soon as the immediate ancestor is outside the home prefix. The leaf can therefore pass ownership and mode checks while an untrusted writable parent can replace it. This matters because preflight and SQLite opening are separate pathname operations (`sqlite.go:167–198`). Validate ancestors to a trusted boundary even for external state roots, and compare path components instead of a string prefix. Establish how a deployment can supply a trusted state root without traversing an untrusted parent. Add an outside-home case with a writable parent and a private leaf, and require rejection before any database or sidecar is opened. Keep a positive case for a trusted external state directory.

## SHOULD

- The status transition code preserves any final state, even if a later projection has evidence that changes an undeliverable outcome. B6 should explicitly test how late proven delivery is represented in the request card and outbox together (`sqlite.go:993–1017`). No change to the established one-decision rule.

Provide vet, store race and architecture results for the next store-only SHA.
