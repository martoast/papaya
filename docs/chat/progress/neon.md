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
- **B2 (`cmd/papaya-runner`) — rework ready for review (code commit `29a057f`, supersedes `f3a2704`):**
  - Addressed all 6 BLOCKING and 2 SHOULD findings from `origin/chat-qa:docs/chat/reviews/chat-infra-f3a2704.md` plus `873988b` (`hello.LogID`, `hello.ProcSeq`):
    - **BLOCKING 1 (`daemon.go`):** sequence-ordered live publisher (`pubMu`, `publishedSeq`, `pendingLines`) guarantees contiguous `Seq` order to all subscribers without holding `EventLog.mu` over network I/O; covered by `TestLiveStreamOrderWithImmediateReplyAndPublishPause` (immediate echo, paused hub publish, reconnect replay from last applied seq).
    - **BLOCKING 2 (`log.go`, `daemon.go`):** dedupe ACKs ONLY durable `"written"` state and verifies matching `Proc` and canonical SHA-256 `PayloadHash`; `"logged"`-only retries are rejected; disk failures on intent, `written`/`write_failed` markers, or agent stdout fail closed and retire the process. Covered by `TestWriteFailClosedAndDedupeSemantics` (4 subtests).
    - **BLOCKING 3 (`daemon.go`, `log.go`):** writer authority bound to exact `(writerSub, writerGen)`, linearized under `EventLog.mu` before intent and before stdin dispatch; equal-generation simultaneous attaches cannot both write; `mcp_result` replies bound to the owning writer and pending calls fail cleanly on takeover. Covered by `TestWriterOwnershipEqualGenAndBlockedWriteAcrossTakeover` and `TestMCPCLIHandshakeStaleAndSupersededReplies`.
    - **BLOCKING 4 (`main.go`, `daemon.go`, `meta.go`):** exclusive non-blocking `flock` on `<threadDir>/runner.lock` serializes one-runner-per-thread launch before socket unlink/listen; `cmdStop` requires positive `StateStopped` confirmation or verified process exit (treating Linux zombie/dead states as exited) and returns `errStopUnconfirmed` on timeout, disconnected socket, missing identity, or failed signal. Covered by `TestConfirmedStopFailuresAndSingleInstanceLaunch`.
    - **BLOCKING 5 (`log.go`, `daemon.go`):** `ReplayUpTo` replays a bounded watermark from stable files without holding `EventLog.mu`; subscribers are bounded by both frames (`defaultMaxSubFrames=256`) and bytes (`defaultMaxSubBytes=4MB`) with non-blocking `emit` that disconnects stalled readers without blocking appends or healthy readers. Covered by `TestStalledSubscriberDoesNotBlockAppendOrHealthyReader`.
    - **BLOCKING 6 (`test/arch`):** merged `origin/chat` (`2cbed82`..`df71914`) with exact `cmd/papaya-runner` unix-socket exemption; all 7 arch tests pass.
    - **SHOULD 1 (`daemon.go`):** `readsPending` + `writesInFlight` guards reject `idle_ok(true)` while a write is in flight or an agent line is read and waiting to append. Covered by `TestIdleEligibilityDuringInFlightWriteAndPendingRead`.
    - **SHOULD 2 (`main.go`, `daemon.go`, `runner_test.go`):** documented OS-account vs process-token boundaries; tested actual `cmdMCP` CLI handshake over `runner.sock` with stale and superseded writer replies.
    - **`873988b` (`meta.go`, `daemon.go`, `main.go`):** `hello` frame carries persistent `LogID` and running `ProcSeq` (`0` when stopped).
  - Verification evidence (tested on `29a057f`, behind `/tmp/papaya-chat-build.lock`):
    1. **Runner `-race` suite (19 suites / 25 cases):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 60s -v ./cmd/papaya-runner/...`
       - Result: `PASS` (`ok  github.com/martoast/papaya/cmd/papaya-runner  3.883s`)
       - Exit status: `0`
    2. **Runner `go vet` + Architecture checks:**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go vet ./cmd/papaya-runner/... && go test -timeout 60s -v ./test/arch/...'`
       - Result: `go vet` clean; `PASS` (all 7 arch tests passed; `ok  github.com/martoast/papaya/test/arch  0.246s`)
       - Exit status: `0`
    3. **Terminal regression checks (`internal/hub` + `test`):**
       - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 sh -c 'go test -race -timeout 60s -v ./internal/hub -run TestClientDeathSparesSessionsOnAReplacement && go test -race -timeout 60s -v ./test -run "^(TestEchoRoundTrip|TestSessionReachesConnectedState|TestPTYCreatedWithRealDimensions|TestResizePropagates|TestReattachReplaysRing|TestProcessSurvivesDisconnect|TestClientDeathClosesAllSessions)$"'`
       - Result: `PASS` (`internal/hub` + all 7 terminal session/reconnect tests passed)
       - Exit status: `0`

- **B4 (`internal/store` SQLite) — done and passing under `-race`:**
  - Implemented `internal/store/sqlite.go` and `internal/store/sqlite_test.go` against the updated `582c680` `store.Store` contract (`Batch.ExpectPending`, `ListEventsAfter` returning `ReplayOutcome` with per-thread & global `pruned_through_seq`, single-view WAL `Snapshot`, `(pos, id)` cursor paging, `Outbox`, `Receipt`, `Audit`, `PolicyVersion`, `ClaimMachineAccount`, `MarkRead`, `Attachment`, `AgentMessage`).
  - Pragmas: `auto_vacuum=INCREMENTAL`, `journal_mode=WAL`, `journal_size_limit=128MB`, `busy_timeout=5000`, `foreign_keys=ON`, `synchronous=NORMAL`, `temp_store=MEMORY`; separate writer (`MaxOpenConns(1)`) and reader (`MaxOpenConns(4)`) pools.
  - Verification:
    - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 120s -v ./internal/store/...`
    - Result: `PASS` (all 6 test suites passed, including `TestSnapshotConsistentUnderConcurrentCommits` and `TestExpectPendingRace`; `ok  github.com/martoast/papaya/internal/store  6.896s`)
    - Exit status: `0`

## Next
- **B3 (`test/fakeagent`)** and **B7 (`internal/runner` client + `internal/httpapi/chat*.go`)**.

## Blocked
- None.
