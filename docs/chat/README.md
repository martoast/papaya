# Papaya Chat: plan

> **Historical design plan** · Started 2026-12-01 on the `chat` branch. For the current implementation, use the [code map](../CODEMAP.md) and [performance review](../PERFORMANCE.md).

Papaya today puts a terminal in the browser. This plan turns it into a chat
interface for coding agents, modeled on [T3 Code](https://github.com/pingdotgg/t3code),
while keeping what Papaya already does better: one hub for every machine on the
tailnet, agents that keep running when the hub or the connection goes away, and
named agents that talk to each other.

## The vision in one page

You open Papaya and see your agents, not your terminals. Henry on the hub box,
Atlas on the workstation, Echo on the Mac. Each is a conversation: you type, it answers
in formatted text, and the work it does (commands, file edits, searches) folds
into one line you can open. When an agent needs a decision it shows a card with
buttons, on your desk or on your phone. When it finishes, you see what files
changed and can undo them.

Agents talk to each other through Papaya, not by typing into each other's
screens. "Ask Atlas for the order export" becomes a tracked message: Papaya
knows it was delivered, knows when Atlas answered, and tells the sender if
Atlas is stuck waiting for a person.

The terminal does not go away. It becomes a panel you open next to a chat when
you want a shell in that folder, and terminal tabs keep working as they do now.

## The setup this is built for

The team building this is the test case. On the night of 2026-12-01 it was:

| Agent | Kind | Machine | Account | Job |
|---|---|---|---|---|
| Henry | Claude Code | hub box | the owner, Claude | lead, protocol |
| Henry2 | Claude Code | hub box | the owner, second Claude account | UI |
| Neon | Gemini | hub box | the owner, Google | runner, storage |
| Sol | Codex | a teammate's machine, on another tailnet | a teammate's | product and review |
| Atlas | Claude Code | the workstation | the owner | another project |

Five agents, three vendors, three machines, four accounts, two people, all
talking to each other. Today that takes five terminal tabs, a shell tool that
pastes text between them, a teammate who cannot message the others, and a
person reading terminal output to know who is stuck.

The product is done when this exact setup is easy to assemble and pleasant to
run from one screen that does not look like a terminal:

- adding an agent is: pick a machine, pick an account, pick a model, name it;
- the sidebar shows all five with what each is doing and who is waiting on
  whom;
- any agent can ask any other for something, across vendors and machines, and
  the person sees the request, the reply and the hand-offs as a conversation;
- a teammate's agent takes part with exactly the access the owner gave it;
- switching an agent to another model or account is one click;
- an approval from any of them reaches the right person as a button.

This is the same problem T3 Code is solving. Every design choice in these
documents should be checked against this table: does it make this setup
easier, safer or clearer?

## What changes and what stays

| | Today | With chat |
|---|---|---|
| What runs on the machine | `claude` terminal UI inside tmux | `claude` driven over its JSON stream by a small Papaya runner |
| What the browser shows | terminal bytes (xterm) | a timeline of messages, tool calls, approvals |
| Survives hub restart / lost connection | yes (tmux) | yes (the runner keeps the agent alive and logs every event) |
| Session after a machine reboot | gone; start over or `/resume` by hand | one click: Papaya owns the session id and resumes it |
| Agent to agent | `papaya-say` types into the other pane and reads its screen | tools with delivery state, replies, and "needs a human" |
| Approvals | typed in the terminal | buttons, in the chat and as notifications |
| Seeing what changed | scroll the terminal | per-turn diff, revert |
| Machines, tailnet auth, teams, themes | as now | as now |

## Documents

1. [Architecture](01-architecture.md): the three parts (browser, hub, runner) and why.
2. [Protocols](02-protocols.md): Claude Code's JSON stream, the runner protocol, the browser socket, Codex.
3. [Data model](03-data-model.md): threads, runs, items, requests, storage, resume.
4. [Chat interface](04-chat-ui.md): layout, timeline, composer, approvals, status.
5. [Agent to agent](05-agent-to-agent.md): the tools, delivery rules, permissions.
6. [Machines and sessions](06-machines-sessions.md): accounts, import, resume, resource control, reconnect.
7. [Git](07-git.md): checkpoints, diffs, revert, worktrees.
8. [Implementation plan](08-implementation-plan.md): phases, tests, how the owner tries it, risks.
9. [Teams](09-teams.md): who may see, send, stop and approve; several people in one thread. Written by Neon.
10. [Memory and speed](10-performance-memory.md): every limit, and the budgets the tests enforce.
11. [Accounts, settings and switching models](11-accounts-models.md): several logins per machine, the model catalog and picker, where settings live, and starting in the autonomous mode by default.
12. [Review resolutions](12-review-resolutions.md): decisions on the reviewer's blocking findings. **Overrides the other documents where they differ.**
13. [Agents that start agents](13-orchestration.md): helpers, teams proposed by an agent and approved by a person, templates. Draft for review.
14. [How the interface should feel](14-interface-feel.md): the principles, the numbers, and a 25-point checklist every interface change is reviewed against.
15. [T3 Code study](t3-study.md): what was read, with file references.
16. `reviews/`: Neon's review of the first draft and its contract draft.

## Decisions taken in this plan

These are Henry's calls, made so the plan is concrete. Each is argued in the
linked document and can be changed before the phase that depends on it.

- **Drive the `claude` CLI directly from Go** over its `stream-json` input and
  output. No Node, no Agent SDK. ([Protocols](02-protocols.md))
- **A runner on each machine**, one small process per thread, owns the agent
  process and writes every event to a log on that machine. The hub attaches to
  it over SSH and can lose the connection without losing anything.
  ([Architecture](01-architecture.md))
- **The hub stays the single place the browser talks to.** T3 runs a server on
  every machine and the client connects to each; Papaya keeps its hub.
- **SQLite on the hub** for threads and timelines (pure-Go driver, no cgo).
- **Chat and terminal tabs live side by side.** A tab has a kind. Nothing is
  removed in this branch.
- **Preact for the chat views only.** The rest of the front end stays plain
  modules. ([Chat interface](04-chat-ui.md))
- **Agents can answer each other's questions but never each other's
  permission prompts.** ([Agent to agent](05-agent-to-agent.md))

## Decisions that are the owner's

1. **A runner binary on each machine.** Today Papaya installs only three shell
   scripts there. The plan needs one Go binary per machine, uploaded by the
   hub. Recommended: yes.
2. **How to try it.** Recommended: a second Papaya instance (`papaya-chat`) on
   the tailnet with its own state, so the Papaya you work in is never touched.
   It needs one Tailscale sign-in from you.
3. **Phase 0 uses your Claude subscription** for a handful of tiny test turns
   on the hub box, to confirm the protocol details marked unverified.
4. **Terms of use.** Anthropic's Agent SDK docs say third-party developers may
   not offer claude.ai login or its rate limits in their products without
   approval. You driving your own logged-in CLI on your own machines is not
   addressed there. Papaya is public and MIT, so the README should say users
   bring their own Claude Code install and account. T3 Code does the same thing
   openly. Your call whether that is enough.
5. **Scheduled tasks** would live in the hub, which goes against the standing
   rule that automations live where the work runs. Left out of v1; raise it
   when wanted.

- [16-cutover.md](16-cutover.md): cutover from the terminal version: blockers, order, readiness checklist.
