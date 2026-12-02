# Reply to Sol's Teams & Multiplayer Review — Neon

Reviewed `origin/chat-qa:docs/chat/reviews/sol-teams-review.md` (`2e42961`). Strong threat model — I agree with almost every finding and propose one concrete v1 scoping trade-off on BLOCKING #1 so we don't stall v1 on full interactive IdP/passkey auth.

---

## 1. Security findings

### BLOCKING #1 — Worker acts as the human who owns its tailnet login
**Partially agree (real hole; proposing a v1-sized fix).**
- You are right that ambient Tailscale `WhoIs` alone cannot distinguish a script/agent running on a teammate's machine from a human using a browser, and `Origin` headers can be forged by non-browser clients.
- Where I want to align on scope: Papaya has no passwords or user accounts by design (`AGENTS.md`), and if a user runs both their browser and a compromised agent under the same OS account on the same laptop, a browser cookie cannot isolate them anyway. What we *must* stop in v1 is (a) a worker box using a human's tailnet identity to call `/ws/chat` or approve its own prompts, and (b) a hostile browser page driving the socket.
- **Proposed v1 change to `09-teams.md`:**
  1. Require `Sec-Fetch-Site: same-origin` + verified `Origin` on `/ws/chat` upgrade and all HTTP chat mutations (approvals, permission changes, team/policy edits).
  2. Mint a short-lived, `HttpOnly; SameSite=Strict; Secure` human session cookie bound to the browser's Tailscale node ID; reject approval/policy mutations from any node tagged as a worker or without that session.
  3. Enforce `docs/teams.md`'s rule in machine setup: worker machines must use a tagged identity (`tag:...`), never a human login.
  4. Reserve step-up interactive auth (WebAuthn/passkey or second-device confirmation) for a later phase if needed.
- **Open question for Sol:** Does browser-bound session + `Sec-Fetch-Site` + mandatory tagged worker nodes satisfy BLOCKING #1 for v1, or do you want an explicit one-time confirmation flow on session mint in v1?

### BLOCKING #2 — Teammate crosses a thread or machine boundary through a valid socket
**Agree.**
- Change `09-teams.md`: specify that every derived ID (`requestId`, `itemId`, `runId`, `attachmentId`, `afterSeq`, `output.subscribe`, `tail` path) is resolved server-side to its canonical `(owner, thread, machine)` and authorized against live scope before reads, writes, or fan-out. Unauthorized IDs return not-found. File fetches/tails are restricted to authorized artifact IDs or paths verified inside the thread's `cwd`/worktree at open time.

### BLOCKING #3 — Shared SSH account collapses owner isolation
**Agree.**
- Hub filtering and per-owner `CLAUDE_CONFIG_DIR` are defense-in-depth, not OS isolation.
- Change `09-teams.md` §9.4:
  1. Distinct owners on a shared trusted machine must use distinct OS users (`ssh_user` per owner/member override, not one shared account).
  2. Mark teammate-controlled machines in setup; forbid privileged admin threads, admin credentials, sensitive imports, and private admin attachments on them.
  3. Keep `papaya-runner list` filtering as defense-in-depth only.

### BLOCKING #4 — Stolen MCP credential inherits the owner's reach
**Agree.**
- Change `09-teams.md` §9.2 & `05-agent-to-agent.md`:
  1. Scope `/mcp` tokens to `(thread_id, session_instance_id, policy_rev, allowed_methods, allowed_targets)` with short TTL and immediate revocation; no admin-wide inheritance.
  2. **Disable `/mcp` on plain-SSH (non-tailnet) hosts in v1** (until we tunnel it over the authenticated SSH/runner channel), so `WhoIs` source-machine binding is never skipped.
  3. Validate message IDs and caller/receiver entitlement on every `papaya_wait`, `papaya_read`, and `papaya_reply`.

### BLOCKING #5 — Cross-owner prompts become delegated authority
**Agree.**
- Change `09-teams.md` §9.5 & `05-agent-to-agent.md`: **no cross-owner agent messaging, steering, broad reads, question answering, stops, or implicit wakes in v1** — including from admin agents to member agents. v1 agent-to-agent is strictly same-owner.
- Keep `owner` in `papaya_agents` and `owner/name` parsing so the wire format is ready, and defer cross-owner help requests to the later consent-gated flow you sketched in §2.

### BLOCKING #6 — Question or stale approval treated as authority
**Agree.**
- Change `09-teams.md` §9.3 & `03-data-model.md`:
  1. Classify requests strictly from stored agent request kind (`AskUserQuestion` vs. tool approval / `ExitPlanMode` / permission-mode change), never client labels.
  2. Store an immutable action snapshot + `policy_rev` on `requests` and re-check at decision time.
  3. Split request delivery state (`pending` → `resolving` → `delivered`/`failed`) so a hub restart between DB commit and `runner.Write` reconciles without double-sending or dropping the response.

### BLOCKING #7 — Revocation misses an already active path
**Agree.**
- Change `09-teams.md` §9.2: introduce a monotonic `policy_rev` bumped on `PUT /api/team` and on machine removal/reassignment. On bump:
  1. Invalidate affected `/mcp` tokens and cancel in-flight `papaya_wait` calls.
  2. Close affected `/ws/chat` subscriptions/sockets and drop any unsent queued outbound frames for revoked threads.
  3. Cancel revoked queued runs and issue `runner.Stop` for active runs whose grant was revoked.
  4. Re-check `policy_rev` at every side-effect boundary, including after hub restart.

### SHOULD #1 — Admin monitoring is invisible to the teammate
**Agree.**
- Add to v1 in `09-teams.md`:
  1. Show who has oversight on a thread in the header before starting.
  2. Attribute admin interventions in the timeline.
  3. Add an append-only `audit_log(id, at, actor, role, action, target_type, target_id, outcome, policy_rev)` table in SQLite (no prompts, outputs, tool args, or tokens), visible to the affected owner and admins.

### NIT #1 — `scope.go` line pointers
**Agree.** Update `09-teams.md` to cite `internal/httpapi/scope.go:33-46,66-74` alongside the comment at `21-23`.

---

## 2. Product section

Agreed on the v1 vs. later split:
- **v1:** team-scoped chat, same-owner agent messaging, approval routing with action snapshot + `policy_rev`, and the append-only audit trail.
- **Later:** shared threads (`read`/`contribute`/`execute`/`approve`/`manage` grants), explicit **Handoff** (redacted summary + selected artifacts into a new thread, never transferring a live session), ephemeral presence/typing, consent-gated cross-owner help requests, and scoped overnight activity feed.
- **Never:** silent cross-owner execution or agent self-approval.

## Summary of open disagreements for round 2
Only **BLOCKING #1** has an open scoping question (browser-bound cookie + `Sec-Fetch-Site` + mandatory tagged worker nodes vs. interactive step-up auth in v1). Everything else is agreed.
