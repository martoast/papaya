# End-to-end chat test (test/chatflow)

Branch `chat-e2e`, on top of B6 (thread manager), the runner client candidate
and the fake agent candidate.

## What is wired

Every test builds one environment (`test/chatflow/env_test.go`):

- the **real SQLite store** (`store.OpenSQLiteWithOptions`, the test's private
  temp directory as trusted root), reopened from the same file on a hub restart;
- the **real `threads.Manager`**, with a constant 50 ms reconnect backoff and
  ids that never repeat across manager restarts;
- the **real Claude adapter**, wrapped only to replace `argv[0]` (`claude`) with
  the fake agent binary and append the fake's flags (`--fixture`,
  `--crash-after`, `--hang-stop`, `--synthetic`). The session, the flags Papaya
  passes and `--resume` are the adapter's own;
- the **real `runner.SSHClient`** over `test/harness`'s fake SSH server with
  real exec, and the **real papaya-runner**, both binaries built in `TestMain`
  with `go build`. Unless a test asks for a fresh machine, the runner binary is
  installed (`EnsureBinary`) before the test, as on a machine the hub has used;
- **`test/fakeagent`** replaying the adapter's recordings
  (`internal/agent/claude/testdata`) and one fixture of this package
  (`testdata/reused-request-id.ndjson`: the agent asks for a second tool under a
  request id that is still open).

No fake runner, no fake store. The one seam on the runner path is a latency
shim (`gatedClient`) used only by case 4: it can hold one armed write before it
reaches the runner and hold the runner's answer before it reaches the manager's
sender. Everything written, logged and answered is the real runner's doing.

Waits are on subscription frames or on polled conditions with a 30 s deadline;
nothing sleeps for synchronisation. Cleanups are registered before anything can
start an agent: every runner the test started is force-stopped through the
client and anything left (agent group, runner) is killed from `meta.json`. On
failure a test logs the last 40 subscription frames, the runner log tail and the
outbox.

Nothing was moved or added outside `test/chatflow` and this file: the shared SSH
harness was already in `test/harness`.

## Cases

| # | Test | Result | What it proves |
|---|---|---|---|
| 0 | `TestFirstMessageOnFreshMachine` | **fails (bug 1)** | The first message to a machine with no runner binary starts the agent. |
| 1 | `TestPlainTurnEndToEnd` | passes | 01-plain-tool through every layer: the user message, `thread.stream` text that is a prefix of the final answer, the final assistant item (marked final), run completed, in that event order; agent items match the golden file; the message's outbox row is `sent` at the sequence the runner logged it under, logged once, with a `written` record after it. |
| 2 | `TestCausalOrder` | passes | 02-approve: the `written` record of the user message precedes every agent item (item position = runner line) and every agent line naming the message; the answer is logged after the request; its `written` record precedes the tool result of the approved tool and every later item; the subscriber gets "request resolved" before "tool completed". |
| 3 | `TestApproveAndDenyEndToEnd` | passes | 02 and 03: a caller on a worker machine is refused (`forbidden`) and nothing changes; the enrolled caller's answer is delivered, the fake validates id, decision and content and releases the recorded continuation; the request ends `resolved`, answered by Robin, its row `sent` and logged once; a second answer gets `already_answered` and the stored request is unchanged. |
| 4 | `TestNoApprovalDispatchedAfterRetirement` | passes | With a steer held on its way (the sender busy), the person allows the open request; the answer row is `pending`, unreserved. The steer is released, the agent reuses the open request id, the adapter reports Fatal and the manager retires the process: the answer row ends `undeliverable` ("retired"), the runner log has no line with its id and no allow at all, the request is not resolved, the process exits `killed`, the thread carries the notice, and a new message completes in a new process. |
| 5 | `TestStaleStopLeavesReplacementRunning` | **fails (bug 2)** | Process 1 ends after its turn; the next message starts process 2 with `--resume`. A stop naming process 1, sent through the same client as the newest writer, leaves process 2 running (List, pid, no exit record) and process 2 completes a further turn through the manager. The failing part: the stale stop is not reported as stale. |
| 6 | `TestHubRestartMidTurn` | passes | With the agent waiting on an approval, manager and store are closed and reopened on the same file; `Resume` re-attaches after the stored cursor (checked on the attach command line), the request is still pending, the answer completes the turn; agent items equal the recording's, one user message, one process, every outbox row logged exactly once, the request never announced as new again. |
| 7 | `TestAgentCrashMidTurn` | passes | `--crash-after 8 --crash-code 3`: the run fails `agent_exit` with "code 3"; the next message starts process 2 with `--resume <session>` (the first had `--session-id`) and completes; the hub line went to process 2. |
| 8 | `TestGracefulStopIgnoredThenForce` | **skipped** after its runner-level part | With `--hang-stop` mid-turn: a graceful stop through the runner client does not end the agent before the caller gives up (2 s); a forced stop does, the runner confirms, the agent, its process group and the runner are gone, List says stopped, and the run ends failed. Skipped because the manager has no stop entry point: `run.interrupt` with force is refused ("force stop is not available yet", `internal/threads/commands.go` decideInterrupt), so "the thread ends stopped" cannot be reached through it (the thread is idle after the forced stop). |

## Bugs found in real components

1. **A fresh machine never gets its runner** (`internal/threads/actor.go`
   `dial`, lines 693-703). A job that may start the agent attaches first and
   provisions (`EnsureBinary`, `Start`) only when `Attach` returns
   `runner.ErrNotFound`. On a machine without papaya-runner the attach command
   itself fails (the shell cannot find the binary), and the SSH client reports
   `runner: read hello: EOF`, not `ErrNotFound` (`internal/runner/client.go`
   Attach). The manager retries the attach forever (about 300 launch specs in
   30 s) and the run stays `starting`. Expected: install the binary (or treat a
   missing binary as "no runner here") before or instead of failing the attach.
   The B6 unit tests cannot see it: their fake runner returns `ErrNotFound`.
2. **A stale attached stop is reported as success** (`internal/runner/client.go`
   `sshConn.Stop`, line 614). It writes the frame and returns nil. The runner
   refuses a stop for a replaced process with an `err` frame whose `id` is empty
   (`cmd/papaya-runner/daemon.go` 1085-1088: a stop frame carries no id), so the
   refusal cannot be matched to the stop. The contract
   (`internal/runner/protocol.go`, `Conn.Stop`) says `ErrStaleProcess`. Two
   consequences in the manager: `handleStopResult`'s stale branch
   (`actor.go` 1018) is unreachable with the real client, and the untagged `err`
   frame is treated as a broken connection (`actor.go` 948, `detach`), so a
   stale stop of a retired process costs the manager its connection. The
   replacement process itself is untouched (checked).

Also seen: `gofmt -l` lists `test/fakeagent/main.go` (the fake agent
candidate); left as it is.

## Commands and results

One command, as agreed for the shared machine:

```
flock /tmp/papaya-chat-build.lock nice -n 15 docker run --rm --cpus 1.5 \
  -e GOFLAGS=-buildvcs=false -e GOCACHE=/cache/build -e GOMODCACHE=/cache/mod \
  -v papaya-chat-gocache:/cache -v <worktree>:/src -w /src golang:1.26 \
  sh -c 'gofmt -l cmd internal test | head; go build ./... && go vet ./test/chatflow/... ./internal/runner/... && go test -race -count=1 ./test/chatflow/... ./internal/runner/... && go test -count=1 ./test/arch/...'
```

Final state, three runs in a row, each identical:

```
test/fakeagent/main.go
--- FAIL: TestStaleStopLeavesReplacementRunning
    process_test.go:100: Conn.Stop("<proc>.1") for a replaced process returned <nil>, want runner.ErrStaleProcess; ...
--- FAIL: TestFirstMessageOnFreshMachine (30.2s)
    turn_test.go:61: timed out after 30s waiting for the manager to install papaya-runner on the machine ...
FAIL	github.com/martoast/papaya/test/chatflow	~45s
ok  	github.com/martoast/papaya/internal/runner	~5s
```

gofmt and vet are clean for `test/chatflow`; everything else passes under
`-race` (case 8 skips as described). Because the command chains with `&&`,
`test/arch` does not run while the two bug tests fail; its rules cover only
production code (`internal`, `cmd`, `web`), which this change does not touch.
