# 1. Architecture

## The three parts

```
 Browser                      Hub (one, on the tailnet)              Each machine
┌───────────────┐  WebSocket  ┌──────────────────────────┐   SSH    ┌───────────────────────────┐
│ sidebar       │◄───────────►│ thread manager           │◄────────►│ papaya-runner (per thread)│
│ timeline      │  JSON events│ adapters (claude, codex) │  exec    │   owns the agent process  │
│ composer      │  + commands │ store (SQLite)           │  channel │   events.ndjson (log)     │
│ diff/terminal │             │ /mcp for agents          │◄─────────│   runner.sock             │
└───────────────┘             │ SSH pool, tailnet auth   │  HTTP    │ claude  (stream-json)     │
                              └──────────────────────────┘  (tools) └───────────────────────────┘
```

- **Browser.** Shows threads and sends commands. Holds no truth; everything it
  shows comes from the hub and can be refetched.
- **Hub.** What Papaya is today, plus: a thread manager, one adapter per agent
  kind that turns that agent's wire format into Papaya's timeline items, a
  SQLite store, and an MCP endpoint that agents call to reach each other.
- **Runner.** New. A small Go binary on each machine. One runner process per
  thread. It starts the agent, keeps it alive, records every line the agent
  writes, and stops it cleanly.

## Why a runner, and not just an SSH channel

The simplest design is for the hub to run `claude` over an SSH exec channel and
read its output. T3 Code does the equivalent: its server spawns the agent as a
child, and when the server restarts the agents die and conversations are
resumed (see [T3 study](t3-study.md), process layer).

For Papaya that would be a step back. An SSH channel dies with the connection.
The hub sits on a 2.4 GHz Wi-Fi dongle, and it restarts on every Papaya
upgrade. Today a build that runs for an hour in a tab survives all of that
because tmux holds it. Chat has to match that.

So the agent's parent is a process on the same machine:

- The runner starts `claude`, and is not a child of the SSH session.
- Every line the agent writes is appended to `events.ndjson` with a sequence
  number before anything else happens to it.
- The hub attaches with `papaya-runner attach --thread <id> --after <seq>`,
  which replays the log from that number and then follows it live.
- If the hub disappears, the agent keeps working. A permission prompt simply
  stays pending. When the hub comes back it reads what it missed.
- If the machine reboots, the log is still on disk. The hub shows the full
  conversation and resumes the Claude session on the next message.

The runner understands nothing about the agent's protocol. It forwards lines
both ways. Whether the agent is busy, waiting on a person or safe to close is
decided by the hub, which tells the runner with a hint (see idle close below).
All interpretation is in the hub, so a change in Claude Code's format means
upgrading the hub, not every machine.

## The runner

One binary, `papaya-runner`, built for linux and darwin, amd64 and arm64, and
shipped inside the hub image (four static binaries, about 25 MB in all; the
Dockerfile today builds only `cmd/papaya` for one platform, so this is a build
change). The hub uploads it over SFTP to
`~/.local/share/papaya/runner/<version>/papaya-runner` when a machine has no
copy or an older one, writing to a temporary name and renaming, so a dropped
connection never leaves half a binary. Nothing is installed system-wide and
nothing needs root.

Every subcommand takes `--state-dir` (default `~/.local/state/papaya`), so a
test instance and the real one never share thread directories.

Subcommands:

| Command | What it does |
|---|---|
| `start --thread <id> --spec -` | Reads a launch spec (JSON) on stdin, detaches, starts the agent, prints `started` or an error. |
| `attach --thread <id> --after <seq>` | Bridges stdio to the thread: replays log lines after `seq`, follows new ones, accepts commands. Works when the runner is not running (replays the log, reports `stopped`). |
| `list` | Every thread directory with its state. Used after a hub restart and for "still running" on the new-thread screen. |
| `stop --thread <id> [--force]` | Graceful stop, or kill the whole process tree. |
| `version` | Runner version and platform. |

Per thread, under `~/.local/state/papaya/threads/<id>/`:

- `events.<firstSeq>.ndjson`: append-only segments. The file name carries the
  sequence number of its first line, so `attach --after N` finds the right
  segment without reading the others. One JSON object per line:
  `{"seq":N,"t":<ms>,"src":"agent"|"hub"|"runner","line":<raw object>}`.
  `agent` lines are the agent's stdout, untouched. `hub` lines are what was
  written to the agent's stdin (with secrets replaced, see
  [Protocols 2.2](02-protocols.md)). `runner` lines are lifecycle facts
  (started, exited with code, idle-closed, killed).
  Lines can be large: a tool result or a base64 image runs to megabytes. Both
  runner and hub read with a 32 MB line cap, never a default 64 KB scanner. A
  line over the cap is replaced by a `runner` line saying what was dropped.
- `runner.sock`: unix socket the `attach` command connects to. Mode 600.
- `meta.json`: runner pid and start time, agent pid and start time, boot id,
  agent kind and version, native session id, launch spec minus secrets.
- `stderr.log`: the agent's stderr, capped.

What the runner is responsible for:

1. **Starting the agent in its own process group**, with a cleaned environment
   (see [Machines and sessions](06-machines-sessions.md)).
2. **On Linux with a systemd user manager, starting it inside a scope**
   (`systemd-run --user --scope --slice=papaya-agents.slice`), which gives
   resource limits and a one-write force stop. Elsewhere, a plain detached
   process group.
3. **Recording pid plus start time** before the agent is released, so a later
   command never kills an unrelated process that reused the pid.
4. **Idle close, on the hub's word.** The hub knows when a turn has ended
   and nothing is pending (no permission request, no background task, no
   scheduled wakeup). It then sends `idle_ok: true`; anything that makes the
   thread busy again sends `idle_ok: false`. The runner closes the agent and
   exits only after `idle_ok` has been true for the idle time (default 10
   minutes). With no hub attached the runner cannot know, so it keeps the last
   hint and applies a long safety limit instead: close after 60 minutes with
   no line in either direction. The next message starts a new runner that
   resumes the session.
5. **Stop.** Interrupt request to the agent, wait 10 s, then TERM the group,
   wait 5 s, then KILL. Force stop goes straight to killing the scope or group.
6. **Log hygiene.** Start a new segment at a size cap; never rewrite a
   segment.
7. **One writer.** Each `attach` presents a generation number issued by the
   hub. The newest generation may write; an older attach becomes read-only
   and is told so. Every write carries an id, and the runner ignores an id it
   has already applied. Two hubs overlapping during a restart therefore cannot
   send the same turn or the same approval twice.

What it is not: a daemon. There is no always-on Papaya process on the machine.
A machine with no active threads runs nothing of ours.

## The hub

New packages (names are proposals):

- `internal/runner`: the client side of the runner protocol over an SSH exec
  channel, plus upload and version check.
- `internal/sshx`: gains `OpenExec` (no PTY, separate stdin, stdout, stderr).
  Today only PTY sessions and one-shot commands exist.
- `internal/agent`: the adapter interface and the shared item types.
- `internal/agent/claude`: Claude Code adapter (stream-json plus control
  protocol to items and requests).
- `internal/agent/codex`: Codex adapter, later.
- `internal/threads`: thread manager. Owns state transitions, queueing,
  steering, approvals, and the event sequence per thread.
- `internal/store`: SQLite.
- `internal/mcp`: the `/mcp` endpoint and the agent-to-agent tools.
- `internal/gitx`: checkpoint, diff, revert and worktree scripts run over SSH.

What stays as it is: tsnet and tailnet auth, the SSH pool and host keys, setup
and join, teams and scope checks, themes, uploads, voice, terminal sessions.

## One hub, not a server per machine

T3 Code runs its full server on every machine and the client keeps one
connection per machine. That fits a product where each user owns one or two
machines and may reach them from anywhere.

Papaya keeps its hub because:

- the tailnet already solves reachability and identity;
- one place holds every thread, so the sidebar, search, notifications and
  agent-to-agent need no cross-machine protocol;
- machines stay nearly bare, which matters for client servers and small boxes.

The cost is that the hub is a single point of failure for the interface (not
for the agents, which is the point of the runner). That is already true today.

## Lifecycle of one message

1. Browser sends `message.send {threadId, text, attachments, mode}`.
2. Thread manager decides: start a run, queue it, or steer the active run.
   It writes the run and the user message item to SQLite and assigns sequence
   numbers.
3. If no runner is attached, the hub starts one (uploading the binary first if
   needed) with a launch spec: agent kind, cwd, model, permission mode,
   session id or resume id, environment.
4. The adapter writes the user message to the agent's stdin through the runner.
5. Agent output arrives as log lines. The adapter turns them into item
   updates. The thread manager stores them and fans them out to every browser
   subscribed to the thread, coalescing streaming text.
6. A permission request becomes a request row and an item. The browser shows a
   card. The answer goes back through the adapter as a control response.
7. The `result` line ends the run. The hub takes the turn-end checkpoint, marks
   the run complete and starts the next queued run if there is one.

## Failure cases the design must handle

| What fails | What the user sees | How it recovers |
|---|---|---|
| Browser loses the socket | "Reconnecting", cached timeline stays readable | Resubscribe with the last sequence; hub replays or sends a snapshot |
| Hub restarts | Same | On start the hub runs `list` on each machine, reattaches to live runners from the last stored sequence |
| SSH to a machine drops | Thread shows "machine unreachable"; agent keeps working | Reattach with backoff; replay from the log |
| Agent crashes mid-turn | Run marked failed with the stderr tail | Next message resumes the session |
| Machine reboots | Threads show stopped | Log is on disk; next message resumes |
| Runner binary missing or old | "Preparing machine" phase | Hub uploads and retries |
| Claude says the session does not exist | Clear error on the thread, with "start fresh from this history" | Never silently start an empty session |
| Disk full on the machine | Runner refuses to start, error names the path | User frees space |
