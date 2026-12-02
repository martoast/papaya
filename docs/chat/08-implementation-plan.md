# 8. Implementation plan

Two agents build this: **Henry** and **Henry2**, both on the HP box, starting
2026-12-02 00:25 PST when Henry2's quota returns. The plan is cut so the two
never edit the same files, with one contract between them that is frozen
first.

## 8.1 Ground rules

- **Alex's Papaya is never touched.** No change to `~/deploy/papaya`, its
  volume, or the `papaya` tailnet device. Everything is tried on a second
  instance (8.6).
- **Branches.** `chat` is the integration branch (worktree
  `~/projects/papaya-chat`). Henry works on `chat-backend` in
  `~/projects/papaya-chat-be`; Henry2 on `chat-ui` in
  `~/projects/papaya-chat-ui`. Each merges into `chat` at the end of a work
  package, after its tests pass. Nobody works in `~/projects/papaya`: that
  checkout serves the live site.
- **Commits as martoast**, small, one work package or less each. Push the
  branches; do not merge to `main` and do not tag a release without Alex.
- **The HP box is production with 2 cores.**
  - Go builds and unit tests run in the `golang:1.26` container with
    `GOFLAGS=-buildvcs=false`, under `nice -n 15`, **one at a time across both
    agents**: take `flock ~/deploy/.papaya-chat-build.lock` around every build
    or test run.
  - No browser tests on HP. Playwright runs on omarchy2 (`ssh alex@omarchy2`),
    from a checkout of the branch there. Not on omarchy.
  - `npm` installs and Vite builds also take the lock.
- **Real Claude turns cost Alex's subscription.** Phase 0 needs a handful of
  tiny ones on the HP box, with his OK. After that, development uses recorded
  fixtures and the fake agent. Real turns only to record a new fixture.
- **Coordination.** Henry and Henry2 talk with `papaya-say`. Questions about
  the contract go to Henry. Each agent keeps a short log in
  `docs/chat/progress/<name>.md` on its branch: done, in progress, blocked.
- **Outward actions still need Alex**: releases, anything on other people's
  machines, emails.

## 8.2 The contract (frozen in Phase 0)

Three files, written by Henry before the split, changed afterwards only by
agreement:

1. `internal/agent/types.go`: thread, run, item (every type in
   [Data model 3.3](03-data-model.md)), request, and their JSON field names.
2. `docs/chat/02-protocols.md` section 2.3: the browser socket messages.
3. `web/src/chat/fixtures/*.json`: recorded sequences of socket frames for
   real scenarios (plain answer, tool calls, approval, question, error, steer,
   long output, image). The UI is built against these; the backend must
   produce the same shapes, checked by a test that replays a runner log
   through the adapter and compares.

## 8.3 Phases and work packages

Sizes: S = under half a day of agent work, M = about a day, L = several.
"Test" is the acceptance check that must pass before merging.

### Phase 0: prove the protocol (Henry, first hours)

| ID | Work | Size | Test |
|---|---|---|---|
| P0.1 | Spike: a throwaway Go program on HP that spawns `claude` with the flags in [Protocols 2.1](02-protocols.md), sends `initialize` and one user message, answers one permission request, prints every line. | S | A real turn with one approved `ls` completes. |
| P0.2 | Settle the unverified points and write the answers into 02-protocols.md: is `-p` needed; `--permission-prompt-tool stdio` vs `--permission-prompts host`; order of `system/init`; `--session-id` then `--resume`; what `interrupt` produces; what a steer echo looks like; `mcp_set_servers` with an HTTP server; `rate_limit_event` shape. | S | Each point marked verified with the observed line. |
| P0.3 | Record fixtures: raw agent stdout for 8 scenarios, saved under `internal/agent/claude/testdata/`. | S | Files committed; no secrets or personal data in them. |
| P0.4 | Write and freeze the contract (8.2). Hand-derive the browser fixtures from the recordings. | M | Henry2 confirms the fixtures are enough to build against. |

If P0.1 shows the CLI cannot be driven this way, stop and report. The
fallback is a small Node sidecar on each machine using the Agent SDK, which
changes the runner but not the rest of the plan.

### Phase 1: backend core (Henry) and UI core (Henry2), in parallel

Backend, branch `chat-backend`:

| ID | Work | Size | Depends | Test |
|---|---|---|---|---|
| B1 | `sshx.OpenExec`: non-PTY channel with separate stdin, stdout, stderr; tied to the pool and its death detection. | S | | Unit test against the fake sshd, extended to run a real local command for exec requests. |
| B2 | `cmd/papaya-runner`: `start`, `attach`, `list`, `stop`, `version`; log format; socket; pid plus start time; process group; idle close; rotation. | L | | Go tests with a fake agent binary: start, attach twice, kill the attach and reattach with `--after`, idle close, force stop, restart and resume from log. |
| B3 | `test/fakeagent`: a binary that speaks stream-json by replaying a fixture, answering control requests, with switches for delays, crash, and hang. | M | P0.3 | Used by B2 and B5 tests. |
| B4 | `internal/store`: SQLite schema and migrations ([Data model 3.2](03-data-model.md)), pure-Go driver. | M | | Unit tests; architecture tests still pass. |
| B5 | `internal/agent/claude`: `LaunchSpec`, `Apply` (every mapping in 3.3), `StartTurn`, `Steer`, `Interrupt`, `Respond`, `SetModel`, `SetPermissionMode`. | L | P0.3 | Golden tests: each recorded fixture in, expected items out. Replaying a log twice gives identical rows. |
| B6 | `internal/threads`: thread manager. States, queue, steering, requests, sequences, coalescing, snapshot vs replay, reattach on hub start. | L | B4 B5 | Tests with fake runner and fake agent: full message lifecycle, hub restart mid-turn, slow subscriber dropped. |
| B7 | `internal/runner` client plus upload and version check; `/ws/chat`; HTTP routes for threads (`GET/POST /api/threads`, `PATCH`, `DELETE`), attachments upload and fetch; scope checks reused from terminals. | M | B1 B2 B6 | devserver serves chat against the fake agent end to end. |

UI, branch `chat-ui`:

| ID | Work | Size | Depends | Test |
|---|---|---|---|---|
| U1 | Chat module skeleton: Preact, build wiring, a mock socket that plays the fixtures, tab kind `chat` in the grid next to terminal tabs. | M | P0.4 | Page shows a fixture conversation with no backend. |
| U2 | Timeline: every v1 item type, folding of finished turns, virtualized list, follow-bottom scrolling. | L | U1 | Playwright on omarchy2 against fixtures: each item type renders; a 2,000-item thread scrolls. |
| U3 | Markdown and code rendering, streaming by blocks. | M | U1 | Fixture with a long streamed answer: only the last block re-renders (counted in the test). |
| U4 | Composer: send, stop and force stop, queue vs steer, drafts, model and permission pickers, attachments and image paste. | L | U1 | Playwright against the mock socket: each command frame is sent with the right shape. |
| U5 | Approvals and questions: cards, keyboard, typed reply declines with feedback. | M | U2 U4 | Playwright. |
| U6 | Sidebar: agents and tasks grouped by machine, status icons, unread, new-thread screen. | M | U1 | Playwright. |
| U7 | Connection module: one reconnect owner for both sockets, probe before reconnect, resume by sequence, stale-data marking. | M | U1 | Playwright with the socket cut and restored. |

**Milestone 1, "hello chat"** (both merge into `chat`): on the test instance,
start a thread on the HP box, send a message, watch a streamed answer, see
tool calls, approve a command, stop a run, close the browser and reopen to the
same state. This is the first thing Alex tries.

### Phase 2: make it usable every day

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| S1 | Session ownership: `--session-id` then `--resume`, "no conversation found" handling, startup phases, deadlines. | Henry | M | Fake agent variants; one real resume on HP. |
| S2 | Import: scan transcripts, the "recent sessions" list, import with deterministic ids, the live-session guard, fork. | Henry | M | Fixture transcripts; one real import on HP. |
| S3 | Attachments end to end: upload, copy to the machine, image blocks, display. | Henry (hub), Henry2 (UI) | M | Send a pasted screenshot; the agent describes it. |
| S4 | Accounts (`CLAUDE_CONFIG_DIR`), usage limits display, context usage, generated titles. | Henry | M | Fixtures for limits; one real title. |
| S5 | Notifications: in-app toasts, browser notifications, later Web Push from the installed app. | Henry2 | M | Playwright for toasts; manual on a phone. |
| S6 | Diff pane for `file_change` items; command output panel with live output subscription. | Henry2 | M | Playwright. |
| S7 | Terminal panel next to a chat (the existing terminal component in the thread's folder). | Henry2 | S | Playwright. |
| S8 | Mobile layout pass for chat. | Henry2 | M | Playwright at phone size; manual on Alex's phone. |

**Milestone 2**: Alex can move one real agent (for example Henry2) from its
terminal tab into chat by import, and work a day in it.

### Phase 3: agent to agent

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| A1 | `/mcp` endpoint (streamable HTTP), per-thread tokens, injection with `mcp_set_servers`, tailnet source check. | Henry | M | A real Claude session lists the tools. |
| A2 | `agent_messages` store; `papaya_agents`, `papaya_send`, `papaya_reply`, `papaya_read`, `papaya_wait`; wakes; idempotency. | Henry | L | Two fake agents: send, reply, wake; retry with the same key sends once; reply while the sender is busy merges. |
| A3 | Needs-a-human wakes; `papaya_pending`, `papaya_answer` (questions only); `papaya_stop`; levels; hop and rate guards. | Henry | M | An agent cannot answer an approval; hop 3 is refused. |
| A4 | UI: agent messages folded with sender and link; message state; the system-prompt text. | Henry2 | M | Playwright against fixtures. |
| A5 | Bridge to terminal tabs and to `papaya-say`; skill text update. | Henry | S | A terminal tab and a chat thread exchange messages both ways. |

**Milestone 3**: Henry and Henry2, both in chat, complete a small task
together using only the new tools, and one of them correctly reports "Henry2
is waiting for Alex".

### Phase 4: git

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| G1 | `internal/gitx`: checkpoint, diff, numstat, ref cleanup, as scripts over SSH. | Henry | M | Against a temp repository in the test container: staging area untouched; agent commits included. |
| G2 | Checkpoint item at turn end; per-turn and whole-thread diff pane; line comments into the composer. | Henry2 | M | Playwright. |
| G3 | Revert, with the shared-folder rule and confirmation. | both | S | Revert, then undo the revert. |
| G4 | Worktrees: create, setup command, header, cleanup, machine screen list. | both | M | Create, work, settle, cleanup refuses when dirty. |

### Phase 5: machine health

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| R1 | Runner: systemd scope and slice, limits, `oom_score_adj`, `cgroup.kill` force stop, linger check. | Henry | M | On omarchy2: force stop kills a detached child. |
| R2 | Pressure and disk sampling, hysteresis, the notice with top three agents and force stop. | both | M | Unit tests on readings; manual with a memory hog on omarchy2. |

### Phase 6: Codex

One runner per account, the JSON-RPC adapter, generated types, approvals
mapping. Needs Codex installed on a machine first. Size L. Owner Henry.

### Later, not scheduled

Conversation rewind ("edit from here"), fork a thread, delegated child threads
and `papaya_start`, outside-agent tokens, PR badge and watch, secret request
cards, an ACP adapter, scheduled tasks (needs Alex's decision), search across
threads, usage and cost history.

## 8.4 What the first night should produce

By the time Alex wakes up on 2026-12-02:

- Phase 0 done, with the protocol unknowns answered in writing.
- The contract frozen and fixtures committed.
- Henry: B1, B3, B4 done; B2 and B5 under way.
- Henry2: U1 done; U2 and U3 under way, showing a fixture conversation in the
  browser.
- A short status in `docs/chat/progress/` from each, and one message to Alex
  saying what works, what does not, and what needs him.

Milestone 1 is not expected the first night.

## 8.5 Tests

- **Golden replay** is the backbone: a recorded agent log goes through the
  adapter and must produce the expected items. Every bug found with a real
  session becomes a new recording.
- **Fake agent** for behaviour that needs timing: delays, crash mid-turn,
  hang on stop, slow boot.
- **Fake sshd** gains real exec, so runner tests cross a real SSH channel.
- **Playwright** runs on omarchy2 against the devserver with the fake agent,
  and against the mock socket for pure UI.
- **Real sessions** only at milestones, on the HP box, a few turns each.
- The existing 134 browser tests and the architecture tests must keep passing:
  terminal tabs are not allowed to regress.

## 8.6 How Alex tries it

A second Papaya on the tailnet, built from the `chat` branch:

- `~/deploy/papaya-chat/compose.yaml`: container `papaya-chat`, image built
  locally from the branch, its own volume `papaya-chat-data`, hostname
  `papaya-chat`.
- First start prints a Tailscale sign-in link. **Alex opens it once.** After
  that it is at `https://papaya-chat.tail61505e.ts.net`.
- It is set up with the same machines. Runner files and thread state on each
  machine live under `~/.local/state/papaya/` and `~/.local/share/papaya/`,
  which the current Papaya does not use.
- Both instances can attach to the same terminal tabs, as tsterm and Papaya
  did during the last migration.
- Rebuilding it after each merge is Henry's job; it is not wired to the deploy
  webhook.

## 8.7 Risks

| Risk | Likelihood | What we do |
|---|---|---|
| The CLI cannot be driven as assumed (hidden flags, `-p` behaviour) | Low to medium | Phase 0 finds out in the first hours. Fallback: Node sidecar with the SDK. |
| Claude Code changes the stream format | Certain, over time | Tolerant parsing; fixtures per CLI version; version warning in the UI; one adapter package. |
| Terms of use for a public tool driving subscription logins | Unknown | Alex's decision (README, decision 4). |
| Two writers on one Claude session | Medium during migration | The live-session guard; fork instead of resume when unsure. |
| Chat front end grows as large as the rest of Papaya | High | Preact and a strict module boundary; virtualized list from the start. |
| HP box overloaded by two agents building | Medium | The build lock, `nice`, browser tests elsewhere. |
| Runner bugs strand agents on machines | Medium | `papaya-runner list` and `stop --force` work without the hub; runner logs its own lifecycle. |
| Scope creep toward T3's full feature set | High | The "later" list is closed until Milestone 3. |
