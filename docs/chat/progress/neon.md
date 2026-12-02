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
- **B2 (`cmd/papaya-runner`) — first passing slice ready for review:**
  - Implemented `cmd/papaya-runner/` (`log.go`, `meta.go`, `stdin.go`, `fetch.go`, `fetch_linux.go`, `fetch_other.go`, `daemon.go`, `main.go`, `runner_test.go`) covering Parts 3–6 of `docs/chat/12-review-resolutions.md`:
    - Segmented NDJSON log (`events.<firstSeq>.ndjson`), 32 MB line cap, RFC 6901 JSON Pointer redaction, persistent write-id dedupe across restarts.
    - R1: string `Proc` (`<runnerStartID>.<n>`), typed `runner.Event` (`start`, `exit`, `written`, `write_failed`), single causal append lock across hub fsync → non-blocking 30 s stdin write → `written`/`write_failed` fsync, and lock-free `requestStop` closing stdin to unblock stalled writes.
    - R6: runner-owned `eligible` cleared before any write or agent line, `idle_ok {v, proc, seq}` staleness checks, `ErrClosing` on write-vs-close race, fake-clock tests.
    - R4: Linux `openat2(O_PATH|O_NOFOLLOW|O_CLOEXEC, RESOLVE_BENEATH)` beneath pinned `(dev, ino)` root → `fstat` regular file → reopen `/proc/self/fd/<handle>` + confirm `(dev, ino)`; refused on non-Linux.
    - T4: `papaya-runner mcp --thread <id>` over `runner.sock` with per-process random token (`PAPAYA_MCP_TOKEN`/`PAPAYA_MCP_PROC`), max 8 in flight.
    - T3: private storage (`0700` + euid + non-group/world-writable ancestors up to `$HOME`) and owned project dir preflight.
  - Verification:
    - Command: `docker run --rm --cpus 1.5 -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod -v papaya-chat-gocache:/cache -v "$PWD":/src -w /src golang:1.26 go test -race -timeout 60s -v ./cmd/papaya-runner/...`
    - Result: `PASS` (all 12 tests passed; `ok  github.com/martoast/papaya/cmd/papaya-runner  2.714s`)
    - Exit status: `0`
  - Note: `cmd/papaya-runner/daemon.go` calls `net.Listen("unix", sockPath)`; `test/arch/arch_test.go` (`TestArchNoNetListen`) still needs the planned `cmd/papaya-runner` unix-socket allowlist on `chat` (`08-implementation-plan.md` §8.5).
- **B4 (`internal/store`):** next, SQLite store matching `internal/store/store.go` and `chat-core:internal/threads/memstore` tests.

## Blocked
- None.
