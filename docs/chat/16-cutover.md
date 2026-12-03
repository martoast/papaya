# 16. Cutover: from the terminal version to chat

Status: **draft for review** by the reviewer (product and security). The
owner's question: "once I like it, is there a clear way to make the clean
switch, drop the terminal version, and be completely on the new one?"

Today the answer is no. This document says what the switch is, what blocks
it, the order to remove the blockers, and the checklist that decides when
each step may happen.

## 16.1 What the switch is

Chat is not a second product. It is the same server with chat behind a
switch (`PAPAYA_CHAT`). So the cutover is an **in-place upgrade of the main
instance** to a release that contains chat, with chat turned on:

- machines, team, settings, pinned host keys and open terminal tabs stay;
- the chat store is new and starts empty; nothing is migrated from the
  try-out instance, which is removed afterwards (its tailnet device, its
  volume);
- terminals do not go away. They remain for signing an agent in, for agent
  kinds without an adapter, and as the fallback.

"Completely on the new one" therefore means: **nothing the owner relies on
lives only in a terminal tab.** It does not mean the terminal is deleted.

## 16.2 Where we are (2026-12-03)

Proven on the try-out instance, with the real agent and a real browser:

- device enrolment with the operator's one-time code, and Confirm it is you;
- a thread created on a verified machine; the hub installed its runner there;
- one real turn: message in, streamed text, final answer stored.

Found by that first real run, none of which any package's own tests showed:

| # | Finding | Kind |
|---|---|---|
| F1 | The live page has no way to start or open a chat: nothing registers the chat tab kind outside the development fixture, and the new-thread screen is a placeholder | missing piece |
| F2 | The runner is only installed into a private `~/.local/bin` (mode 700); a normal 775 or 755 folder is refused. Correct, but the person only learns it from a thread notice after sending | setup gap |
| F3 | The runner starts the agent by name; on a non-interactive SSH login the agent's folder is often not on the path | setup gap |
| F4 | While the agent fails to start, the thread records a new warning about once a second (99 in two minutes). The retry backoff covers a failed connection, not a failed start | defect |

Lesson for the process: every package was reviewed against its contract and
passed. Nobody owned "a person can get from the + button to an answer". From
now on a milestone is accepted only on a walked-through run on a real
instance, by the checklist in 16.6.

## 16.3 What blocks the cutover

| # | Blocker | Why it blocks | Where it is planned |
|---|---|---|---|
| B1 | **No chat entry in the page** (F1) | Nothing to switch to | being built |
| B2 | **Chat is single-person.** The pilot refuses to turn on when the install has more than one authorised person | The main instance has teammates | 12 T3, scope ruling |
| B3 | **Running agents cannot move.** A terminal agent cannot become a chat thread, and there is no bridge | The owner's working team is terminal sessions | 08 Phase 3b |
| B4 | **Agents cannot talk to each other in chat.** The tools of 05 are not wired; the manager ignores tool calls from the runner | The owner's team works by agents messaging agents | 05, 12 T4/T5 |
| B5 | **One agent kind.** Only the Claude adapter exists | A teammate's reviewer runs another kind | 15 (study) |
| B6 | **Everyday features**: attachments (images, files), model and account switching, steering, queue editing, plan mode, per-turn diffs and revert | Daily use falls back to the terminal without them | 04, 07, 11 |
| B7 | **Terminal connections skip the machine identity check** that chat connections pass | Two trust levels to the same machine in one product | 12 T7 |
| B8 | **Release mechanics**: merge to the main branch, a release, and private names in early commits of the public history | Needs the owner's decision | owner |
| B9 | **Machine readiness is discovered late** (F2, F3) | First message on a new machine fails for reasons setup could have shown | this document |

## 16.4 The order

Each stage ends with the checklist of 16.6 walked on a real instance.

**Stage 0. Usable try-out (single person, one agent kind).**
B1, F4, B9. The owner can start a thread from the page, send, approve, stop,
reload, and come back to it. Machine readiness (private install folder, the
agent found, signed in) is checked when a machine is added and shown there
with the fix, not in a thread notice.

**Stage 1. The owner's own work moves.**
B6 in the order the owner uses it (attachments and model switching first),
then B4 for agents of the SAME owner (12 T5). After this stage the owner's own
agents can be chat threads that message each other.

**Stage 2. The main instance gets chat.**
B2 (the full account rules for a multi-person install), B7, B8. The main
instance is upgraded in place with chat on. Terminal agents keep running in
their tabs. New agents start as threads.

**Stage 3. The rest of the team moves.**
B5 (other agent kinds; a generic adapter first, per the study in 15), B3 (a
bridge for kinds without an adapter). Cross-owner agent messaging needs the
consent design of 12 T5 first.

**Stage 4. Terminal as fallback.**
When the checklist's last section holds for two weeks of normal work, the
default for "new tab" becomes chat, and the terminal is one click further.

## 16.5 Rollback, at every stage

- Chat is a switch. Turning it off leaves a working terminal server; the
  chat store stays on disk untouched.
- An upgrade of the main instance keeps the previous image tag at hand; the
  settings file is versioned and a newer one must stay readable by the
  previous release (or the upgrade must take a copy first: decide and test).
- Runners left on machines by a build that is rolled back must be harmless:
  they hold an agent and a log, and stop when told or when their agent ends.
  The rollback procedure lists and stops them.

## 16.6 The readiness checklist

A stage is done when a person other than the builder walks these on a real
instance and each holds. Items marked (0) are due at stage 0, and so on.

**Getting in**
- (0) From a fresh install: sign in, add a machine, see whether it is ready
  for chat and what to fix if not.
- (0) Enrol this browser, confirm, and see approvals on, without leaving the
  page and without reading documentation.
- (2) The same on an install with teammates: each person sees only their own
  threads; an admin sees members' threads and never another admin's.

**Working**
- (0) + button, choose chat, choose machine and folder, send: an answer
  streams in under the budgets of 10.
- (0) An approval appears, is answered from this browser, and the agent
  continues. The same from a phone.
- (0) Stop, and forced stop, each end the run; the next message works.
- (0) Reload the page mid-turn: the tab returns, nothing is duplicated.
- (0) Restart the hub mid-turn: the turn completes or says clearly why not.
- (0) Take the machine offline mid-turn and bring it back: the thread
  recovers or says what to do; no flood of notices (F4).
- (1) Attach an image and a file; switch model; steer a running turn.
- (1) One of the owner's agents messages another and gets the reply.
- (3) A thread on another agent kind.

**Trust**
- (0) A machine that runs agents cannot approve; a browser without a
  confirmed session cannot approve.
- (0) End the session, then try to approve: refused; a queued approval from
  that session is never sent.
- (0) Change a machine's identity: it is quarantined, approvals pause, the
  operator command recovers.
- (2) Terminal and chat connections pass the same machine check (B7).

**Leaving**
- (2) Turn chat off: terminals work, nothing is lost. Turn it on: threads are
  back.
- (2) Roll back one release: the server starts and terminals work.
- (4) For two weeks nothing the owner needed required a terminal tab, except
  signing an agent in.

## 16.7 Open questions

1. Is "same owner only" agent messaging (stage 1) enough for the owner to
   move their own team before stage 2, or does the reviewer on a teammate's
   machine make stage 3 a precondition?
2. Should stage 2 require every existing teammate to enrol a device first, or
   may chat be on for the owner alone on a multi-person install?
3. Machine readiness: should the hub fix what it can (create a private
   install folder of its own instead of using `~/.local/bin`; find the agent
   through the login shell) rather than report it?
4. What is the smallest bridge (B3) that lets a running terminal agent be
   seen and messaged from chat, without pretending it is a thread?
