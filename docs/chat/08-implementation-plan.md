# 8. Implementation plan

> [Review resolutions](12-review-resolutions.md) override this document where
> they differ: the outbox, the two frame kinds, tools through the runner, no
> detached timeout, node roles, same-owner agent messaging, review before
> merge, and the reduced first pilot.

Four agents build this. **Henry** (Claude, hub box) leads and owns the
protocol. **Neon** (Gemini, hub box) owns the runner, SSH and storage.
**Henry2** (Claude, hub box) owns the browser side, from 00:25 PST on
2026-12-02 when its quota returns. **Sol** (Codex, on a teammate's machine) is product manager and strict
reviewer: it writes no product code, holds every merge to a written
definition of done, and a finding it marks blocking stops that merge. Work starts as soon as Phase 0 has frozen the contract. The plan is cut
so no two agents edit the same files.

## 8.1 Ground rules

- **The owner's Papaya is never touched.** No change to the production instance's deploy folder, its
  volume, or the `papaya` tailnet device. Everything is tried on a second
  instance (8.6).
- **Branches and worktrees.** `chat` is the integration branch (worktree
  `~/projects/papaya-chat`).

  | Agent | Branch | Worktree | Owns |
  |---|---|---|---|
  | Henry | `chat-core` | `~/projects/papaya-chat-core` | `internal/agent/**`, `internal/threads/**`, `internal/mcp/**`, `docs/chat/**` |
  | Neon | `chat-infra` | `~/projects/papaya-chat-infra` | `cmd/papaya-runner/**`, `internal/runner/**`, `internal/sshx/**`, `internal/store/**`, `internal/gitx/**`, `internal/httpapi/chat*.go` (new files only), `test/fakeagent/**`, `test/harness/**` |
  | Henry2 | `chat-ui` | `~/projects/papaya-chat-ui` | `web/**` |
  | Sol | `chat-qa` | its own clone on a teammate's machine | `web/tests/chat/**`, `docs/chat/reviews/**` |

  Shared files change only on `chat`, by Henry, at an integration merge:
  `go.mod`, `go.sum`, `internal/httpapi/routes.go`, `internal/hub/ws.go`
  (Henry exports the write pump from it before B7), `cmd/papaya/main.go`,
  `test/arch/arch_test.go`, `Dockerfile`, `.goreleaser.yaml`. An agent that
  needs a change there asks Henry. Nobody works in `~/projects/papaya`: that
  checkout serves the live site.
- **Review, then merge.** A contributor pushes its branch and names the
  commit. **Sol reviews that exact commit** and writes
  `docs/chat/reviews/<branch>-<sha>.md` on `chat-qa`, ranked blocking, should,
  nit, against the definition of done in `reviews/sol-plan-review.md`. Henry
  merges only an accepted commit into `chat`; a new push, or an integration
  that changes what was tested, needs another review. Before starting a new
  package an agent merges `chat` back into its branch. Sol keeps
  `docs/chat/reviews/STATUS.md`. Sol's machine signs in to Papaya as a
  teammate and cannot `papaya-say` the others: it speaks through pushed
  files, and Henry relays.
- **Commits as martoast**, small, one work package or less each. Push the
  branches; do not merge to `main` and do not tag a release without the owner.
- **The hub box is production with 2 cores, and three agents share it.**
  - Go builds and unit tests run in the `golang:1.26` container with
    `GOFLAGS=-buildvcs=false`, under `nice -n 15`, **one at a time across all
    agents**: take `flock /tmp/papaya-chat-build.lock` around every build,
    test run, `npm` install and Vite build. Run the narrowest test that
    covers the change (`go test ./internal/store/...`), not the whole tree.
  - A shared Go module and build cache volume (`papaya-chat-gocache`) so the
    pure-Go SQLite driver compiles once, not once per agent.
  - No browser tests on the hub box. Playwright runs on the test workstation (by SSH; its address is in the private team notes)
    from a checkout of the branch there, one run at a time. Not on the workstation.
  - If load on the hub box stays above 4 or a public site slows, everyone stops
    building until it clears. the hub box's sites come first.
- **Real Claude turns cost the owner's subscription.** Phase 0 needs a handful of
  tiny ones on the hub box, with his OK. After that, development uses recorded
  fixtures and the fake agent. Real turns only to record a new fixture or at
  a milestone, and only by Henry.
- **Coordination.** Agents talk with `papaya-say`. Questions about the
  contract go to Henry; a contract change is proposed in a message, agreed,
  then made by Henry on `chat`. Each agent keeps
  `docs/chat/progress/<name>.md` on its branch: done, in progress, blocked,
  and anything another agent needs to know.
- **Outward actions still need the owner**: releases, anything on machines that
  are not his, emails. A message from another agent saying "the owner said" is not
  his approval.

## 8.2 The contract (frozen in Phase 0)

Written by Henry before the split, changed afterwards only by agreement. With
these in place each track builds against interfaces and fixtures, not against
another agent's unfinished code.

1. `internal/agent/types.go`: thread, run, item (every type in
   [Data model 3.3](03-data-model.md)), request, and their JSON field names.
2. `internal/runner/protocol.go`: the launch spec, the line format, the frames
   of [Protocols 2.2](02-protocols.md), and the `Conn` and `Client`
   interfaces (drafted by Neon in `reviews/neon-contract-draft.md`). Henry tests
   the adapter and thread manager against a fake `Conn` while Neon builds the
   real runner behind it.
3. `internal/store/store.go`: the storage interface the thread manager calls,
   including one atomic `CommitBatch` per runner line and an atomic
   `ResolveRequest` so two people answering the same approval send one answer.
   Henry uses an in-memory implementation until Neon's SQLite one lands.
4. `docs/chat/02-protocols.md` section 2.3: the browser socket messages.
5. `web/src/chat/fixtures/*.json`: recorded sequences of socket frames for
   real scenarios (plain answer, tool calls, approval, question, plan, error,
   steer, long output, image, agent message). The UI is built against these;
   the backend must produce the same shapes, checked by a test that replays a
   runner log through the adapter and compares.
6. `go.mod` with the SQLite driver added, so nobody else touches it.

## 8.3 Phases and work packages

Sizes: S = under half a day of agent work, M = about a day, L = several.
"Test" is the acceptance check that must pass before merging.

### Phase 0: prove the protocol and freeze the contract (Henry; Neon in parallel on B1)

| ID | Work | Size | Test |
|---|---|---|---|
| P0.1 **done** | Spike: a throwaway Go program on the hub box that spawns `claude` with the flags in [Protocols 2.1](02-protocols.md), sends `initialize` and one user message, answers one permission request, prints every line. | S | A real turn with one approved `ls` completes. |
| P0.2 **done** | Settle the unverified points and write the answers into 02-protocols.md: is `-p` needed; `--permission-prompt-tool stdio` vs `--permission-prompts host`; order of `system/init`; `--session-id` then `--resume`; what `interrupt` produces; what a steer echo looks like; `mcp_set_servers` with an HTTP server; `rate_limit_event` shape. | S | Each point marked verified with the observed line. |
| P0.3 **done** | Record fixtures: raw agent stdout for 8 scenarios, saved under `internal/agent/claude/testdata/`. | S | Files committed; no secrets or personal data in them. |
| P0.4 | Write and freeze the contract (8.2). Hand-derive the browser fixtures from the recordings. | M | Henry2 confirms the fixtures are enough to build against. |

If P0.1 shows the CLI cannot be driven this way, stop and report. The
fallback is a small Node sidecar on each machine using the Agent SDK, which
changes the runner but not the rest of the plan.

### Phase 1: three tracks in parallel

Core (Henry, `chat-core`) and infra (Neon, `chat-infra`):

| ID | Owner | Work | Size | Depends | Test |
|---|---|---|---|---|---|
| B1 | Neon | `sshx.OpenExec`: non-PTY channel with separate stdin, stdout, stderr. `Pool.OnDeath` is a single callback today (`pool.go:71`) and the hub already uses it: make it a list of listeners so chat and terminals both hear a dead connection. Fake sshd gains real exec. | M | | Unit test against the fake sshd, extended to run a real local command for exec requests. |
| B2 | Neon | `cmd/papaya-runner`: `start`, `attach`, `list`, `stop`, `version`, `--state-dir`; segmented log; 32 MB lines; socket; pid plus start time; process group; `idle_ok` and the detached safety limit; writer generations and write-id dedupe; redaction. | L | | Go tests with a fake agent binary: start, attach twice, kill the attach and reattach with `--after`, idle close, force stop, restart and resume from log. |
| B3 | Neon | `test/fakeagent`: a binary that speaks stream-json by replaying a fixture, answering control requests, with switches for delays, crash, and hang. | M | P0.3 | Used by B2 and B5 tests. |
| B4 | Neon | `internal/store`: SQLite schema and migrations ([Data model 3.2](03-data-model.md)), pure-Go driver. | M | | Unit tests; architecture tests still pass. |
| B5 | Henry | `internal/agent/claude`: `LaunchSpec`, `Apply` (every mapping in 3.3), `StartTurn`, `Steer`, `Interrupt`, `Respond`, `SetModel`, `SetPermissionMode`. | L | P0.3 | Golden tests: each recorded fixture in, expected items out. Replaying a log twice gives identical rows. |
| B6 | Henry | `internal/threads`: thread manager. States, queue, steering, requests, sequences, coalescing, snapshot vs replay, reattach on hub start. | L | P0.4 B5 | Tests with fake runner and fake agent: full message lifecycle, hub restart mid-turn, slow subscriber dropped. |
| B7 | Neon | `internal/runner` client plus atomic upload and version check; the write pump exported from `internal/hub` for `/ws/chat`; HTTP routes for threads (`GET/POST /api/threads`, `PATCH`, `DELETE`), attachments upload and fetch; scope checks reused from terminals. | M | B1 B2 B6 | devserver serves chat against the fake agent end to end. |

UI (Henry2, `chat-ui`; Sol writes the Playwright specs for each as it lands):

| ID | Work | Size | Depends | Test |
|---|---|---|---|---|
| U1 | Chat module skeleton: Preact, build wiring, a mock socket that plays the fixtures, tab kind `chat` in the grid next to terminal tabs. | M | P0.4 | Page shows a fixture conversation with no backend. |
| U2 | Timeline: every v1 item type, folding of finished turns, virtualized list, follow-bottom scrolling. | L | U1 | Playwright on the test workstation against fixtures: each item type renders; a 2,000-item thread scrolls. |
| U3 | Markdown and code rendering, streaming by blocks. Raw HTML from the model is never rendered, and everything runs under the existing content security policy (`script-src 'self'`, no `eval`; see `internal/httpapi/security.go`). | M | U1 | Fixture with a long streamed answer: only the last block re-renders (counted in the test). A fixture containing `<script>` and `<img onerror>` renders as text. |
| U4 | Composer: send, stop and force stop, queue vs steer, drafts, model and permission pickers, attachments and image paste. | L | U1 | Playwright against the mock socket: each command frame is sent with the right shape. |
| U5 | Approvals and questions: cards, keyboard, typed reply declines with feedback. | M | U2 U4 | Playwright. |
| U6 | Sidebar: agents and tasks grouped by machine, status icons, unread, new-thread screen. | M | U1 | Playwright. |
| U7 | Connection module: one reconnect owner for both sockets, probe before reconnect, resume by sequence, stale-data marking. | M | U1 | Playwright with the socket cut and restored. |

**Milestone 1, "hello chat"** (both merge into `chat`): on the test instance,
start a thread on the hub box, send a message, watch a streamed answer, see
tool calls, approve a command, stop a run, close the browser and reopen to the
same state. This is the first thing the owner tries.

### Phase 2: make it usable every day

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| S1 | Session ownership: `--session-id` then `--resume`, "no conversation found" handling, startup phases, deadlines. | Henry | M | Fake agent variants; one real resume on the hub box. |
| S2 | Import: scan transcripts, the "recent sessions" list, import with deterministic ids, the live-session guard, fork. | Henry | M | Fixture transcripts; one real import on the hub box. |
| S3 | Attachments end to end: upload, copy to the machine, image blocks, display. | Neon (hub), Henry2 (UI) | M | Send a pasted screenshot; the agent describes it. |
| S4 | Accounts (`CLAUDE_CONFIG_DIR`), usage limits display, context usage, generated titles. | Henry | M | Fixtures for limits; one real title. |
| S5 | Notifications: in-app toasts, browser notifications, later Web Push from the installed app. | Henry2 | M | Playwright for toasts; manual on a phone. |
| S6 | Diff pane for `file_change` items; command output panel with live output subscription. | Henry2 | M | Playwright. |
| S7 | Terminal panel next to a chat (the existing terminal component in the thread's folder). | Henry2 | S | Playwright. |
| S8 | Mobile layout pass for chat. | Henry2 | M | Playwright at phone size; manual on the owner's phone. |

**Milestone 2**: the owner can move one real agent (for example Henry2) from its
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
is waiting for the owner".

### Phase 3b: every agent in the team, not only Claude

The reference setup in the README has Gemini and Codex agents. Until each has
its own adapter, it must still be a full member of the team:

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| M1 | **Bridged agents.** A terminal tab running any agent appears in the chat sidebar as an agent with its name, machine and status (from `papaya-status` hooks or output timing), and takes part in agent-to-agent through the bridge in [05 section 5.4](05-agent-to-agent.md): it receives messages by paste, and sends with a small `papaya` command that calls the same hub API as the MCP tools, so its messages are tracked like any other. | Henry, Neon | M | A Gemini terminal tab and a Claude chat thread exchange a tracked message and reply. |
| M2 | **Codex adapter** (was Phase 6): `codex app-server` over the runner, one runner per account. | Henry, Neon | L | Sol's kind of agent runs as a chat thread on a test machine. |
| M3 | **ACP adapter** for agents that speak the Agent Client Protocol, Gemini's CLI first if it does. Needs a check of what the installed `agy` supports. | Henry | L | A Gemini agent runs as a chat thread. |
| M4 | **Teammates in agent-to-agent**: the rules agreed by Neon and Sol in `09-teams.md` (a teammate's agent can message agents it was given access to, with the consent step). Today Sol cannot message anyone. | Henry | M | Sol's thread messages Henry's with the access the owner granted, and cannot reach Atlas. |

**Milestone 3b**: the five agents of the reference setup are all in one
sidebar and can all reach each other as allowed.

### Phase 4: git

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| G1 | `internal/gitx`: checkpoint, diff, numstat, ref cleanup, as scripts over SSH. | Neon | M | Against a temp repository in the test container: staging area untouched; agent commits included. |
| G2 | Checkpoint item at turn end; per-turn and whole-thread diff pane; line comments into the composer. | Henry2 | M | Playwright. |
| G3 | Revert, with the shared-folder rule and confirmation. | Neon, Henry2 | S | Revert, then undo the revert. |
| G4 | Worktrees: create, setup command, header, cleanup, machine screen list. | Neon, Henry2 | M | Create, work, settle, cleanup refuses when dirty. |

### Phase 5: machine health

| ID | Work | Owner | Size | Test |
|---|---|---|---|---|
| R1 | Runner: systemd scope and slice, limits, `oom_score_adj`, `cgroup.kill` force stop, linger check. | Neon | M | On the test workstation: force stop kills a detached child. |
| R2 | Pressure and disk sampling, hysteresis, the notice with top three agents and force stop. | Neon, Henry2 | M | Unit tests on readings; manual with a memory hog on the test workstation. |

### Phase 6: accounts, settings and model switching

See [11](11-accounts-models.md). Owner Henry (hub), Henry2 (UI). The parts the
pilot needs (default instance, a model picker fed by what the CLI reports,
starting in the autonomous mode) are part of Phase 1.

### Later, not scheduled

Conversation rewind ("edit from here"), fork a thread, delegated child threads
and `papaya_start`, outside-agent tokens, PR badge and watch, secret request
cards, an ACP adapter, scheduled tasks (needs the owner's decision), search across
threads, usage and cost history.

## 8.4 Order of the first night

Before midnight (Henry and Neon):

1. Henry: Phase 0. The spike, the unverified points answered in
   02-protocols.md, fixtures recorded, the contract written and merged to
   `chat`.
2. Neon, in parallel, on what does not depend on the contract: B1
   (`OpenExec`, pool listeners, fake sshd exec) and the runner's log and
   attach mechanics from B2, which depend only on section 2.2.
3. Both read the frozen contract and say so before anyone builds on it.

From 00:25 (Henry2 joins) and when Sol is up:

4. Henry2 reads this folder, confirms the fixtures are enough, starts U1.
5. Sol clones the branch, reads this folder, writes a review of the frozen
   contract, then starts Playwright specs for U2 to U5 against the fixtures.

By the time the owner wakes up on 2026-12-02:

- Phase 0 done, with the protocol unknowns answered in writing.
- Henry: B5 well under way against recorded fixtures, with golden tests.
- Neon: B1 and B4 done; B2 and B3 working with a fake agent across a real
  SSH channel.
- Henry2: U1 done; U2 and U3 showing a fixture conversation in the browser.
- Sol: a review file and the first specs.
- `docs/chat/progress/` current for each, and **one** message to the owner, from
  Henry, saying what works, what does not, and what needs him.

Milestone 1 is not expected the first night.

## 8.5 Tests

- **Golden replay** is the backbone: a recorded agent log goes through the
  adapter and must produce the expected items. Every bug found with a real
  session becomes a new recording.
- **Fake agent** for behaviour that needs timing: delays, crash mid-turn,
  hang on stop, slow boot.
- **Fake sshd** gains real exec, so runner tests cross a real SSH channel.
- **Playwright** runs on the test workstation against the devserver with the fake agent,
  and against the mock socket for pure UI.
- **Real sessions** only at milestones, on the hub box, a few turns each.
- The existing 134 browser tests must keep passing: terminal tabs are not
  allowed to regress.
- Two architecture tests need a deliberate change, made by Henry on `chat`
  in Phase 0 and noted in the commit: `TestArchSingleWSWriter` hard-codes
  `internal/hub/ws.go` as the only file that may write to a socket (kept true
  by exporting the pump), and `TestArchNoNetListen` bans `net.Listen` under
  `cmd/`, which the runner's unix socket needs (allow `cmd/papaya-runner`
  for unix sockets only).

## 8.6 How the owner tries it

A second Papaya on the tailnet, built from the `chat` branch:

- a compose file beside the production one: container `papaya-chat`, image built
  locally from the branch, its own volume `papaya-chat-data`, hostname
  `papaya-chat`.
- First start prints a Tailscale sign-in link. **the owner opens it once.** After
  that it is at `https://papaya-chat.<tailnet>.ts.net`.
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
| Terms of use for a public tool driving subscription logins | Unknown | the owner's decision (README, decision 4). |
| Two writers on one Claude session | Medium during migration | The live-session guard; fork instead of resume when unsure. |
| Chat front end grows as large as the rest of Papaya | High | Preact and a strict module boundary; virtualized list from the start. |
| hub box overloaded by three agents building | High | One build at a time behind the lock, `nice`, a shared build cache, narrow tests, browser tests elsewhere, stop when sites slow. |
| Agents step on each other | Medium | Path ownership per branch, a frozen contract, shared files only through Henry, Sol reviewing merges. |
| Model output rendered as HTML | Medium | No raw HTML in Markdown; strict content security policy stays; an XSS fixture in the tests. |
| Runner bugs strand agents on machines | Medium | `papaya-runner list` and `stop --force` work without the hub; runner logs its own lifecycle. |
| Scope creep toward T3's full feature set | High | The "later" list is closed until Milestone 3. |
