# T3 Code study

What was read, and what was found, behind the plan in this folder.

- Repository: https://github.com/pingdotgg/t3code (MIT), commit `76c86612`.
- Read on 2026-12-01 by Henry and seven reading sub-agents. Henry read the
  internals documents directly. The code-level findings below come from the
  sub-agents' reports; their file and line references were not re-checked.
- Paths are relative to the repository. `CA` is
  `apps/server/src/orchestration-v2/Adapters/ClaudeAdapterV2.ts` (16.5k lines).

## What T3 Code is

"The open-source control plane for coding agents." A server on each machine
runs the agents (Claude Code, Codex, Cursor, OpenCode and others) and web,
desktop and phone clients show the same threads. It does not resell tokens: it
drives the agents the user is already signed in to.

Size: about 333k lines of TypeScript in the server alone, five apps, 33
packages. Papaya is taking the ideas, not the code.

## Starting and resuming Claude

- Uses `@anthropic-ai/claude-agent-sdk` `query()` in streaming-input mode:
  the prompt is an async queue, the process stays open, more prompts are
  pushed in (CA:1773, 1912).
- One long-lived CLI per thread, reused while session id, permissions, tools
  and model stay compatible (CA:14456).
- T3 allocates the session uuid (CA:2297) and passes `sessionId` first, then
  `resume`. Resume is decided from persisted turns: "Idle release loses
  openedNativeThreads; persisted turns still require resume to avoid 'already
  in use'" (CA:14533).
- "No conversation found with session ID:" is detected in errors and stderr
  and turned into a loud failure (CA:424, 2034, 15840).
- Idle close after 2 minutes with native resume, 30 without
  (`ProviderSessionManager.ts:94`). Deferred while tasks, wakeups or held
  notifications are pending (CA:15731).
- Accounts: one `CLAUDE_CONFIG_DIR` per provider instance, never `HOME`:
  "Changing HOME hides macOS Keychain credentials"
  (`provider/Drivers/ClaudeHome.ts:44`).
- Environment: deletes `CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`,
  `CLAUDE_CODE_MESSAGING_SOCKET`, `CLAUDE_PID` and others; sets
  `CLAUDE_CODE_ENTRYPOINT=t3-code` (`ClaudeHome.ts:50-90`).
- MCP credentials are registered after boot with `setMcpServers`, "to keep
  them out of SDK argv and inherited command environments" (CA:1780, 1950).
- Process watch: the CLI runs under a shell script in its own process group.
  A pipe only the server holds signals the script when the server dies (EOF,
  then TERM, 5 s, KILL). A "ready" gate holds the CLI until its pid is
  recorded (CA:427-505).
- Startup phases from real signals: `launch` before open, `mcp` during server
  registration, `connecting` on the first `status: requesting` frame, cleared
  on first output (CA:14597, 1940, 11931, 11972).
- Deadlines: "The SDK leaves query() boot unbounded, and it takes about a
  minute on a host with CPUs 12x oversubscribed." Boot 5 minutes, MCP 90 s
  (CA:398).
- Steering: a user message with `priority: "next"` and a uuid; Claude echoes
  the uuid when accepted (CA:15489). `"now"` would cancel tools in flight.
- Stop: `interrupt()` with a 10 s timeout, then close; Force stop offered if
  it does not exit (CA:15357).
- Permissions: `canUseTool` installed in every mode (CA:1651). Mode map:
  plan→`plan`, read-only→`dontAsk`, approval-required→`default`,
  auto-accept-edits→`acceptEdits`, auto→`auto`, full-access→
  `bypassPermissions` (CA:3911).
- Codex for contrast: `codex app-server -c thread_unload_delay_secs=0`, one
  JSON-RPC process per account serving all its threads
  (`provider/codexLaunchArgs.ts`).

## Processes, terminals, server lifecycle

- Spawns go through one small helper process: "On Linux, libuv forks the
  whole server for every spawn and blocks the event loop"
  (`process/ProcessLauncher.ts:22`). Not a Go problem.
- `process/agentScope.ts`: each agent in `systemd-run --user --scope`;
  slice with `CPUWeight=10 IOWeight=10 TasksMax=25%`; `MemoryMax` at RAM minus
  4 GiB; "Without swap, MemoryHigh stalls every agent and never reaches the
  kill"; `oom_score_adj=300`; kill by writing `1` to `cgroup.kill`.
- Ownership record per spawned CLI: pid plus start time keyed by boot id,
  written before the child is released. "Never infer ownership from argv,
  executable names, or group membership" (`process/providerProcesses.ts:111`).
- Agents do not survive a server restart: the new server stops the previous
  server's agent slice, "so two copies of one session never work in the same
  worktree" (`agentScope.ts:142`). Interrupted turns resume from a durable
  outbox.
- Self-update: a stable launcher starts the new version as a trial behind an
  activation gate, snapshots SQLite first, commits or rolls back
  (`docs/internals/07_server-updates.md`).
- Terminals: 5,000 lines and 8 MiB of scrollback each, persisted to a log
  with a 250 ms debounce; flow control of 8 chunks or 64 KiB in flight per
  viewer; 2 ms batching; an overflowing viewer is resynced with a snapshot
  (`terminal/Manager.ts`, `terminal/OutputProtocol.ts`).
- Child environment clears `TMUX`, `TMUX_PANE`, `STY`, `ZELLIJ_*`
  (`Manager.ts:134`).
- Host trouble: PSI memory, CPU (avg60) and IO, plus disk, sampled every 5 s
  only while a client watches; leave a level only below 40% of where it was
  entered; names the top three agents; force stop
  (`resourceTelemetry/HostResources.ts`).
- Single server per data directory by an exclusive SQLite transaction the OS
  releases on any exit (`serverOwnership.ts:175`). Heartbeat frame every 20 s
  (`socketHeartbeat.ts`).

## Connection

- No hub. One HTTP plus WebSocket connection from the client to each machine's
  own server (`docs/internals/05_remote.md`).
- Routes are hints, ranked loopback, LAN, tailnet, public, SSH, relay; the
  client checks the route answers as the expected machine before sending a
  credential.
- Pairing codes (12 characters, 5 minutes), sessions of 30 days, access tokens
  of 1 hour, single-use WebSocket tickets of 5 minutes, a scope checked on
  every method (`apps/server/src/auth/*`).
- SSH route: installs the runtime remotely, starts or reuses a server,
  forwards a port, and stops the server only if it started it
  (`packages/ssh/src/tunnel.ts`).
- Reconnect (`packages/client-runtime/src/connection/supervisor.ts`): one
  owner of retries; jittered backoff 1 s to 5 min, reset after 30 s up; probe
  before reconnecting because "OS offline reports are often wrong"; a socket
  silent for 2.5 s while HTTP answers is dead; resume by sequence with
  snapshot fallback; mutations never replayed.

## Data model

- Commands go to an orchestrator that decides events without I/O; events,
  projections, receipts and an outbox commit in one SQLite transaction; a
  worker runs side effects afterwards (`docs/internals/01_architecture.md`).
- Entities: thread, run (one per user message), attempt, execution node,
  provider session, provider thread, provider turn, runtime request, message,
  turn item, checkpoint (`packages/contracts/src/orchestrationV2.ts`).
- About 25 turn item kinds (same file, lines 1996-2238).
- Adapter events carry whole entity snapshots, not deltas
  (`packages/provider-core/src/server/ProviderAdapter.ts:101-252`).
- Thread stream: snapshot, then events with a sequence; replay when at most
  128 events and 1 MB are missing, else a new snapshot
  (`apps/server/src/ws.ts:953`, `ThreadStream.ts`).
- Text coalescing in layers: adapter 50 ms, optional paragraph mode, commit
  batching, live socket 50 ms keeping the latest per item.
- Queued messages are runs with status `queued`
  (`orchestration-v2/Orchestrator.ts:8544`).
- Event log pruned after a day; projections kept
  (`ProjectionMaintenance.ts:55`).

## Chat interface

See [Chat interface](04-chat-ui.md) for what Papaya takes. In T3: React, a
virtualized list (LegendList), Tiptap composer, zustand stores, a separate
React Native phone app. Sidebar sections are Pinned, Active, Snoozed, Settled.
Finished turns fold under "Worked for {duration}".

## Agent to agent

See [Agent to agent](05-agent-to-agent.md). Source:
`apps/server/src/mcp/*`, `apps/server/src/peer/*`,
`packages/provider-core/src/server/orchestrationInstructions.ts`,
`apps/server/src/cli/thread.ts`.

## Git and the rest

- Checkpoints as commits under `refs/t3/...` made through a temporary index
  (`checkpointing/CheckpointStore.ts`, `vcs/GitVcsDriver.ts`).
- Revert with `git restore --source`, `git clean -fd`, `git reset`.
- Worktrees with `git worktree add`, setup and settle scripts from `t3.json`,
  opt-in cleanup.
- Import of terminal-started sessions by scanning
  `<config dir>/projects/*/*.jsonl`, reading the first 32 KB of each
  (`project/AgentSessionScanner.ts`, `AgentSessionImporter.ts`).
- Usage limits from `rate_limit_event` frames and a usage control request
  (`provider/claudeUsageLimits.ts`).
- Titles from `claude -p --output-format json --json-schema ... --tools ""
  --no-session-persistence` (`textGeneration/ClaudeTextGeneration.ts:336`).
- Not taken: workflows engine, triage, issue trackers, eight source-control
  hosts, guest links, managed policy, the hosted relay, browser import.

## Where Papaya deliberately differs

| T3 Code | Papaya |
|---|---|
| A full server on every machine | One hub; a runner per thread on the machine |
| Agents die with the server and are resumed | Agents outlive the hub and the connection |
| Node Agent SDK | The CLI's JSON stream, driven from Go |
| Events, projections, outbox, attempts, nodes | Runner log as truth; a few SQLite tables as its replay |
| Many short threads that settle | A few named long-lived agents, plus tasks |
| Agent-to-agent by thread id, no loop limits | By agent name, with hop and rate guards |
| Pairing codes, tokens, OAuth, relay | Tailnet identity |
