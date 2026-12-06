# 9. Teams and multiplayer

Papaya already supports teams for terminals: an admin adds teammates in `settings.json` with a machine allowlist (`internal/setup/store.go:57-64`), and every request re-reads that list so changes take effect immediately (`internal/httpapi/scope.go:21-23`). Chat keeps those guarantees and prepares the data model for multiple people working together across networked machines.

Markers below: **code** = verified in the current repository; **proposal** = new for chat.

## 9.1 Roles and permissions

Today's roles (**code**: `internal/httpapi/scope.go:85-94`, `test/team_test.go:116-147`):

- **Owner** (the user who created the thread): full control, bounded by their machine list if they are a member.
- **Admin** (`RoleAdmin`): sees and controls their own threads plus every team member's threads, never another admin's.
- **Member** (`RoleMember`): sees only their own threads, only on their assigned machines, locked to each machine's configured `ssh_user` (`internal/httpapi/scope.go:132-147`).

Thread actions in v1 (**proposal**, matching terminal rules):

| Action | Owner | Admin (on member's thread) | Other admin | Other member |
|---|---|---|---|---|
| See timeline & diffs | yes | yes | no | no |
| Send / steer / interrupt | yes | yes | no | no |
| Answer approval or question | yes | yes | no | no |
| Rename / pin / delete | yes | yes | no | no |
| Share with a teammate | later | later | no | no |

**Later (multiplayer sharing, proposal):** add `thread_acl(thread_id, principal, role)` so an owner can share a thread with a teammate without making them an admin, while `Member.Machines` stays strict for launching new sessions:

- `viewer`: read timeline and diffs; cannot send, stop, or answer.
- `participant`: also send messages and answer questions; cannot approve tool permissions unless granted `approver`.
- `approver`: also approve or deny tool permissions.
- `owner`: full control, share, delete.

## 9.2 Live revocation on `/ws/chat` and `/mcp`

Terminals open one WebSocket per tab; chat multiplexes every thread over one `/ws/chat` socket (`02-protocols.md` §2.3). Without extra checks, an already-open socket would outlive a team change (**proposal**):

1. Every incoming `/ws/chat` command (`thread.subscribe`, `message.send`, `run.interrupt`, `request.respond`, `thread.set`, `queue.edit`, `output.subscribe`) re-checks `scopeOf` and `sees` against `setup.Store` fresh, matching `internal/httpapi/scope.go:21-23`.
2. `PUT /api/team` (`internal/httpapi/team.go:43-71`) calls a revocation hook on the thread manager, which immediately drops active subscriptions for removed members or revoked machines (sending a `shell.snapshot` or closing the socket) and invalidates affected `/mcp` tokens.
3. `/mcp` is outside `tsnode.Auth` (`internal/tsnode/auth.go:80-107`, see `05-agent-to-agent.md` §5.3). Its acting scope comes from the **thread's owner** bound to the bearer token, re-checked against `setup.Store` on every call. Tailscale `WhoIs` only verifies the source machine — because an admin's thread running on a member's box arrives with the member's `WhoIs` identity.

## 9.3 Multiplayer in one thread: reads, answers, presence

Because an admin can already open and control a member's tab live (`test/team_test.go:116-140`), two people can be in the same chat thread in v1 (**proposal**):

- **Per-user read state (v1):** stored in `thread_reads(thread_id, user, last_read_seq)` rather than on `threads`. An admin inspecting a member's thread never clears the member's unread badge.
- **Attribution (v1):** `user_message.sender` records the human's tailnet login; `requests.answered_by` records who approved or denied; `interrupt.by` records who stopped a run. The timeline shows who acted whenever `actor != currentUser`.
- **Atomic approvals (v1):** `Store.ResolveRequest` updates `WHERE id = ? AND status = 'pending'`. If two people click at once, only one `control_response` is sent to Claude; the second receives an `ack` with `"already answered by <user>"`.
- **Presence (later):** ephemeral, not stored in SQLite. The hub broadcasts `thread.presence {threadId, viewers: [{user, typing}]}` to subscribers on the same thread so two people see each other before sending conflicting prompts.

## 9.4 Shared machines and transcripts

Each machine in `settings.json` has one `ssh_user` (`internal/setup/store.go:33-41`), and an admin can open sessions on a member's machine (`test/team_test.go:92`). On disk, both `~/.claude/projects/*/` and `~/.local/state/papaya/threads/` live under that single account.

Concrete rules (**proposal**):

1. **`papaya-runner list` is never shown raw.** The hub intersects it with `threads` rows the caller may see (`sees(sc, thread)`). Unknown or other owners' thread directories are hidden from members.
2. **Transcript import (`06-machines-sessions.md` §6.4) is restricted on shared machines.** A member may scan/import `~/.claude/projects/*/` only on a machine where no other owner has threads or where `CLAUDE_CONFIG_DIR` is isolated per owner (`~/.claude-papaya/<owner-hash>`). An admin creating a thread on a member's machine defaults to an isolated `CLAUDE_CONFIG_DIR` so the admin's transcripts never land in the member's `~/.claude`.

## 9.5 Agent visibility and `owner/name` addressing

Today, `papaya-say` keeps members inside their own tabs and lets an admin reach both their own and members' tabs, ordering the admin's own first on name collision (`internal/httpapi/scope.go:96-97`, `test/team_test.go:150-179`).

Chat rules (**proposal**):

- **Admin sees:** own agents + every teammate's agents (with `owner` shown in the sidebar and in `papaya_agents`). Admin's agents may message teammates' agents.
- **Member sees:** own agents only in v1; teammates' agents cannot message the admin's or other members' agents unless explicitly allowed later.
- **Addressing (v1):** `papaya_agents` includes `owner`. `papaya_send` accepts both `name` (resolving caller's own first, matching `scope.go:96-97`) and qualified `owner/name` (e.g. `bob/dev`) so two people can both name an agent `dev` without collision.

## 9.6 v1 versus later

| v1 (Phase 0–3) | Later (dedicated multiplayer phase) |
|---|---|
| `thread_reads` per-user unread state | `thread_acl` (`viewer`, `participant`, `approver`) + Share UI |
| Atomic `ResolveRequest` + human attribution | Live `thread.presence` (viewers + typing indicator) |
| Live `/ws/chat` per-frame scope check + `PUT /api/team` revocation | Per-user pins and composer drafts |
| `/mcp` token-owner auth + source-machine check | Teammate-to-teammate agent messaging policy |
| Shared-machine `list` filter + admin `CLAUDE_CONFIG_DIR` isolation | Multi-person approval rules (e.g. machine owner required) |
| `owner` field in `papaya_agents` + `owner/name` addressing | |

## 9.7 Team mode as built (v1, 2026-12-06)

The single-person pilot's gate is gone: chat runs with any number of people
and needs no setting. `PAPAYA_CHAT_PILOT=single-person` is still accepted
and changes nothing, so existing `.env` files keep working; any other value
is refused.

What each person reaches:

- **Members** see, steer, answer, rename and delete only their own chats,
  tabs, history, items, attachments and runs. Another person's ids answer
  exactly as missing ones (404 on routes, `not_found` on the socket).
- **Admins** see their own chats and every member's (9.1), never another
  admin's. Settings, machines, accounts and the team stay admin-only.
- **Agents** (peers tools: list, read, send, wait, start, interrupt,
  watch, overview, ledger) reach only their owner's own chats and tabs, an
  admin's agents included (12 T5). Agents of two people never talk; `owner/
  name` addressing (9.5) is therefore not needed yet.
- **The Conductor**: one per person; its overview, ledger and watches are
  its owner's alone. A voice call goes only to the caller's own Conductor,
  and members may call theirs (it uses the hub's voice key).
- **Devices**: a member enrols only the device they are using, with an
  enrolment code issued for their login (`papaya chat-enrol-code -login
  <their login>` on the hub host) or an approving session; lists and removes
  only their own devices. An admin manages every device.

Machines: a member starts chats only on machines that are both theirs in
the team (`Member.Machines`) and selected for chat (PUT /api/chat/machines),
and only as each machine's configured account. One machine account belongs
to one owner (12 T3, the existing claim): the first person to start a chat
on it claims it. So a teammate gets chat on a machine only through an
account nobody else has claimed. The brief's fallback ("their own machine
plus HP") was not applied: doc 12 T3 is explicit, and an HP account shared
with the admin would hand the teammate the admin's files and sign-ins.

Revocation (9.2): every successful team or machine change nudges every open
`/ws/chat` socket, so a removed member's socket ends at once, not at their
next frame. Their routes then refuse, and their agents' Papaya tools refuse
with "this chat's owner is no longer on the team" (the owner is checked on
every tool call; an owner that is neither an admin nor a member is never
treated as an admin).

Known limits: a removed member's agents that are already running are not
stopped (they lose Papaya's tools, not their machine access); terminal tabs
do not take part in the account claim (12 T3 "completed" is not built), so
a member given a machine whose account the admin uses for terminals shares
that account's files.
