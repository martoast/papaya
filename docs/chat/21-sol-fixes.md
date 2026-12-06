# 21. Sol's blocking findings on integ3: what changed (sol-fixes)

Base: integ3 @28289b1 (what main runs, pilot-049j). Reviews on `chat-qa`.

## Conductor (reviews/conductor-integ-2ed56b7.md)

**1. Voice has no command authority.** `voiceTurn` is gone. What the voice
model hands over becomes a *draft*: a card on the device that opened the
call (`voice.draft`), with the exact text. Nothing reaches the Conductor
until that device session confirms the exact text
(`POST /api/chat/voice/{callId}/drafts/{draftId}`). The confirmation is a
person command built fresh from that request (approver session, owner,
policy version; the manager fences the commit by policy version). It is a
queued message, never a steer. Its client id is the draft's, so a retried
confirmation is the same command. A repeated provider delegation is drafted
once. Unconfirmed drafts expire after 2 minutes, and are withdrawn when the
call ends. A send confirmed before hang-up completes after it, but its
answer is not spoken to an ended call.

**2. Calls are bound to their device session.** A call records the node and
session token that opened it. Only that session's sockets get its frames,
and only that session may confirm, discard or hang up (others get 404).
Every browser frame is written under a writer-side guard: the gate's read
side and a fresh check of the call's authority. Every provider handoff is
made the same way, bounded to 5 s. Revocation takes the gate's write side,
so it is a fence: nothing reaches the call after it. A policy change nudges
every call. Revocation, session expiry, replacement, idle, the 30-minute cap
and hang-up all end a call the same way: the dead mark is set under the
write side, the call's context is cancelled, the provider hangs up, the work
is joined, and drafts are withdrawn. The voice model gets status fields only
(name, kind, machine, state). After a confirmed send it also gets that run's
answer, clipped. The provider's setup is checked again when it returns: a
session revoked meanwhile gets 403, and the provider's call is ended.

**3. Watch wake-ups are inert.** No caller is made and no turn is started.
The `wake:` caller and its "not a member, so admin" inference are removed.
What a watch saw becomes a `conductor.notice` frame on the owner's pages
(guarded by thread visibility) and an inbox entry. The Conductor reads the
inbox through its overview tool, in a turn the person started; the watched
agent's words are quoted as data. Authority is checked at registration
(owner scope, own target), at wake (the Conductor is still the owner's, the
owner may still use chat, the target is still the owner's to see) and when
the inbox is read.

**4. Key.** The key file is resolved, opened with no-follow and non-blocking,
and must be a regular file with no access for others and no group write,
at most 4 KiB, holding one printable key. Anything else fails closed. A
provider refusal reaches users and logs as its error code only, never the
message (which can quote the key). Provider event errors are codes too, and
other provider text is redacted before logging.
**Deployment:** `/run/secrets/openai-live` must be mode 0600 or 0400 (0640/0440
if read through a group) or voice fails closed.

## Account token (reviews/account-token-67feeb5.md)

- Every browser account write (token enrollment, finished sign-in, rename,
  grant, revoke, remove) runs as a policy change under the gate's write
  side, after the caller is checked again there: admin, enrolled device,
  live session (`atAccountWrite`). A refusal after a provider sign-in revokes
  it at the provider. The operator socket keeps its own authorization.
- All-machines stays the default for the **admin's** accounts (Alex's
  decision). **Members never get pooled credentials:** a member's chat cannot
  name a hub account, gets no default hub account, and the credential
  service refuses a token for a member's thread (`Chat.PooledAccounts`).
- SHOULD items: a fixed driver error; no caller-typed identity on the browser
  route; credential-shaped labels refused.

## Also fixed

- peers-integ2 2 (part): an agent's commands now carry the policy version
  read with its owner's scope, so a policy change between decision and
  commit refuses the commit (before, peer commands had version 0: unfenced).
  The owner is checked on every call, and an owner that is not a member is
  never taken for an admin (team-mode).
- claude-accounts 5: rename rechecks at the write (above).

## Still open, needing a decision (not changed here)

- **peers 1, 3, 4, 5:** delivery into a live terminal (PTY + Enter), raw
  terminal and history reads, steer, interrupt and start_chat are all on the
  agent tool surface. This surface is how the agents work today (Henry and
  the Conductor use it). Cutting it to Sol's first slice is Alex's call.
  Receipts and idempotency (5) are not built.
- **claude-accounts 1–4:** CLI identity self-check, bounded pipe delivery,
  same-session account switch (built on purpose, the opposite of Sol's
  ruling; integ3 @23c1342 extends it to imported chats), and per-launch default lookup for legacy threads with no account.
- **proof-media:** not on integ3.

## Team-mode checklist (reviews/team-mode-requirements.md) on integ3 + this branch

| Item | State |
|---|---|
| Principal, machine and effective OS account | **Partial.** Chat claims are keyed by the verified machine identity plus the effective UID and are exclusive per owner. Terminals, reconnects and file operations take no claim. |
| Inventory before enabling | **Partial.** Other owners' existing terminal tabs mark an account shared. No reconciliation of detached sessions, SSH keys or processes. |
| Private storage per execution account | **Not met.** No per-owner check of the path chain. Members on an account the admin also uses would share it. |
| Durable reassignment | **Not built.** |
| Visibility and revocation everywhere | **Mostly, for chat.** Routes, sockets, history, attachments, peers, voice and watches are scoped and fenced, with tests. Terminal handlers keep their earlier rules. Admin visibility is not shown to the member. |
| Pooled provider access | **Met by refusal** (this branch): members never get hub credentials. No scoped grants. |
| Narrow peers for members | **Partial.** Same-owner only, for every agent including the admin's. The tool surface is not cut to the first slice (see above). |
| Tests | Role matrix and revocation interleavings for chat, voice, watches and accounts. No account-collision matrix for terminals, no staged cutover. |

So: until these items are decided or built, no member is added on main.
