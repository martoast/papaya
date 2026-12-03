# B10: a failed agent start, finding the agent, readiness at creation

Branch `chat-core-b10`, from `chat-wire` at `618c51d`. Answers the findings
of the first real run (`16-cutover.md` 16.2): F4 (defect), F3 and F2 (setup
gaps). The fix for the review of the wiring (a revoked run launching an
agent) is on the same branch, written up in `henry-wire.md`, "Fourth
revision".

## A. F4: a failed agent start flooded the thread

### Cause, as found

`internal/threads/actor.go` `handleFrame`, the `"synced"` case (line 1046 at
`618c51d`): `a.reachedRunner()` reset the backoff (`attempt = 0`) and the
outage notice (`outage = outage{}`) on every synced, of any connection.

The real papaya-runner creates the thread's state directory
(`cmd/papaya-runner/main.go` `cmdStart`, `ensurePrivateDir`) before the
daemon execs the agent; when the exec fails (`exec: "claude": executable
file not found in $PATH`), the directory stays, with an empty log and no
socket. Every later attach to it is answered by `attachStopped`: hello
(stopped), an empty replay, synced, end of stream. So each attempt went:

1. attach succeeds (a stopped runner), the link is installed, synced:
   `reachedRunner` resets the schedule and forgets the notice;
2. `setWarm` → `pump` → `connect` asks for a start on that link
   (`warm && proc == "" && needProc`): EnsureBinary ok, Start fails;
3. `connFailed`: the notice text "is new" (the outage was forgotten), so a
   **new notice item with a new id** is written, and the wait is the
   **first** one (250 ms) again;
4. the stream ends at once: `detach` arms a second wait for the same
   failure (`scheduleRetry` re-armed whatever was there).

One cycle is an SSH attach plus an SSH start, about a second on the real
machine: 99 notices in two minutes, same text, and as many dials. The earlier
upload failure did not flood because EnsureBinary failed before the
directory was made: the attach kept answering `ErrNotFound`, no synced, the
backoff held. Ruled out: the error text did not vary (it was identical), no
second retry loop exists, and the command kick did not fire (a queued message
leaves no row, so nothing kicked).

### Fix (`internal/threads/retry.go`, `actor.go`)

- **Reaching a runner is not starting the agent.** `synced` now calls
  `caughtUp`, which resets the schedule only while no provisioning is
  failing (`provFail.n == 0`). Only evidence that the agent runs clears a
  provisioning failure (`reachedRunner`): a start that succeeds, a hello
  that shows a process, an acknowledged write. While starts keep failing,
  the stopped runner's link does not mark the thread online.
- **One failure, one wait.** `scheduleRetry` keeps a wait already armed; a
  link that ends while a start on it is in flight (`detach` with
  `connecting`) arms nothing and leaves `startAsked` to the start's result
  (a failure arms the wait and clears it; a success keeps it, so the attach
  that follows reads the start record in the mode it was launched in).
- **A start only after the link replayed the log** (`linkSynced`): a start
  that succeeded while the stopped link was up showed in the next link's
  replay only after `pump` had already asked for a second start. Found by
  the new tests; with the real runner a second Start changes nothing, but
  it was a wasted dial and showed a notice.
- **Same reason, same notice.** The notice is compared by `reasonKey`: the
  text with every word containing a digit replaced (ids, counters,
  durations, pids, addresses). It is written once per outage and rewritten
  in place (same item id, same position) only when the key changes.
- **Failure limit: 5** (`startFailLimit`). Provisioning errors are marked
  (`provisionError`, from `provision`: EnsureBinary or Start). Five in a row
  with the same key and a run waiting: `giveUpStart` ends that run `failed`
  (`FailStartup`, "Papaya could not start the agent on its machine (…), 5
  times in a row. Fix this on the machine, then send the message again."),
  rewrites the outage notice in place ("Papaya stopped trying to start the
  agent on its machine (…). Fix this on the machine, then send your message
  again."), and in the same batch `endRun` starts the next queued run, which
  gets attempts of its own; with nothing queued no retry stays armed and the
  next message starts from the first wait. With the default schedule the
  fifth failure comes about 3.4 s after the first (waits 225, 450, 900,
  1800 ms with the tests' fixed jitter). An attach failure (machine not
  reachable) is not counted: it keeps retrying at the 30 s cap with one
  notice, as before, since the machine may come back and the person can stop
  the run.
- The command kick was already once per wait; `caughtUp` no longer clears
  `kicked` during a provisioning failure, so a stopped runner's synced
  cannot re-enable it.

### Tests (`internal/threads/provision_retry_test.go`)

`failRunner` wraps the fake runner as the real one behaves: EnsureBinary
and Start can fail on every call, a failed Start leaves the state directory,
and an attach to it replays an empty stopped log (`stoppedConn`: hello
stopped, synced, EOF). `driveOutage` fires each wait only once it is armed
and the stopped link is dropped, so every attempt starts from the same place.

| Requirement | Test |
|---|---|
| the observed sequence: EnsureBinary ok, Start not found, one message: waits 225/450/900/1800 ms, 6 dials in all, 5 starts, the run failed with the reason and what to do, one notice (two events: written, rewritten when giving up), the failed run's turn settled; the next message after the fix runs | `TestStartFailureBacksOffAndFailsTheRun` |
| upload refused every time: same schedule, 10 dials, run failed, one notice | `TestUploadFailureBacksOffAndFailsTheRun` |
| machine unreachable: waits double to the 27 s cap over two simulated minutes (10 waits, 11 dials), one notice announced once, the run not failed, no start | `TestAttachFailureBacksOffWithOneNotice` |
| an error with a changing request id, attempt counter and duration: no new notice, no rewrite; a real change rewrites the same item | `TestChangingIDInErrorIsTheSameReason` |
| queued messages during the outage add no attempt; after the first run fails the queued ones get their own attempts and complete | `TestStartFailureQueuedMessageAddsNoAttempt` |

Undo check: with `actor.go` and `retry.go` back at `618c51d` (only the
constant kept), all four provisioning tests fail (`waits [225ms 225ms
450ms]`: the reset and the double wait; two notices; the upload test never
fails its run); the attach-failure test passes there too, as it should
(that path was already right). Restored. No existing test changed.

## B. F3: finding the agent (`cmd/papaya-runner`)

The runner is the component on the machine, so resolution lives there.

- New `cmd/papaya-runner/resolve.go`: `resolveAgent(name, PATH, HOME)`.
  Order: an absolute path in the spec, used as given if it is an executable
  regular file; PATH exactly as `exec.LookPath` reads it (relative entries
  ignored); then `runner.AgentSearchDirs`: `~/.local/bin`, `~/bin`,
  `~/.claude/local`, `/usr/local/bin`, `/opt/homebrew/bin`. A candidate from
  that list is taken only if, after symlinks, it is a regular executable
  owned by the account or root, not writable by group or others, and
  neither the listed folder nor the file's own folder is writable by group
  or others; otherwise it is skipped and named in the error. The strict
  rule applies to the fixed list only: PATH is what the account declared
  and what was used before, so its behaviour is unchanged. No shell, no rc
  file. Not found: "claude was not found on this machine: looked in PATH
  and ~/.local/bin, ~/bin, ~/.claude/local, /usr/local/bin,
  /opt/homebrew/bin. Install it, or put it on the PATH of a
  non-interactive SSH login" (plus "; skipped as unsafe: …" when one was).
- `daemon.go` `runDaemon`: resolves before creating the agent's pipes and
  execs the resolved path (argv[1:] unchanged); the start record carries it
  (`Event.Exe`). A resolution failure is returned like any start failure
  (reported through the ready pipe to `papaya-runner start`).
- `main.go`: subcommand `resolve NAME` (prints `{"path": …}` or fails with
  the same error), used by the hub's readiness probe.
- `internal/runner/protocol.go`: `Event.Exe` (additive, omitempty),
  `AgentSearchDirs` and `AgentNotFound(name)`, so the runner and the hub say
  the same thing.

Tests (`cmd/papaya-runner/resolve_test.go`): `TestResolveAgentFoundInPATH`,
`TestResolveAgentFoundInLocalBin`, `TestResolveAgentFollowsASafeSymlink`,
`TestResolveAgentSkipsAGroupWritableCandidate` (a 0775 file, a file in a
0775 folder, both named in the error), `TestResolveAgentNotFoundSaysWhereItLooked`
(exact message), `TestResolveAgentAbsoluteAndBadNames`,
`TestDaemonStartsTheResolvedAgentAndRecordsIt` (a bare name not on PATH,
found in `~/.local/bin` of a temp HOME, started, the start record's `exe`
is that path; removed, the daemon refuses with the message).

## C. F2, F3: readiness at creation, Papaya's own install folder

### Install location (`internal/runner/client.go`)

- `defaultRemoteBinPath` is now `$HOME/.local/share/papaya/bin/papaya-runner`
  (was `$HOME/.local/bin/papaya-runner`).
- The upload's checks are factored into `installChecks` (shared with the
  probe): unchanged rules (no symlink in the chain, no existing ancestor
  writable by group or others unless root-owned sticky, the folder the
  user's with 0700, an existing binary path a regular file, `umask 077` so
  every folder `mkdir -p` creates is 0700, exclusive `mktemp`, `chmod 0700`,
  `mv -f`), plus one: an existing ancestor inside `$HOME` must be owned by
  the user. Messages name the exact path.
- Old location: running runners are found by the state directory
  (`--state-dir`, default `~/.local/state/papaya`; `cmdList`, `cmdAttach`
  read sockets and meta there), never by the binary's path, so `List` and
  `Attach` from the new binary find runners started by an old one. A
  binary left at `~/.local/bin/papaya-runner` by an earlier build is no
  longer used and can be deleted.

### Readiness probe (`ReadyOn`, `chatwire` preparer, `httpapi`)

- `runner.SSHClient.ReadyOn(ctx, conn, agentExe)`, on the creation's checked
  connection, bounded to 5 s: `installChecks` alone (changes nothing), then
  the agent: by `papaya-runner resolve` when the expected runner is
  installed, else a short sh probe (PATH via `command -v`, then the same
  folders, an executable file). The sh probe does not judge ownership and
  permissions; a candidate the runner refuses still fails the first start,
  with the runner's reason (and A fails the run after five).
- `chatwire` `preparer.PrepareTarget`: `BinaryAvailableOn`, then `ReadyOn`.
  `Options.AgentExecutable` names the command (default `claude`, the Claude
  adapter's); the test hub sets it to its fake agent.
- `httpapi` `resolveAccount` wraps a Prepare refusal as `errNotReady`; the
  handler answers 503 with `{error, code}`, code `machine_not_ready` (new in
  `chat_codes.go`, the only code added). The words: "chat cannot run on
  <machine>: <what to fix>". Nothing is written and no claim taken (the
  probe runs before the claim, as the binary check did).

Tests: `internal/runner/install_test.go` `TestInstallLocationAndReadiness`
(real SSH exec, temp HOME): a fresh home with a 0775 `~/.local/bin`
installs into `~/.local/share/papaya/bin`, each created level 0700, the
bin folder untouched; the probe before install finds the agent without the
runner and changes nothing, after install through the runner, and says
`AgentNotFound` when it is gone; an ancestor (`~/.local/share`) 0775 is
refused with its path by both; an existing directory at the binary's path is
refused by both. The existing unsafe-destination cases of
`TestSSHClientEnsureBinaryAtomicUploadAndSafety` are unchanged and pass.
`internal/httpapi/chat_ready_test.go` `TestNotReadyRefusalCarriesItsCode`.
`test/chatflow/hub_ready_test.go` `TestHubCreationRefusedWhenTheAgentIsMissing`
(real hub: 503 `machine_not_ready`, the words name the machine and the
agent, the runner not installed, no thread; with the agent present the
creation succeeds). Every chatflow thread creation now runs the probe.

## Empty folder means home

`POST /api/threads` with `cwd` empty or missing: on the checked connection
that resolves the account's uid, `Accounts.HomeDir` (chatwire:
`runner.SSHClient.HomeDirOn`, `sh -c 'cd && pwd -P'`, 5 s) gives the home;
it must be absolute, and is stored as the thread's folder and returned. A
failure refuses with 503 "cannot find the home folder of <account> on
<machine>: …; choose a folder for the thread", before any claim. A given
cwd must be absolute (400; nothing checked that before). Tests:
`TestEmptyCwdIsTheAccountsHome`, `TestRelativeCwdIsRefused`,
`TestUnresolvableHomeRefusesWithNothingWritten` (httpapi, real handler and
fakes), `TestHomeDirOnUsesTheGivenConnection` (runner).

## Accepted packages changed, file by file

- `internal/threads`: `retry.go`, `actor.go` (A; D in `henry-wire.md`),
  `manager.go` (D: `DispatchInfo.Launch`, doc).
- `internal/runner`: `client.go` (install location, `installChecks`,
  `ReadyOn`, `findAgentScript`, `HomeDirOn`), `protocol.go` (`Event.Exe`,
  `AgentSearchDirs`, `AgentNotFound`).
- `cmd/papaya-runner`: `resolve.go` (new), `daemon.go` (resolve before exec,
  `Exe` in the start record), `main.go` (`resolve` subcommand).
- `internal/httpapi`: `chat.go` (`AccountResolver.HomeDir`),
  `chat_http.go` (empty cwd, absolute cwd, `errNotReady`, refusal code),
  `chat_claims.go` (call site), `chat_codes.go` (`machine_not_ready`).
- `internal/chatwire`: `chatwire.go` (`accounts.HomeDir`, preparer with
  `ReadyOn`, `Options.AgentExecutable`).
- Test harness: `test/chatflow/hub_env_test.go` sets `AgentExecutable`.

## Commands and results

Every run in the prescribed container (`golang:1.26`, `--cpus 1.5`,
`nice -n 15`, the build lock), after checking the load.

- Full run, twice (`gofmt -l`, `go build ./...`, `go vet` of internal, cmd
  and chatflow, `go test -race -count=1 ./internal/... ./cmd/...
  ./test/chatflow/...`, `go test -count=1 ./test/arch/...`): both clean,
  `gofmt:[]`, every package `ok` (`test/chatflow` 47.7 s and 49.5 s,
  `internal/threads` 3.7 s and 4.5 s).
- The new threads tests 100 times under `-race`
  (`-run "StartFailure|UploadFailure|AttachFailureBacksOff|ChangingID|LaunchGate"`):
  the first try failed once in `TestStartFailureBacksOffAndFailsTheRun`:
  it read the outbox right after the run's batch and found the failed
  run's turn still pending; the actor settles it on its next look
  (`connect`), a separate commit, as for any ended run. The assertion now
  waits for it (test only, after the two full runs). Then `ok
  internal/threads 11.7s` for all 100.
- One earlier `test/chatflow` run (while C was in progress, at a load
  above 6) failed and its output was cut off; the same package passed on
  the next run and in both full runs. Not reproduced.

## Not done

- The sh fallback of the probe does not apply the runner's ownership and
  permission rule; the runner remains the judge at start.
- The probe is not re-run for an existing thread; a machine that breaks
  later is reported by A's notice and run failure.
- The page does not yet show `machine_not_ready` specially (F1 is another
  task).
