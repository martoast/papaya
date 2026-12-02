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
- **B2 (`cmd/papaya-runner`) — runner-only candidate on `chat-infra-b2` (code commit `29a0afe`, based on `origin/chat` `a220692`, supersedes `983ea19`):**
  - Addressed all 3 BLOCKING + 2 SHOULD findings from `origin/chat-qa:docs/chat/reviews/chat-infra-009711e.md` plus `4d02304` (`stop.Proc`, `hello.ResumeSeq`) and all prior `f3a2704` items:
    - **BLOCKING 1 (`daemon.go`, `log.go`, `runner_test.go`):** `reserveDispatch` + `dispatchCond` linearizes writer takeover against reserved stdin dispatch under `d.mu` (Stop remains able to interrupt a stalled write); `setIdleOKFrom` and `requestStopFrom` enforce writer authority inside the same `d.mu` critical section as state mutation. Covered by `TestTakeoverLinearizedWithReservedStdinDispatch` (controlled pause after reservation, verified against actual stdin bytes).
    - **BLOCKING 2 (`meta.go`, `daemon.go`, `main.go`, `runner_test.go`):** `pgidAlive` verifies the entire agent process group has drained (no non-zombie descendants in `-pgid`) before confirming `StateStopped` on both the daemon path and the socket-fallback path; otherwise reports unconfirmed. Covered by `TestStopWaitsForProcessGroupDescendantsDaemonAndFallback` (2 subtests).
    - **BLOCKING 3 (`log.go`, `daemon.go`, `runner_test.go`):** failed physical write or `Sync` quarantines `EventLog` (closing `curFile`, refusing all subsequent appends so sequences are never reused); restart (`OpenEventLog`) validates strict contiguous sequences, cleanly truncates a torn tail at EOF of the last segment while preserving earlier logged-only unknown delivery state, and rejects mid-file corruption or sequence gaps; `ReplayUpTo` rejects gaps rather than advertising `synced`. Covered by `TestLogQuarantineAfterPhysicalWriteAndTornTailRecovery` (2 subtests).
    - **SHOULD 1 (`daemon.go`, `runner_test.go`):** single valid lines larger than `maxSubBytes` (up to `MaxLineBytes`) are admitted without self-evicting a healthy reader during the paired hub/written/agent burst, while stalled readers still disconnect promptly. Covered by `TestOversizeSingleLineAboveQueueBudgetDelivered`.
    - **SHOULD 2 (`daemon.go`):** `forwardMCPCall` guards writer lookup and `mcpPending` waiter registration together under `d.mu -> d.mcpMu` so writer takeover cannot race past an unregistered waiter.
    - **`4d02304` (`log.go`, `daemon.go`, `main.go`):** `stop` frame carries `Proc` (non-empty mismatch returns `ErrStaleProcess`; empty `Proc` is unconditional force stop); `hello` carries `ResumeSeq` (`EventLog.ResumeSeqFor`).
  - Verification evidence (tested on `29a0afe`, uncached `-count=1`, behind `/tmp/papaya-chat-build.lock`):
    1. **`go vet` + Runner `-race` (23 suites / 33 cases) + Architecture (7 tests) + Terminal regression (`internal/hub` + `test`):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go vet ./cmd/papaya-runner/... && go test -race -count=1 -timeout 60s -v ./cmd/papaya-runner/... && go test -count=1 -timeout 60s -v ./test/arch/... && go test -race -count=1 -timeout 60s -v ./internal/hub -run TestClientDeathSparesSessionsOnAReplacement && go test -race -count=1 -timeout 60s -v ./test -run "^(TestEchoRoundTrip|TestSessionReachesConnectedState|TestPTYCreatedWithRealDimensions|TestResizePropagates|TestReattachReplaysRing|TestProcessSurvivesDisconnect|TestClientDeathClosesAllSessions)$"'`
       - Results:
         - `go vet ./cmd/papaya-runner/...`: clean
         - `cmd/papaya-runner`: `PASS` (23 suites / 33 cases, `ok 4.838s`)
         - `test/arch`: `PASS` (all 7 arch tests, `ok 0.250s`)
         - `internal/hub`: `PASS` (`TestClientDeathSparesSessionsOnAReplacement`, `ok 1.026s`)
         - `test`: `PASS` (all 7 terminal session/reconnect tests, `ok 3.473s`)
       - Exit status: `0`
  - **Revision for `origin/chat-qa:docs/chat/reviews/chat-infra-b2-4353d02.md` (fallback stop ownership and inconclusive scans; runner-only):**
    - **BLOCKING 1, fallback could signal an unrelated group (`pgroup.go`, `main.go`, `meta.go`, `daemon.go`):** the runner now gives the agent a per-launch random `PAPAYA_RUN_TOKEN` (inherited by every descendant) and records it as `Meta.RunToken` in `meta.json` (mode 0600, enforced with an explicit chmod). The `stop` fallback signals only on `verifyAgentGroup` = owned: recorded boot id equals the current one, the scan is complete, and every live member of the group has the recorded group id, a start time (stat field 22) no earlier than the recorded leader start, and the exact token entry in `/proc/<pid>/environ`. A boot id mismatch is the verified-reboot case: no signal, reported `stopped`. A group that exists but cannot be proven ours (no token, older member, no boot id, no token recorded, no `/proc` as on darwin) returns `stop unconfirmed` with zero signals. The old `processMatches(...) || pgidAlive(...)` condition is gone. Residual window, documented in code: between verification and `kill(-pgid)` the group would have to drain and its id be reallocated, which needs a full pid wraparound.
    - **BLOCKING 2, empty after an inconclusive scan (`pgroup.go`):** `scanGroup` returns alive, empty or unknown. When `kill(-pgid, 0)` succeeds or returns EPERM and any record could not be read or parsed (other than a record that vanished, which is an exit), the result is unknown; `stop` returns unconfirmed and never writes a `stopped` frame. The process table (`probeGroup`, `listPIDs`, `readStat`, `readEnviron`, `bootID`) is injectable through `procFS`. `pgidAlive` (used by the daemon drain) now counts unknown as alive, so the daemon path cannot confirm on incomplete evidence either.
    - Tests (`cmd/papaya-runner/pgroup_test.go`): `TestStopFallbackEarlierBootSendsNoSignal` (mismatched boot id, live unrelated group at the id: zero signals, `stopped`, group untouched); `TestStopFallbackReusedLeaderPIDSendsNoSignal` (unrelated group without the token at the stored id, recorded start earlier or equal: zero signals, unconfirmed); `TestStopFallbackInconclusiveScanIsUnconfirmed` (denied record, denied record with EPERM probe, malformed record, no process table: unconfirmed, no `stopped` frame, zero signals); `TestStopFallbackVerifiedGroupIsSignalledOnce`; `TestScanAndVerifyGroupOutcomes`; `TestDaemonPassesRunTokenToAgentAndMeta`. Existing positive case `TestStopWaitsForProcessGroupDescendantsDaemonAndFallback/socket_fallback_refuses_stopped_while_descendant_alive` now records the real leader start time and token and still stops the surviving descendant with `--force`; `stop_timeout_disconnected_socket_and_failed_signal` carries the token. `gofmt -w` also normalised alignment in `fetch_linux.go` and `runner_test.go`.
    - Verification (three consecutive clean runs, one at a time behind the lock, load checked first):
      - Command: `flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'gofmt -l cmd internal test | head; go build ./... && go vet ./cmd/papaya-runner/... && go test -race -count=1 ./cmd/papaya-runner/... && go test -count=1 ./test/arch/... && go test -race -count=1 ./internal/hub/... ./internal/sshx/...'`
      - Result of each run: `gofmt -l` empty, build and vet clean; `ok cmd/papaya-runner`, `ok test/arch`, `ok internal/hub`, `ok internal/sshx`; exit status `0`. Last run: `ok cmd/papaya-runner 4.815s`, `ok test/arch 0.229s`, `ok internal/hub 1.104s`, `ok internal/sshx 8.330s`, exit `0` (earlier runs: runner 4.918s / 4.719s).

## Blocked
- None.
