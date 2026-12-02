# 6. Machines and sessions

## 6.1 Machines

Nothing changes in how machines are found, trusted and reached: tailnet peers
plus configured hosts, Tailscale SSH or Papaya's key, pinned host keys, the
join script, per-machine team permissions.

New per machine, kept by the hub:

- **Runner**: installed version, platform, last upload.
- **Agents found**: `claude` path and version, `codex` path and version, read
  by one probe command when the machine is first used and on demand. The probe
  never starts a session.
- **Accounts**: the Claude config directories in use (see 6.3).
- **Health**: pressure and disk readings while someone is looking (see 6.6).

The sidebar groups threads by machine (see [Chat interface](04-chat-ui.md)).
A machine that cannot be reached greys its threads and shows since when;
cached timelines stay readable.

## 6.2 Starting a session

Papaya chooses the session id. This is the one idea that changes the most for
the least work.

1. On a thread's first message the hub generates a uuid, stores it as
   `native_session_id`, and launches with `--session-id <uuid>`.
2. Once the first turn has been stored, `native_opened = 1`. Every later
   launch uses `--resume <uuid>`.
3. The choice between the two comes from the stored flag, never from whether
   a process is currently alive. T3 learned this the hard way: after an idle
   close the in-memory state is gone, and launching with `--session-id` for a
   session that already has a transcript fails with "already in use".
4. If Claude answers `No conversation found with session ID`, the thread shows
   an error with two choices: "start a fresh session with this history as
   context" or "leave it". Papaya never silently continues in an empty
   session.

### Environment

The runner starts the agent with the user's login environment, then:

- **Removes** variables that would make the new agent think it is inside
  another one: `CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`, `CLAUDE_CODE_ENTRYPOINT`
  (reset to `papaya`), `CLAUDE_CODE_MESSAGING_SOCKET`, `CLAUDE_PID`, and the
  terminal multiplexer ones `TMUX`, `TMUX_PANE`, `STY`, `ZELLIJ*`.
- **Sets** `CLAUDE_CONFIG_DIR` when the thread uses a non-default account,
  and `LANG` to a UTF-8 locale when empty (Tailscale SSH gives a bare
  environment; Papaya already handles this for tmux).
- **Does the `cd` in the launch shell**, not in the runner, so a hung mount
  cannot freeze the runner.

How the login environment is obtained (PATH for `claude` installed under
`~/.local/bin` or nvm) is a known trap over non-interactive SSH. The runner is
started through the user's login shell: `$SHELL -lc 'exec papaya-runner ...'`.

### Startup deadlines

T3 found the SDK leaves boot unbounded and that it "takes about a minute on a
host with CPUs 12x oversubscribed". Papaya uses: 5 minutes for the agent to
answer `initialize`, 90 seconds for MCP registration. Past either, the run
fails with a message that says which step, and the stderr tail.

## 6.3 Accounts

Alex runs more than one Claude account (see the `claude-accounts` note).

- An account is a label plus a config directory on a machine: `default` is
  `~/.claude`, others are paths such as `~/.claude-profiles/account2`.
- A thread is tied to one account. Its transcript lives under that directory,
  so it can only resume there. Switching a thread's account is not offered;
  "continue in another account" starts a new session with the history as
  context (later).
- The account is set with `CLAUDE_CONFIG_DIR`, never by changing `HOME`:
  changing `HOME` hides macOS Keychain credentials.
- Usage limits are per account, so the limits display is too.

## 6.4 Bringing existing sessions in

This is what lets the move to chat happen without losing the conversations
that already exist in terminal tabs.

**Scan.** One command over SSH lists the newest transcripts under each
account's `projects/*/` and prints the first 32 KB of each. From that the hub
reads `sessionId`, `cwd` and the generated title, without parsing the rest.

**Offer.** The new-thread screen for a machine shows "Recent Claude sessions":
title, folder, last activity, size. Sessions that already belong to a thread
are marked.

**Import.** Creating a thread from a session sets `native_session_id` to its
id and `native_opened = 1`, with a deterministic thread id so importing twice
does nothing. The user and assistant text is read from the transcript to fill
the timeline; tool calls are imported as plain `tool` items with their names
only. From the next message on, the thread is a normal chat thread resuming
the real session.

**The live-session guard.** A session that is still open in a terminal must
not be resumed: two writers on one transcript lose messages. Before import the
hub checks for a running `claude` process whose session matches (by scanning
process arguments and open files on that machine). If one is found the screen
says so and offers: "close it in the terminal first" or "fork" (start a new
session from that history with `--resume <id> --fork-session`).

**Terminal tab to chat.** For a tab like `Henry` today, the path is: find the
session id the tab is using, ask the person to exit Claude in the tab (or do
it on their word), import, and give the thread the same name. The agent keeps
its name, memory and context; only the interface changes.

## 6.5 Keeping sessions alive, and closing them

| Situation | What happens |
|---|---|
| Browser closed | Nothing. The runner and agent continue. |
| Hub restarts | On start, `papaya-runner list` on each machine; live runners are reattached from `runner_seq`. |
| SSH drops | Reattach with backoff 1 s to 30 s (the pool's current behaviour). |
| Turn ended, nobody around | After the idle time (default 10 min; T3 uses 2 min) the runner closes the agent and exits. Next message resumes. |
| Background task or scheduled wakeup pending | Never idle-closed. |
| Permission request pending | Never idle-closed. It waits for a person, and notifies. |
| Machine reboots | Threads show `stopped`. Timeline intact. Next message resumes. A turn that was running is marked interrupted; it is not replayed automatically. |
| CLI updated on the machine while a session runs | The runner records the binary's real path and notices it changed; the next turn restarts on the new binary with resume. |

Idle close exists because each idle `claude` process holds a few hundred MB.
On the 2-core HP box and the client VPS that matters. The default is longer
than T3's because resuming costs a cold prompt cache.

## 6.6 Resource control

On Linux machines with a systemd user manager (HP, omarchy, omarchy2,
suite-do, campestre-vps as applicable):

- Each agent runs in its own scope inside `papaya-agents.slice`:
  `systemd-run --user --scope --slice=papaya-agents.slice --unit=papaya-<thread8>`.
- The slice has `CPUWeight=10`, `IOWeight=10`, and `MemoryMax` of total RAM
  minus a reserve (default 2 GB on small machines, 4 GB on large). Without
  swap, `MemoryHigh` is left unlimited: T3 found it stalls every agent and
  never reaches the kill.
- The agent's `oom_score_adj` is raised so it dies before sshd, tailscaled or
  anything that serves users.
- **Force stop** writes `1` to the scope's `cgroup.kill`, which ends the whole
  tree at once, including children that detached themselves.
- Linger must be enabled for the user (`loginctl enable-linger`) or scopes die
  at logout. The machine setup screen checks this and shows the command.

On macOS there are no cgroups: the agent runs in its own process group, force
stop kills the group, and there are no limits.

**Host trouble notice.** While a browser is watching a machine, the hub
samples every 5 s: memory, CPU and IO pressure from `/proc/pressure/*`, the
slice's own memory pressure, and free disk. With hysteresis (leave a level
only below 40% of where it was entered), it shows one notice per machine,
"Memory is slowing agents down" / "Almost out of disk" / "Machine overloaded",
naming the three heaviest agents with a Force stop button on each.

This directly addresses the morning omarchy dropped off the network with no
way to see why.

## 6.7 Connection and reconnect in the browser

One owner of reconnection per page (today the terminal component reconnects
on its own; chat adds a second socket, so this moves into one module):

- Backoff with jitter from 1 s to a cap, reset only after the socket has
  stayed up 30 s.
- On wake, focus or a network change: **probe first**. Send a ping on the
  existing socket and reconnect only if it goes unanswered (3 s on LAN, 15 s
  over a relayed tailnet path). Browser "offline" events are unreliable.
- **Silent socket**: if an HTTP request to the hub succeeds while the socket
  has been silent for 2.5 s after a ping, the socket is dead. This is the
  phone-in-pocket case.
- On reconnect, resubscribe with the last sequence per thread; the hub replays
  or snapshots.
- The interface always says which it is: live, reconnecting, or showing cached
  data from a given time. Cached data never looks live.

## 6.8 What a thread is, for a person

T3 treats threads as many short tasks that settle and leave the sidebar.
Alex's use is different: a few long-lived named agents (Henry, Boxly, Kiru)
plus occasional short tasks. Papaya supports both with one object:

- A thread with a **name** is an agent. It is pinned, addressable by other
  agents, and never auto-settles. Its conversation runs for weeks with
  compaction.
- A thread without a name is a task. It can be settled (hidden from the active
  list) by hand or after a week idle.
