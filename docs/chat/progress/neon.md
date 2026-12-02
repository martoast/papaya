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
- **B4 (`internal/store` SQLite) — store-only candidate on `chat-infra-b4` (code commit `0556b9e`, based on `origin/chat` `df71914`, supersedes `c0bd079`):**
  - Addressed all 4 BLOCKING and 4 SHOULD findings from `origin/chat-qa:docs/chat/reviews/chat-infra-c0bd079.md` plus `873988b`/`df71914` contract updates:
    - **BLOCKING 1 (`sqlite.go`, `sqlite_test.go`):** persisted `agent.Request.Proc` and returned it from `GetRequest`, `ListPendingRequests`, and `Snapshot` across close/reopen; enforced `Batch.ExpectProc` (empty-proc requests can never be answered) and `Batch.ExpectPolicy` inside `CommitBatch`. Covered by `TestRequestProcExpectProcPolicyAndReopen` and `TestExpectPendingRace`.
    - **BLOCKING 2 (`sqlite.go`, `sqlite_test.go`):** enforced request immutability (`Kind`, `NativeID`, `Proc`, `ThreadID`, `RunID`, `ItemID`, `Payload`, `CreatedAt` differing → `ErrConflict` with rollback) and kept `Answer`/`AnsweredBy` once set across later projection updates. Covered by `TestRequestImmutabilityAndKeptAttribution`.
    - **BLOCKING 3 (`sqlite.go`, `sqlite_internal_test.go`, `sqlite_test.go`):** set and verified `PRAGMA synchronous=FULL` (`2`) on the active writer connection (`TestWriterSynchronousFullAndUserVersion`) plus close/reopen durability test for committed decisions (`TestRequestProcExpectProcPolicyAndReopen`), proving commits survive both hub process crashes and host power loss before outbox dispatch.
    - **BLOCKING 4 (`sqlite.go`, `sqlite_test.go`):** implemented atomic `Batch.Receipt` inside `CommitBatch` plus `GetReceipt` (keeping `PutReceipt` for refused commands). Covered by `TestAtomicReceiptInCommitBatchAndReopen` (same-ID retry, different-payload conflict, close/reopen).
    - **Outbox forward-only state machine & `ThreadPatch` (`873988b`, `df71914`):** removed `MarkOutbox*`, added `ListOutbox` and transactional `Batch.OutboxStates` enforcing forward-only transitions (`pending -> sent|undeliverable|unknown`, `unknown -> sent`, `undeliverable -> sent` late proven ACK; `sent` final; unknown ID → `ErrNotFound`). Added `threads.attach_gen` (monotonically raised) and `threads.runner_log_id` plus `Phase`, `Offline`, `PendingKind`, `LastLine` in `ThreadPatch`. Covered by `TestOutboxForwardOnlyTransitionsAndThreadPatch`.
    - **SHOULD 1 & 2 (`sqlite.go`, `sqlite_test.go`):** baseline v1 schema initialized in one transaction via `PRAGMA user_version = 1` with incompatible future version rejection; explicit 0700 private-directory precondition on existing/new dirs and 0600 hardening on DB + WAL/SHM sidecar files. Covered by `TestPrivateStoragePreconditionAndSchemaVersion`.
    - **SHOULD 3 (`sqlite.go`):** documented that `ClaimMachineAccount` keys on `(canonicalMachineID, effectiveOSIdentity)`.
  - Verification evidence (tested on `0556b9e`, behind `/tmp/papaya-chat-build.lock`):
    1. **`go vet` + Store `-race` suite (12 suites) + Architecture checks (7 tests):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go vet ./internal/store/... && go test -race -timeout 120s -v ./internal/store/... && go test -timeout 60s -v ./test/arch/...'`
       - Result: `go vet` clean; `PASS` (`ok  github.com/martoast/papaya/internal/store  8.552s`, all 12 suites); `PASS` (`ok  github.com/martoast/papaya/test/arch  0.244s`, all 7 arch tests)
       - Exit status: `0`

## Blocked
- None.
