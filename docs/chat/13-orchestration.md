# 13. Agents that start agents

Status: **draft for review** by Sol (product and security), Neon and Henry2.
Not in the frozen contract yet.

## 13.1 The goal

Tonight the owner assembled a team by hand: opened a tab on each machine,
started an agent in each, and had the lead agent brief them one by one with a
shell tool. The goal is that he could instead say to one agent:

> "Build the chat interface. Put together the team you need."

and that agent could propose a team, start it once approved, brief each
member, track their work, and hand back the result. The same mechanism covers
the small case: an agent that needs a second pair of eyes starts one helper
and gets its answer.

T3 Code has the small case (`delegate_task`: a child task the caller owns,
woken when it completes) and a workflow engine for scripted cases. It has no
notion of a standing team, no cross-vendor roles, and no limits on fan-out.

## 13.2 What an agent can ask for

Three tools, added to the set in [05](05-agent-to-agent.md):

| Tool | What it does |
|---|---|
| `papaya_delegate` | Start a **helper**: a child thread the caller owns, for one task. Runs, replies, and is settled. |
| `papaya_team_propose` | Propose a **team**: several named agents with roles, machines, agent kinds, models and permission levels, plus a plan. Nothing starts until a person approves. |
| `papaya_team_status` | The state of the caller's team: each member's status, what it is waiting on, its last result. |

Starting anything is a request, not an action. What the agent sends:

```json
{
  "goal": "Chat interface for Papaya, first pilot",
  "members": [
    {"name": "Runner", "role": "Runner, SSH and storage",
     "machine": "hub", "agent": "gemini", "model": "…",
     "permMode": "accept-edits", "folder": "~/projects/papaya-chat-infra",
     "worktree": "chat-infra", "brief": "…"},
    {"name": "UI", "role": "Browser side", "machine": "hub",
     "agent": "claude", "account": "second", "model": "opus",
     "permMode": "accept-edits", "worktree": "chat-ui", "brief": "…"},
    {"name": "Reviewer", "role": "Product and strict review",
     "machine": "test workstation", "agent": "codex",
     "permMode": "supervised", "brief": "…", "writes": false}
  ],
  "rules": "Review before merge. One build at a time on the hub.",
  "budget": {"maxMembers": 4, "maxHours": 12}
}
```

## 13.3 What the person sees

**A team card** in the lead agent's thread:

- the goal;
- one row per proposed member: name, role, machine, agent kind and model,
  account, permission level, folder; each editable (change the model, move it
  to another machine, lower the permission, remove it);
- what it will cost in machine terms: "3 more agents on hub (2 of 4 slots
  free)", and a warning when a machine is already under pressure;
- the rules the lead proposes;
- **Start team**, **Start with changes**, **Decline** (with a reason the lead
  receives).

After approval, the sidebar shows the team as a group under the lead:

```
▾ Chat build            lead: Henry
   ● Henry     hub       working · reviewing B1
   ● Runner    hub       working · 12 m
   ◐ UI        hub       waiting for you (approval)
   ○ Reviewer  test ws   idle · 2 findings open
```

A **team view** opens from the group: members, who is waiting on whom, the
messages between them as one conversation, open approvals from any member in
one place, and a **Stop team** button.

**A helper** is lighter: one line in the caller's timeline, "Started helper
*Check the migration* on hub", which opens to the helper's thread. Whether a
helper needs approval is a setting per thread: `ask` (default), or `allow up
to N helpers on this machine at my permission level or lower`.

## 13.4 Rules

1. **A person approves every team, and every member in it.** An agent can
   never start an agent with more permission than itself, on a machine or
   account its owner has not allowed for it, or outside its owner.
2. **Ownership is a tree.** Every started agent has a parent. The owner of
   the root owns all of it. Stopping a parent offers to stop its children;
   deleting a team stops and settles every member.
3. **Limits are enforced by the hub, not asked for in a prompt:**
   depth 2 (a lead, members, and their helpers; helpers cannot start
   anything), at most 6 members per team and 3 live helpers per agent, the
   per-machine agent cap of [10](10-performance-memory.md), and the team's
   own budget (members, hours). Reaching a limit returns an explanation the
   agent can act on.
4. **Members are ordinary threads.** Everything else in this plan applies to
   them: approvals reach the person, diffs, idle close, limits, audit.
5. **Briefs are visible.** The text each member is started with is shown on
   the team card before approval and kept in the member's thread as its first
   message, attributed to the lead.
6. **Members talk through the tools in 05**, same owner only. The lead is
   woken by replies and by "needs a human" from any member, once.
7. **Approvals do not flow through the lead.** A member's permission request
   goes to a person. The lead learns that the member is waiting, not what to
   answer.
8. **A member can be any agent kind Papaya can run**, including a bridged
   terminal agent (Phase 3b) for kinds without an adapter yet.
9. **Teams across owners are not in v1** (12 T5). A teammate's agent can be a
   reviewer by the file-based route used tonight; a proper cross-owner member
   needs the consent design.

### Starting a team is not one step

From Neon's review of the runner and storage side:

- **Preflight before the card.** Before the person sees a team card, the hub
  checks each proposed member: the agent kind is installed and signed in on
  that machine, a slot is free under the machine's agent cap, there is disk
  for a worktree. Failures show on the card next to the member, not after
  Start.
- **Members start one at a time per machine.** Worktree creation and agent
  start are serialised per machine so four members do not stampede a small
  box. Each member has a provisioning state on the card: pending, starting,
  running, failed (with the reason and Retry).
- **A partly started team is a valid state.** The lead is told which members
  are running and which failed; it can proceed, or ask for a replacement.
- **One writer per folder.** Two members that write may not share a folder
  unless each has its own worktree. The hub refuses the proposal otherwise.
- **The budget is enforced.** When `maxHours` is reached the hub pauses the
  team (no new turns start; running turns finish), tells the lead and the
  person, and offers Extend or Stop.

## 13.5 Templates

A team that worked can be saved as a template: roles, agent kinds, models,
permission levels, rules, and the brief each role gets, with the goal left
blank. "Start a team from *Build with review*" fills the card; the person
edits and approves as usual. Templates belong to the owner and can be shared
with teammates as text.

The first template is the team that built this: lead, infrastructure, UI,
reviewer.

## 13.6 What it needs

- `threads.parent_thread_id` (already in the model) and a `teams` table:
  id, owner, lead thread, goal, rules, budget, state, created, ended.
  `team_members`: team, thread, name, role, brief.
- A request kind `team` (authority-bearing: person only) carrying the
  proposal; its answer may carry edits.
- The three tools, served through the runner like the others.
- The new-thread path callable by the hub on an approved proposal, including
  worktree creation.
- Sidebar grouping and the team view.

## 13.7 Order

1. `papaya_delegate` with approval, same machine, same or lower permission.
   This is T3's small case and needs only what Phase 3 builds.
2. `papaya_team_propose`, the team card, the group in the sidebar.
3. The team view and Stop team.
4. Templates.

None of it is in the first pilot.

## 13.8 Open questions for the review

1. Should a lead be able to **change** a running team (add a member, raise a
   member's model) with a new approval card, or must it propose a new team?
2. A member that finishes its role: settle it automatically, or keep it idle
   until the team ends? Idle agents cost nothing after idle close.
3. Should `allow up to N helpers` exist at all, or should every start be
   approved until there is evidence the cards are noise?
4. What stops a lead from splitting one risky action into pieces done by
   members at a lower permission level each? (Proposed: the audit trail shows
   the tree; no technical prevention.)
5. Budget: hours and members are easy. Is a token or cost budget worth
   building, given subscriptions rather than metered keys?
6. How does the person brief a team **member** directly without confusing the
   lead? (Proposed: allowed; the lead is told "the owner spoke to Runner".)
