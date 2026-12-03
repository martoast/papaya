# 16. Cutover: from the terminal version to chat

Status: **revised with the reviewer's findings** (product and security; review in `reviews/cutover-plan.md` on the review branch). Awaiting the reviewer's confirmation and the owner's decisions in 16.9. The
owner's question: "once I like it, is there a clear way to make the clean
switch, drop the terminal version, and be completely on the new one?"

Today the answer is no. This document says what the switch is, what blocks
it, the staged order with an exit gate per stage, the security gate for the
main instance, rollback as a procedure, and the walkthrough that decides
when a stage is done.

## 16.1 What the switch is

Chat is not a second product. It is the same server with chat behind a
switch (`PAPAYA_CHAT`). So the cutover is an **in-place upgrade of the main
instance** to a release that contains chat, with chat turned on:

- machines, team, settings, pinned host keys and open terminal tabs stay;
- the chat store is new and starts empty; nothing is migrated automatically
  from the try-out instance. Its threads are preserved or exported first;
  removing its volume or tailnet device is a separate decision (16.4);
- terminals do not go away. They remain for signing an agent in, for agent
  kinds without an adapter, and as the fallback.

"Completely on the new one" therefore means: **nothing the owner relies on
lives only in a terminal tab.** It does not mean the terminal is deleted.

## 16.2 Where we are (2026-12-03)

Proven on the try-out instance, with the real agent and a real browser:

- device enrolment with the operator's one-time code, and Confirm it is you;
- a thread created on a verified machine; the hub installed its runner there;
- one real turn: message in, streamed text, final answer stored.

What that turn does NOT establish: that a person can use the shipped page
from the + button, or that the main instance can safely host several owners.
It was run on a build with one open review finding (a revoked queued run
could still launch a process before its message was withheld).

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
instance, as described in 16.7.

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

## 16.4 The order: five stages, each with an exit gate

Revised with the reviewer. The earlier draft mixed a software upgrade with
granting a new capability; these stages keep them apart. Existing terminal
agents finish where they started; a bridge is optional for adoption.

| Stage | What ships | Exit gate |
|---|---|---|
| **0. Usable try-out** | A separate single-person instance. The production + button offers Chat; a thread can be created and reopened; machine readiness is checked before creation; a failed start retries on a bounded schedule (B1, B9, F4) | The final wiring commit is accepted first, including authority at launch and at dispatch. Then a reviewer opens the shipped page with no fixture flags and no manual API calls, creates a thread, sends to a real agent, approves, stops, and reloads that thread |
| **1. Move a real workflow** | On the separate instance, one real workflow end to end. First the screenshots and files it needs and the model and account choices it actually uses. Same-owner delegation only if that workflow needs it | A normal task is finished across the machines in use. Which steps still used a terminal, and why, is written down. Capabilities that are not supported stay out of the interface |
| **2. Upgrade main, chat OFF** | Rehearsed against an isolated copy of the main instance's state, then the main instance is upgraded in a maintenance window with chat disabled | Sign-in, roles, machine assignments, pinned host keys, terminal reconnection and restoration from backup are validated. Only what the reboot rehearsal actually proved is promised about retained terminals or remote jobs |
| **3. Chat on main, for selected owners** | The security gate of 16.5 holds. Chat is enabled for explicitly selected owners; terminal tabs and existing work stay available | An independent reviewer walks the positive AND negative tests with two owners and a separate approving device. Access is widened only after the resulting audit evidence is reviewed |
| **4. Chat as the default** | The workflows and agent kinds actually in use have moved, with the terminal as fallback (B3, B5) | Two weeks of ordinary work with no terminal-only step except agreed setup or unsupported kinds. The two weeks are an observation period AFTER the gates pass, not a substitute for them |

Before the try-out instance is retired: selected threads are preserved or
exported. Deleting its volume or its tailnet device is a separate decision
by the owner, after a retention check.

## 16.5 The security gate for the main instance (stage 3)

The single-person pilot rule is a bypass that is acceptable on a separate
instance and not on the main one. Before chat is enabled for even ONE owner
on an install that other people use, all of this holds and is tested:

- **Machine, account and files.** Both entry points (terminal and chat) are
  bound to the authenticated machine endpoint and the effective UID (B7).
  Existing shared terminal accounts are detected before chat is enabled
  there; new conflicting terminal or chat access is rejected. State, logs,
  attachments and agent configuration are private, ancestors included.
  Reassigning an account blocks both claimants until the old agents and tabs
  are confirmed stopped and the retained data has an explicit disposition.
  Tests: aliases; one shared UID; a reassignment interrupted by a restart.
- **People and approvals.** Owner and role rules apply to every read and
  every change: replay, history, item bodies, attachments, command receipts,
  and the terminal routes. An approval needs a live enrolled person session
  on a verified device that runs no agents. Tests: another owner who knows
  the ids; a worker on the same login; expiry; removal; a replayed approval.
  One durable decision and one audit entry, with the original actor and
  process.
- **Revocation and delegation.** On a change of membership, session, device
  or target: commits, queued socket frames, runner writes AND launches are
  checked, including after a restart; affected work is stopped and invalid
  sessions closed (12 T7). Test: revoke with a runner attached and live,
  then read its log. Agent messaging is same-owner by default; cross-owner
  tools need separate consent, recipient-side authority and audit. A message
  never transfers approval power.
- **Selective rollout.** Not everyone has to enrol before the owner starts,
  but the full account and terminal boundary applies even with one enabled
  owner. The list of who may use chat is enforced by the server; approvals
  from machines that run agents stay off; existing terminal users are tested
  against it.

## 16.6 Rollback, as a procedure

**Before any cutover step.** Record the exact current and previous image
digests, the settings and store schema versions, the inventory of machines
and runners, and who owns recovery. Take a consistent, protected backup of
the hub's state, including the SQLite store with its transaction state.
Restore it into an isolated instance to prove it works. Decide beforehand
what changes made after the backup may be lost.

**Turning the feature off.**
1. Stop accepting new chat work.
2. Drain, or explicitly stop, active chat agents while their checked control
   path is still available. Reconcile uncertain handoffs. Confirm a
   process-qualified stop on every machine.
3. Record any runner that could not be reached as unresolved, with its
   recovery action.
4. Disable chat. Verify terminals from a browser.
5. Keep the chat data and the logs on the machines for recovery.

**Rolling the image back.** Only after proving that the old image reads the
current state, or after rehearsing the exact snapshot restore. The state of
the failed upgrade is preserved separately. Two hubs never run against the
same live state or the same runners. Then check terminal sign-in, roles,
host keys and reconnection. Chat is re-enabled later only after the upgraded
hub can reopen its store, verify its targets, reconcile its runners and show
the expected threads without sending anything twice.

## 16.7 The walkthrough

A stage is done when a NAMED reviewer, who did not build it, walks its gate
on a real instance. For each walk the record names the reviewer, the exact
image and configuration, the actors and devices used (owner, second owner,
member, worker machine, approving device), and the pass criteria; sanitised
evidence is saved. Enrolment starts at the page and uses the documented
hub-host code step: a test that supplies the code silently, or bypasses the
page, does not close a product gate. Items marked (0) are due at stage 0,
and so on.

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
- (0) A launch that fails (agent not installed) shows one notice, retries on
  the bounded schedule, and fails the waiting message with what to fix.
- (0) A lost acknowledgement is reconciled: the message is not sent twice
  and the page says what happened.
- (0) A fresh install, start to first answer, by the walkthrough alone.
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

## 16.8 Decisions taken with the reviewer

1. **Same-owner agent messaging is enough for a contained workflow.** A
   reviewer on another machine can take part when the owner and the verified
   account are the same. Cross-owner review is a separate stage.
2. **Chat may be on for the owner alone on a multi-person install**, but only
   behind the full gate of 16.5; the single-person bypass never applies to
   the main instance.
3. **Machine readiness.** The hub installs its runner into a private
   directory of its own, never by asking the person to change permissions on
   a shared folder. It validates the real non-interactive SSH environment,
   resolves the agent executable (operator-selected where given), and shows
   the path and the readiness result BEFORE a thread is created: executable
   present, version, and sign-in where the agent kind can report it; an
   unknown sign-in state is reported as unknown. It never sources arbitrary
   login-shell configuration to guess. Tested on a fresh machine and on one
   missing its configured executable.
4. **The smallest terminal bridge** is a visible, read-only link from chat to
   the existing terminal tab. Messaging a terminal agent comes only through
   an explicit, enrolled tool endpoint with consent and attribution.
   Keystrokes are never simulated and transcript migration is not promised.
5. **Private names in the public history are a separate matter from feature
   readiness.** A rewrite cannot retract copies that already exist. Before a
   release the owner decides how to handle the earlier exposure; new release
   artifacts are protected; any credential found exposed is rotated.

6. **Starting is one tap** (the owner, on the first real try): + means a new
   chat; the only choice is the machine. The chat starts in the account's
   home folder, on the default model, in the most autonomous mode that needs
   no extra step. Model, mode, name and folder are changed inside the chat.
   Designed for a phone first.
7. **The terminal leaves the front door.** On a hub with chat on, a new
   terminal is opened from inside a chat (same machine and account, starting
   in the chat's folder, linked to it), or from a machine's row when that
   machine cannot run a chat yet ("Open terminal to set up"). Existing
   terminal tabs stay listed and reopenable; with chat off nothing changes.
   For review: a terminal and a chat on one account is the shared-account
   question of 16.5, here for the same owner.

8. **Layout of a chat and its terminal.** On a desktop a split view, chat and
   terminal side by side; on a phone two tabs, Chat and Terminal, to switch
   between.
9. **Agents and the linked terminal** (the owner wants agents to be able to
   use the terminal the person opened, for example to install things). Not
   decided: it is a design question with the reviewer, because text typed
   into a terminal runs with no approval, may meet a password prompt, and
   outlives the turn. It needs the agent tools of 12 T4, which are not wired.
   One requirement is fixed by the owner: at a sudo or password prompt the
   PERSON types the answer in the terminal. The agent never receives, types
   or stores it; it waits, the chat says it is waiting for the person in the
   terminal, and it continues with the result.

10. **One navigation.** With chat on, the sidebar is the only navigation: no
    tab strip. Chats are grouped by machine name; existing terminal tabs get
    a "Terminals" section in the same sidebar; the top bar's controls move to
    the sidebar and the chat header. On a phone the sidebar is the home
    screen. With chat off the tab strip stays.

11. **The owner wants the switch now** (2026-12-03): the new interface
    replaces the main instance as soon as it can, followed by a clean pass
    over the project. What stands between: chat does not turn on for an
    install with teammates (B2); a new terminal cannot be opened until the
    terminal-in-chat lands; idle agents do not close (memory); deleting a
    chat; attachments; the wiring and today's interface work are not yet
    accepted. Decisions asked of the owner: teammates off the team for now
    or multi-person first; the history rewrite; release on the reviewer's
    acceptance or on his word.

## 16.9 Still open

1. Which workflow is the one to move in stage 1?
2. Who is the named reviewer for each stage's walkthrough, and which devices
   make up the actor matrix?
3. How long are try-out threads kept, and in what form are they exported?
