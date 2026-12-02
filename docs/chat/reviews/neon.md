# Critical Review of Papaya Chat Plan — Neon

The high-level direction is right: one hub, Papaya's tailnet/SSH/team core, no per-machine Node server. Below are the concrete places where the current design contradicts itself, breaks against existing code, or will bite us in implementation.

## 1. The runner (`01-architecture.md`, `02-protocols.md` §2.2)

Per-thread runner + append-only log is the right durability model (tmux mangles JSON lines with PTY wrapping), but four details need fixing before B2:

- **"Dumb runner" vs. idle-close (`01-architecture.md` L49–50, L93–97):** The runner supposedly "understands almost nothing about the agent's protocol", yet must never idle-close while a permission prompt or background task is pending. Tracking unmatched `can_use_tool` or `task_started` forces Claude-specific (and later Codex-specific) protocol parsing into the runner, defeating "upgrade only the hub". **Fix:** let the hub drive idle-close when attached (`{"k":"stop"}`), and give the runner only a long no-I/O safety timeout (e.g. 60m) when detached — or a hub-sent `{"k":"idle_ok","v":bool}` hint.
- **Multi-attach split-brain (`02-protocols.md` L216–217):** Allowing overlapping `attach` clients and merely "serializing writes" lets two hubs submit the same turn or approval. Use a single-writer generation token (new hub takes over, old attach becomes read-only/closed) or deduplicate `write.id` in the runner.
- **Rotation and large lines (`01-architecture.md` L100–101):** Rotating `events.ndjson` breaks `--after <seq>` unless segments encode their starting sequence (e.g. `events.<firstSeq>.ndjson`) and `attach` scans across segments. Also, tool outputs and base64 images exceed `bufio.Scanner`'s 64 KB limit; both runner and hub need `bufio.Reader` with a generous cap (e.g. 16–32 MB) and explicit oversize handling.
- **Packaging & upload (`01-architecture.md` L56–59, `Dockerfile:28`):** Shipping 4 static Go binaries (linux/darwin × amd64/arm64) adds ~25 MB to the image (`Dockerfile` currently builds only `cmd/papaya` for `TARGETOS/TARGETARCH`). Upload via temp file + atomic `rename` so a Wi-Fi drop never leaves a half-written binary, and add `--state-dir` so test instances don't collide with `~/.local/state/papaya/`.

## 2. Driving `claude` CLI directly from Go (`02-protocols.md` §2.1)

Worth doing to avoid Node on target machines, and Phase 0 is the right gate. Risks missed:

- **MCP token leaks into `events.ndjson` (`02-protocols.md` L106, L213; `05-agent-to-agent.md` L84):** `mcp_set_servers` keeps tokens out of `argv`/`env`, *but* §2.2 logs every `write` as `src:"hub"` in `events.ndjson`, persisting live bearer tokens in plaintext on disk and replaying them to future attaches. Add a `"redact":true` flag on runner `write` frames.
- **`ExitPlanMode` and `bypassPermissions`:** In T3 (`ClaudeAdapterV2.ts:4023, 13774`), `bypassPermissions` requires `--allow-dangerously-skip-permissions`, and `ExitPlanMode` arrives as a `can_use_tool` gate, not just a passive `plan` item (`03-data-model.md` L133). Ignoring it in `can_use_tool` will hang plan mode.
- **`CLAUDE_CODE_ENTRYPOINT=papaya` (`02-protocols.md` L40–41):** Verify in P0.2 that the CLI does not gate any control-protocol behavior on `sdk-ts`.
- **`control_cancel_request` & `pending_permission_requests` (`02-protocols.md` L95, L102):** Mentioned in §2.1 but missing from `03-data-model.md` and `Session`; without handling cancellation/re-hydration on reattach, interrupted approvals leave stuck `waiting` cards.

## 3. Data model & "pure replay" (`03-data-model.md`)

The claim that SQLite is a pure projection of `events.ndjson` (L18–20) is broken in five places:

1. **Queued runs** (`status: queued`) haven't reached the runner yet.
2. **Hub-only metadata:** `owner`, `name`, `title`, `pinned_at`, `settled_at`, `account`, `worktree_path`, `attachments`, `agent_messages`, and `requests.answered_by` never appear in `events.ndjson`.
3. **Git checkpoints** (`07-git.md`) are taken by the hub over SSH, not the runner.
4. **Imported sessions** (`06-machines-sessions.md` L92–97) have no `events.ndjson` for prior history.
5. **Streaming crash hole (`03-data-model.md` L205–208):** Flushing streaming text every 250 ms while advancing `runner_seq` per line means a hub crash mid-stream skips unpersisted `stream_event` deltas on `--after runner_seq`. Advance `runner_seq` only on durable flushes/boundaries.

Also drop `UNIQUE(thread_id, pos)` on `items` (L77): if `pos = run_ordinal * 1e6 + n` shifts after an adapter fix or out-of-band item (steer/checkpoint/interrupt), idempotent upsert-by-`id` fails. Derive `pos` from `(runner_seq * 100 + subIndex)` with a non-unique index. Be explicit: `events.ndjson` is truth for the *agent wire stream* (keeping `claude.Apply` pure); SQLite is truth for *hub state*.

## 4. Agent-to-agent (`05-agent-to-agent.md`)

- **`/mcp` vs. `tsnode.Auth` (`internal/httpapi/routes.go:139`, `internal/tsnode/auth.go:80–107`):** `protected` runs `s.auth.Middleware`, which 403s any tailnet peer whose login/tag isn't in `allowedUsers`/`allowedTags`/`members`. A thread on a tagged server not in `allowedTags` (or a static non-tailnet SSH host) will fail before the bearer token is checked. Mount `/mcp` on `root` with its own bearer-token check + `WhoIs` node check when the thread's machine is on the tailnet.
- **Hop-count reset loophole (L162–163):** `hop + 1` is set "while handling an agent message", but replies return as a **wake** (`origin: wake`). If wakes reset `hop = 0`, two agents can ping-pong until the 10-msg/10-min limiter trips. Wakes must inherit `hop + 1`; only a `human` turn resets `hop = 0`.
- **Implicit reply on turn end (L121–123):** Auto-replying on *any* turn end without `papaya_reply` will send partial/error text if the receiver failed, was interrupted, or ended its turn waiting on a third agent. Auto-reply only on `result.subtype == "success"` with no open outbound `expectReply` messages.
- **Double-notifying the owner:** When B hits an approval, B notifies the owner *and* wakes A (`needs_human`), who may call `papaya_notify_user`. Suppress duplicate agent notifications for an already-notified pending request.
- **Prompt-only permission ceiling (L151–155):** Since `set_permission_mode` works live (`02-protocols.md` L104), enforce the ceiling by downgrading the receiver's mode for that run (or refusing sends from `supervised` to `full`).

## 5. Three-agent work split (Henry, Neon, Henry2)

Phase 1 in `08-implementation-plan.md` overloads Backend (7 packages, 3 L's) vs. UI. Splitting Backend into **Hub Core** and **Infra/Runner/Store** gives three clean, non-overlapping tracks:

- **Henry (Hub Core & Protocol Lead, `chat-backend`):** Phase 0 (CLI spike, fixtures, contract freeze), `internal/agent` + `internal/agent/claude` (B5), `internal/threads` (B6), Phase 2 session/import/accounts (S1, S2, S4), Phase 3 `/mcp` + agent-to-agent (A1–A3, A5).
- **Neon (Runner, SSH, Storage & Ops — track I want to own, `chat-infra`):** `internal/sshx` `OpenExec` + multi-listener `Pool.OnDeath` + `test/harness/sshserver.go` exec (B1), `cmd/papaya-runner` (B2), `test/fakeagent` (B3), `internal/store` SQLite (B4), `internal/runner` client/upload + `httpapi` chat routes & `/ws/chat` wiring (B7), then Phase 4 `internal/gitx` (G1, G3, G4) and Phase 5 systemd scopes & health sampling (R1, R2).
- **Henry2 (UI, `chat-ui`):** `web/src/chat/*`, `web/src/connectivity.js`, `web/src/grid.js`, `web/src/tabs.js`, `web/src/main.js` (U1–U7, S3 UI, S5–S8, A4, G2).

**Freeze in Phase 0 before splitting** (add 2 & 3 to `08-implementation-plan.md` §8.2):
1. `internal/agent/types.go` (shared structs + JSON tags).
2. **`internal/runner/protocol.go`:** `Spec`, `Line`, `Conn` interface so Henry tests `claude` + `threads` against a mock `runner.Conn` while I build `cmd/papaya-runner` and `internal/runner`.
3. **`internal/store/store.go`:** storage interface signatures so `threads` doesn't block on SQLite.
4. `docs/chat/02-protocols.md` §2.3 + `web/src/chat/fixtures/*.json`.
5. **Shared files:** Henry lands `go.mod` additions (pure-Go SQLite) in P0.4; edits to `internal/httpapi/routes.go`, `test/arch/arch_test.go`, and `Dockerfile` happen only on integration merges to `chat`.

## 6. Missing things that will hurt later

1. **Architecture tests will fail immediately (`test/arch/arch_test.go`):**
   - `TestArchSingleWSWriter` (L121–130) hardcodes `internal/hub/ws.go` as the only file allowed to call `WriteMessage`/`WriteJSON`. Export a shared write-pump from `internal/hub/ws.go` for `/ws/chat` or update the test.
   - `TestArchNoNetListen` (L146–156) bans `net.Listen` in `cmd/`, which rejects `cmd/papaya-runner`'s unix socket `runner.sock`.
2. **`sshx.Pool.OnDeath` is a single callback (`internal/sshx/pool.go:71`, `internal/hub/hub.go:83`):** Sharing `Pool` with `threads` will clobber terminal death detection unless `Pool` supports multiple listeners (`AddOnDeath`).
3. **Markdown XSS & strict CSP (`internal/httpapi/security.go:149–159`):** Assistant output can echo untrusted repo content; markdown rendering must disallow raw HTML, and syntax/diff libs must run under `script-src 'self'` with no `eval`.
4. **SQLite concurrency & build cost:** `modernc.org/sqlite` needs `PRAGMA busy_timeout=5000`, `PRAGMA foreign_keys=ON`, and serialized writes (`MaxOpenConns(1)` for writes) to avoid `SQLITE_BUSY`, and its cold build is heavy on 2 cores.
5. **Build lock path (`08-implementation-plan.md` L24):** Put the flock in `/tmp/papaya-chat-build.lock`, not `the deploy folder/.papaya-chat-build.lock`.

---

## 7. Teams & Multiplayer (added at the owner's request)

Papaya's existing Teams implementation ([scope.go](../../internal/httpapi/scope.go), [team.go](../../internal/httpapi/team.go), [store.go](../../internal/setup/store.go), [team_test.go](../../test/team_test.go)) is hub-and-spoke: `RoleAdmin` sees and controls their own tabs plus every `RoleMember`'s tabs; `RoleMember` sees only their own tabs on their assigned `Machines` (locked to that machine's `ssh_user`), and every request re-reads `settings.json` live so revoking a member or machine cuts them off immediately.

### What breaks in the current Chat plan

1. **Live revocation on `/ws/chat`:** Terminals use one WebSocket per tab; Chat uses one multiplexed `/ws/chat` socket for every thread (`02-protocols.md` §2.3). If an admin removes a member or revokes a machine via `PUT /api/team`, an open `/ws/chat` socket will keep streaming and accepting commands unless (a) every incoming WS command re-checks `scopeOf`/`sees` against `setup.Store`, and (b) `PUT /api/team` notifies `threads` to immediately drop revoked subscriptions and invalidate affected `/mcp` tokens.
2. **Shared-machine transcript leak (`06-machines-sessions.md` §6.4):** Each machine has one `ssh_user`, and an admin can run sessions on a member's box (`admin-on-bob` in `team_test.go:92`). Scanning `~/.claude/projects/*/` on import would expose an admin's private transcripts to a member on that box, and `papaya-runner list` returns every thread dir under `~/.local/state/papaya/threads/`. Fix: filter `list` by `sees(sc, thread)`, and guard transcript import on shared machines (or isolate `CLAUDE_CONFIG_DIR` per Papaya owner).
3. **`/mcp` identity mismatch on a member's machine:** When an admin runs a thread on `bobBox` (logged into Tailscale as `bob`), the agent's `POST /mcp` arrives with `WhoIs` = `bob` (`RoleMember`), not the admin. `/mcp` must derive its acting scope from the **thread's owner** (via the per-thread bearer token, re-checked live against `setup.Store`), using `WhoIs` only to verify the source machine.
4. **Two humans on the same thread (Admin + Member today, shared threads tomorrow):**
   - `threads` has only one `last_seq` / `pinned_at`: an admin inspecting a member's thread must not clear the member's unread badge. Needs `thread_reads(thread_id, user, last_read_seq)`.
   - Concurrent approval clicks need atomic `ResolveRequest` (`WHERE id = ? AND status = 'pending'`) so only one `control_response` reaches Claude and the second user sees `"already answered by <user>"`.
   - Live presence ("the owner is viewing") prevents two people from steering the same agent simultaneously.

### Proposed plan for Multiplayer

To let multiple people with different access levels collaborate across their networked machines without making everyone an admin:

- **Keep machine access strict, add thread/agent sharing on top:**
  - `Member.Machines` continues to gate who can *launch* new threads/shells on a machine.
  - Add `thread_acl(thread_id, principal, role)` where `role` is `viewer` (read timeline/diffs), `participant` (send messages & answer questions), `approver` (also approve tool permissions), or `owner` (full control, share, delete).
  - Default remains private to owner (+ admin oversight, matching today); sharing a thread is explicit.
- **Cross-teammate agent messaging:**
  - Return `owner` in `papaya_agents` and support `owner/name` addressing (e.g. `bob/dev`) so two teammates can both name an agent `"dev"` without colliding.
  - Add a team/thread policy for whether teammates' agents may message each other (`none` | `allowed_threads` | `team`) while preserving the rule that agents never approve permissions and runs execute at the lower permission mode.
- **Attribution everywhere:** `user_message.sender` names the human who spoke; `requests.answered_by` names who approved; `interrupt.by` names who stopped; sidebar shows owner/shared badges.
- **Phasing:**
  - **Bake into Phase 0/1 now (cheap, avoids rewrites):** `thread_reads` table, atomic `ResolveRequest`, `/ws/chat` per-frame scope check + `PUT /api/team` revocation hook, `/mcp` token-owner auth, shared-machine `list`/import guard, `owner` field in `papaya_agents`.
  - **Dedicated doc (`09-teams-multiplayer.md`) + phase after Milestone 2/3:** `thread_acl` UI & enforcement, live presence indicators, and teammate-to-teammate agent messaging policies.
