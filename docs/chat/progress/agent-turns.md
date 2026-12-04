# Turns the agent begins by itself

Status: built on branch `hub-agent-turns`, not merged. For the page author
and the security reviewer.

## The defect

People using chat saw this notice in conversations: "A line from the agent
could not be placed in the conversation and was left out." It came from the
Claude adapter (`internal/agent/claude/session.go`, `deliverPresupposed`):
a `result` arrived with no turn open. Papaya modelled every turn as started
by a message of ours; Claude Code also runs turns no message started.

## What the agent does (from a real runner log, described by shape only)

A long log of one thread (many processes, idle closes and resumes) was read
for line types and fields, never content. Results that no message of ours
preceded fall into these shapes:

1. **Log file boundary (not a defect).** The runner rotated its log file
   between a message and its result. The result names the message
   (`user_message_uuid`) and the earlier file holds it; read as one log, it
   is an ordinary turn. Counting per file makes it look orphaned.
2. **A background task finished after the turn ended.** After a turn's
   `result` and `command_lifecycle completed`, the agent writes
   `system/task_updated`, `system/task_notification` (status completed),
   `system/background_tasks_changed`, then a full turn: `system/init`
   **without** `user_message_uuids`, `system/status requesting`, assistant
   output, tool calls and results (tool results only; no injected user text
   line), and a `result` with `"origin": {"kind": "task-notification"}`,
   **no** `user_message_uuid`, `num_turns` 2. No `command_lifecycle` line.
3. **Empty turns after a resume, ahead of a queued message.** An idle close
   stopped background subagents (`task_notification` status stopped). The
   next message started a new process; the new process replayed the stopped
   notifications, reported our message `command_lifecycle queued` (not
   started), then ran two empty turns: `system/init` without
   `user_message_uuids`, then at once a `result` with origin
   `task-notification`, `num_turns` 0, no output at all. Then
   `command_lifecycle started` for our message and its normal turn.
4. **Our message's own result, left out (a consequence of 3).** Papaya had
   opened our message's turn when it was written. The first empty turn's
   result ended that turn early (completed, before it began); the second was
   left out with the notice; then our message's whole turn ran with no run
   open, and its real result (which does name the message) was left out too.

What tells them apart: a turn of the agent's own has a `system/init` with no
`user_message_uuids` and a `result` with an `origin` and no
`user_message_uuid`; ours have both naming the message. `num_turns` 0 and no
output in between marks an empty one. Background subagent output while no
turn runs carries `parent_tool_use_id` and no init. The earlier log of the
same thread had none of these shapes in use (no background task ended
outside a turn).

## The design

The adapter opens a turn of the agent's own when a `system/init` that names
no message is followed by the agent's own work (a model request, assistant
output, a tool result, a permission request; never a subagent's output, and
never while a message of ours is logged but not yet delivered), and reports
it as `agent.Update.AgentTurn` with a notice item that marks where it began.
The thread manager turns that into a run with origin `self` when no run is
active, so the thread shows working, Stop and idle close see it, and
messages sent meanwhile queue behind it. A `result` with an origin and no
message closes that turn (`TurnEnd.Self`), and when no turn of the agent's
own is open it ends nothing: it is absorbed quietly (the empty turns, and
any that ran ahead of our open turn). A message of ours delivered while the
agent's own turn runs is held, and its turn opens when the agent's ends. A
result with neither a message nor an origin and no turn open is still left
out, with a warning reworded to say what to do.

No schema step: `runs.origin` is a free text column; `self` is a new value.

## Authority

- The run carries no person's authority: `Decider.Authority` is `none`, and
  it writes no line of its own (no turn row, no mode row).
- Its `SenderMode` is the thread's stored permission mode, so its effective
  mode is the setting, never more; the existing fence on an observed mode
  above the setting still applies.
- Its approvals and questions are ordinary requests: answered only through
  `request.respond` by a caller who passes the existing checks
  (`MayApprove` for authority-bearing kinds, same process, not retired), and
  each answer row goes through the dispatch gate and expiry with the
  answerer's authorisation.
- Matching stays exact: only a `result` naming an origin and no message
  ends the agent's turn; a queued human message is never taken as its
  starter (output while one is pending opens nothing), and the agent's
  result never ends our message's turn.

## What the page receives

- A run (snapshot `runs`, `run` events) with `"origin": "self"`,
  `"status": "running"` (then `waiting`, `completed`, `interrupted` or
  `failed`), `startedAt` set, and `"userItemId"` naming the notice below.
  It has no user message.
- An item `{"type": "notice", "status": "completed", "runId": <that run>,
  "payload": {"level": "info", "text": ..., "cause": ...}}` placed just
  before the turn's first output. `cause` and `text`:
  - `task_finished`: "A background task finished, and the agent carried on by itself."
  - `resumed`: "The agent resumed by itself, without a new message."
  - `self`: "The agent carried on by itself."
  A page that ignores `cause` shows it as an ordinary notice. A page that
  reads it can draw "started by the agent" in place of the person's bubble.
- Sidebar: `activeRunId`, `activeRunStartedAt`, `status`, `queuedCount` and
  then `lastRunStatus` follow the run like any other.
- The remaining warning, for a result that matches nothing: "The agent
  reported the end of a turn that matches no message here, so it was left
  out. If an answer seems to be missing, ask the agent to repeat it."

## Tests

Synthetic recordings (invented content, real line shapes) in
`internal/agent/claude/testdata/agentturns/`: `task-turn`,
`task-turn-approval`, `task-turn-stop`, `resume-noop`. They sit outside the
glob of the real recordings, so the golden and command-reproduction tests
are unchanged.

- `internal/agent/claude/agentturn_test.go`: a background-task turn; empty
  turns ahead of a queued message; init then an empty result; a result that
  belongs to nothing (still warned); subagent output opens nothing; a
  message delivered during the agent's turn, and output while a message is
  only logged; stop during the agent's turn; replay whole and from every
  cut in the middle gives the same conversation.
- `test/chatflow/agentturn_test.go` (fake agent, real runner): the agent's
  turn as a run with origin `self`, its approval answered by a person, a
  message queued behind it and run after; Stop on it; hub restart while it
  waits for approval.

Results (Go 1.26 in a container): gofmt clean, build, vet, staticcheck
2026.2.2 clean; `go test ./internal/... ./cmd/... ./test/chatflow/...
./test/arch/...` all pass with no existing test changed; the new tests pass
10 times in a row and once under -race. On the code before this change the
new chatflow tests time out (no run of the agent's own ever appears) and
the new adapter tests fail (the agent's turn never opens; the empty turns
end the message's turn early and raise two warnings; the old warning text).
The adapter tests reach session internals, so on the old code they were run
with those references stubbed; the replay-determinism test and the subagent
subtest pass there too (they guard against regressions, not the defect).

## Open questions for the security reviewer

1. The agent's own turn runs in whatever mode the process was last brought
   to (the previous run's effective mode, at most the setting). Papaya
   cannot lower it first, since it writes nothing to start the turn. Is
   "at most the setting" enough, or should a process whose last run was
   capped below the setting be lowered back at that run's end?
2. Idle close does not wait for background tasks: `Session.IdleOK` (which
   counts them) is not consulted by the thread manager, so a thread idle
   for the idle time closes the agent and stops its background subagents
   (shape 3 started that way). Not changed here.
3. A subagent's output (`parent_tool_use_id` set) is shown as top-level
   items, inside or outside a turn. Not changed here.
4. If a message of ours is handed over in the instant the agent begins its
   own turn, the agent's turn runs inside that message's run (its items are
   attributed to it, and a Stop then stops the agent's turn, after which the
   message still runs). Not seen in the log; accepted as the safe side.
5. Interrupting a turn of the agent's own was built from the protocol's
   interrupt shape for ordinary turns; it was not recorded from a real
   agent.
