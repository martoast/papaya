# Progress — Neon (`chat-infra`)

## Done

### B1 rework (code commit `b308811`, supersedes `7871ce3`)

Addressed every finding in `origin/chat-qa:docs/chat/reviews/chat-infra-7871ce3.md`:
- **BLOCKING 1 (`internal/sshx/exec.go`):** separated `writeMu` (serializing `Write` and `CloseStdin`) from atomic state + `sync.Once` in `Close()`, so `Close()` tears down only the session channel (`sess.Close()`, never the pooled `*ssh.Client`) without blocking on a stalled stdin write or racing `CloseWrite`. Covered by `TestOpenExecStalledWriteCloseDoesNotBlockOrBreakClient`.
- **BLOCKING 2 (`test/harness/sshserver.go`, `internal/sshx/exec_test.go`):** added deterministic `RealExecActive()` and `RealExecExited()` signals on `SSHServer` with process-group `SIGKILL` cleanup on teardown. Covered independently by `TestOpenExecCloseKillsRemoteProcess` and `TestOpenExecTransportLossKillsRemoteProcess`.
- **SHOULD (`internal/sshx/pool.go`, `internal/sshx/pool_test.go`, `internal/sshx/exec_test.go`):** documented serial callback semantics and removal snapshot behavior on `AddOnDeath`; added a sentinel listener completion barrier in `TestPoolAddOnDeathMultipleListeners`; added `TestMixedPTYAndExecSharedConnection`; removed `docs/chat/reviews/neon-teams-reply.md` from the B1 branch diff.

#### Verification evidence (tested on `b308811`, one command at a time behind `/tmp/papaya-chat-build.lock`)

1. **SSH package under `-race`** (includes stalled-write, independent child-exit, sentinel listener, and mixed PTY+exec cases):
   - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 60s ./internal/sshx/...`
   - Result: `ok  github.com/martoast/papaya/internal/sshx  8.687s`
   - Exit status: `0`

2. **Hub replacement-client death test under `-race`** (`internal/hub/death_test.go`):
   - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 60s -v ./internal/hub -run TestClientDeathSparesSessionsOnAReplacement`
   - Result: `PASS` (`ok  github.com/martoast/papaya/internal/hub  1.024s`)
   - Exit status: `0`

3. **Terminal session & reconnect tests under `-race`** (`test/session_test.go:27-96`, `test/reconnect_test.go:17-88,127-160`):
   - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 60s -v ./test -run '^(TestEchoRoundTrip|TestSessionReachesConnectedState|TestPTYCreatedWithRealDimensions|TestResizePropagates|TestReattachReplaysRing|TestProcessSurvivesDisconnect|TestClientDeathClosesAllSessions)$'`
   - Result: `PASS` (all 7 tests passed; `ok  github.com/martoast/papaya/test  3.435s`)
   - Exit status: `0`

4. **Architecture checks** (`test/arch/arch_test.go`):
   - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -timeout 60s -v ./test/arch/...`
   - Result: `PASS` (all 6 arch tests passed; `ok  github.com/martoast/papaya/test/arch  0.156s`)
   - Exit status: `0`

## In progress
- **B4 (`internal/store` SQLite) — store-only candidate on `chat-infra-b4` (code commit `b2a21b2`, based on `origin/chat` `a220692`, supersedes `1c52008`):**
  - Addressed all 3 BLOCKING + 2 SHOULD findings from `origin/chat-qa:docs/chat/reviews/chat-infra-b4-1c52008.md` plus `4d02304` (`OutboxEntry.Reason`) and all prior `c0bd079` items:
    - **BLOCKING 1 (`sqlite.go`, `sqlite_test.go`):** `ExpectPending` requires `status == pending` AND empty `answer_json`/`answered_by` (plus non-empty `Proc` matching `ExpectProc`); request status moves only forward (`pending -> resolved | cancelled | expired | undeliverable`), so a stale `pending` upsert or conflicting final status keeps the stored status and attribution. Covered by `TestRequestForwardOnlyStatusAndStalePendingRejection`.
    - **BLOCKING 2 (`sqlite.go`, `sqlite_test.go`):** outbox rows may only be inserted in `pending` state; any transition to `sent` requires `SentSeq > 0`, otherwise the entire batch rolls back (including receipts and request updates in that batch). Covered by `TestOutboxInsertPendingOnlyAndSentRequiresPositiveSeq`.
    - **BLOCKING 3 (`sqlite.go`, `sqlite_test.go`):** `preflightStorePaths` validates the database path and `-wal`/`-shm` sidecar paths (not a symlink, regular file, owned by euid, no group/other bits, under `0700` dir with non-group/world-writable ancestors up to `$HOME`) BEFORE the first SQLite operation. Covered by `TestPreflightRejectsSymlinkLeavesSentinelUntouchedAndEscapedURI` (pre-existing DB and `-wal` symlinks leave sentinel target untouched).
    - **SHOULD 1 (`sqlite.go`, `sqlite_test.go`):** SQLite DSN built via properly escaped `url.URL` `file:` URI (`sqliteFileURI`); round-trip tested with `#`, `?`, `%`, and spaces in the path.
    - **SHOULD 2 (durability evidence):** `TestWriterSynchronousFullAndUserVersion` verifies the active writer connection runs with `PRAGMA synchronous = 2` (`FULL`); `TestRequestProcExpectProcPolicyAndReopen` and `TestAtomicReceiptInCommitBatchAndReopen` verify persistence across normal close and reopen. Neither test simulates host power loss.
    - **`4d02304` (`sqlite.go`, `sqlite_test.go`):** `OutboxEntry.Reason` is persisted and returned by `ListOutbox` and `PendingOutbox`.
  - Verification evidence (tested on `b2a21b2`, uncached `-count=1`, behind `/tmp/papaya-chat-build.lock`):
    1. **`go vet` + Store `-race` suite (15 suites) + Architecture checks (7 tests):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go vet ./internal/store/... && go test -race -count=1 -timeout 120s -v ./internal/store/... && go test -count=1 -timeout 60s -v ./test/arch/...'`
       - Result: `go vet` clean; `PASS` (`ok  github.com/martoast/papaya/internal/store  10.626s`, all 15 suites); `PASS` (`ok  github.com/martoast/papaya/test/arch  0.248s`, all 7 arch tests)
       - Exit status: `0`
  - **Revision for `origin/chat-qa:docs/chat/reviews/chat-infra-b4-31b4d95.md` (private-storage boundary; store-only):**
    - **BLOCKING, ancestor checks skipped outside the home directory (`sqlite.go`):** the preflight now validates a trusted boundary and every directory from it down to the database directory, comparing path components (`filepath.Rel`), never a string prefix. The boundary is the home directory when the database is inside it; otherwise the deployment names it with the new `SQLiteOptions.TrustedRoot` passed to `OpenSQLiteWithOptions(path, opts)` (`OpenSQLite(path)` is the same call with no options). The boundary must be an absolute, real (non-symlink) directory owned by the effective user or root and not group/world writable (so a root-owned `/var/lib` qualifies and `/tmp` does not, sticky bit or not). Each component below it must be a real directory owned by the effective user and not group/world writable; the database directory must be 0700. Missing components are created 0700 only beneath components that already passed. A path outside the home directory with no trusted root, a path not beneath the supplied root, or a relative root is refused with an error naming the path and `SQLiteOptions.TrustedRoot`. All of this runs before the first SQLite operation; the existing database and `-wal`/`-shm` preflight is unchanged. Ancestors above the boundary are not inspected by design: naming the boundary is the deployment's statement that the path to it is trusted.
    - Tests (`internal/store/sqlite_boundary_test.go`, HOME pointed at a private temp directory, every directory created and chmodded explicitly): `TestPreflightOutsideHomeUntrustedParentRejectedBeforeAnyFile` (0777, 0770 and sticky 0777 parents with a private leaf: rejected, no database/sidecar/journal created, leaf empty; a missing leaf is not created under a writable parent; no trusted root: refused naming the path and option; a sticky world-writable trusted root is refused); `TestPreflightRejectsSymlinkedAncestor` (symlinked intermediate and symlinked database directory); `TestPreflightStringPrefixIsNotContainment` (root `<tmp>/state`, database under `<tmp>/state-evil`; a relative root); `TestTrustedExternalStateDirOpens` (0700 root the test creates: nested and direct database, reopen reads data back; inside HOME with no option; an untrusted directory inside HOME still fails). Existing tests now open through a `t.TempDir()` trusted root (`openTrusted`), since `t.TempDir()` is outside the home directory.
    - Wording: the SHOULD 2 bullet above already states that the reopen and pragma tests verify persistence across normal close and reopen and do not simulate host power loss; no crash claim remains.
    - Verification (three consecutive clean runs, one at a time behind the lock, load checked first):
      - Command: `flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'gofmt -l cmd internal test | head; go build ./... && go vet ./internal/store/... && go test -race -count=1 ./internal/store/... && go test -count=1 ./test/arch/...'`
      - Result of each run: `gofmt -l` empty, build and vet clean; `ok internal/store`, `ok test/arch`; exit status `0`. Last run: `ok internal/store 9.049s`, `ok test/arch 0.183s`, exit `0` (earlier runs: store 8.956s / 10.912s).

## Blocked
- None.
