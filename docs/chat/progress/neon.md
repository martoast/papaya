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
- **B2 (`cmd/papaya-runner`) — runner-only candidate on `chat-infra-b2` (code commit `6338f35`, based on `origin/chat` `df71914`, supersedes `f3a2704`):**
  - Addressed all 6 BLOCKING and 2 SHOULD findings from `origin/chat-qa:docs/chat/reviews/chat-infra-f3a2704.md` plus `873988b` (`hello.LogID`, `hello.ProcSeq`):
    - **BLOCKING 1 (`daemon.go`):** sequence-ordered live publisher (`pubMu`, `publishedSeq`, `pendingLines`) guarantees contiguous `Seq` order without holding `EventLog.mu` over network I/O. Covered by `TestLiveStreamOrderWithImmediateReplyAndPublishPause`.
    - **BLOCKING 2 (`log.go`, `daemon.go`):** dedupe ACKs ONLY durable `"written"` state with matching `Proc` and canonical SHA-256 `PayloadHash`; `"logged"`-only retries are rejected; disk failures on intent, `written`/`write_failed`, or agent stdout fail closed and retire the process. Covered by `TestWriteFailClosedAndDedupeSemantics` (4 subtests).
    - **BLOCKING 3 (`daemon.go`, `log.go`):** writer authority bound to exact `(writerSub, writerGen)`, linearized under `EventLog.mu` before intent and stdin dispatch; equal-gen attaches cannot both write; `mcp_result` replies bound to owning writer and pending calls fail cleanly on takeover. Covered by `TestWriterOwnershipEqualGenAndBlockedWriteAcrossTakeover` and `TestMCPCLIHandshakeStaleAndSupersededReplies`.
    - **BLOCKING 4 (`main.go`, `daemon.go`, `meta.go`):** exclusive non-blocking `flock` on `<threadDir>/runner.lock` serializes one-runner-per-thread launch before socket unlink/listen; `cmdStop` requires positive `StateStopped` confirmation or verified process exit (treating Linux zombie/dead states as exited) and returns `errStopUnconfirmed` on timeout, disconnected socket, missing identity, or failed signal. Covered by `TestConfirmedStopFailuresAndSingleInstanceLaunch`.
    - **BLOCKING 5 (`log.go`, `daemon.go`):** `ReplayUpTo` replays a bounded watermark from stable files without holding `EventLog.mu`; subscribers are bounded by both frames (`256`) and bytes (`4MB`) with non-blocking `emit` that disconnects stalled readers without blocking appends or healthy readers. Covered by `TestStalledSubscriberDoesNotBlockAppendOrHealthyReader`.
    - **BLOCKING 6 (`test/arch`):** based on `origin/chat` `df71914` with exact `cmd/papaya-runner` unix-socket exemption; all 7 arch tests pass.
    - **SHOULD 1 (`daemon.go`):** `readsPending` + `writesInFlight` guards reject `idle_ok(true)` while a write is in flight or an agent line is read and waiting to append. Covered by `TestIdleEligibilityDuringInFlightWriteAndPendingRead`.
    - **SHOULD 2 (`main.go`, `daemon.go`, `runner_test.go`):** documented OS-account vs process-token boundaries; tested actual `cmdMCP` CLI handshake over `runner.sock` with stale and superseded writer replies.
    - **`873988b` (`meta.go`, `daemon.go`, `main.go`):** `hello` frame carries persistent `LogID` and running `ProcSeq` (`0` when stopped).
  - Verification evidence (tested on `6338f35`, uncached `-count=1`, behind `/tmp/papaya-chat-build.lock`):
    1. **`go vet` + Runner `-race` (19 suites / 25 cases) + Architecture (7 tests) + Terminal regression (`internal/hub` + `test`):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go vet ./cmd/papaya-runner/... && go test -race -count=1 -timeout 60s -v ./cmd/papaya-runner/... && go test -count=1 -timeout 60s -v ./test/arch/... && go test -race -count=1 -timeout 60s -v ./internal/hub -run TestClientDeathSparesSessionsOnAReplacement && go test -race -count=1 -timeout 60s -v ./test -run "^(TestEchoRoundTrip|TestSessionReachesConnectedState|TestPTYCreatedWithRealDimensions|TestResizePropagates|TestReattachReplaysRing|TestProcessSurvivesDisconnect|TestClientDeathClosesAllSessions)$"'`
       - Results:
         - `go vet ./cmd/papaya-runner/...`: clean
         - `cmd/papaya-runner`: `PASS` (19 suites / 25 cases, `ok 3.958s`)
         - `test/arch`: `PASS` (all 7 arch tests, `ok 0.220s`)
         - `internal/hub`: `PASS` (`TestClientDeathSparesSessionsOnAReplacement`, `ok 1.021s`)
         - `test`: `PASS` (all 7 terminal session/reconnect tests, `ok 3.608s`)
       - Exit status: `0`

## Blocked
- None.
