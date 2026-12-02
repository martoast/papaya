# 3. Data model

T3 Code's model is large: commands, events, projections, an outbox, attempts,
execution nodes, provider threads and turns. It is built for many providers,
forks, rollbacks and workflows. Papaya takes the parts that carry the chat and
leaves the rest. Where this document simplifies, it says what was dropped.

## 3.1 Where the truth lives

| Data | Lives in | Why |
|---|---|---|
| Every line the agent wrote and every line sent to it | `events.ndjson` on the machine (the runner's log) | Survives the hub; complete; cheap |
| The conversation as Claude sees it | Claude's own transcript on the machine | Needed for `--resume` |
| Threads, runs, timeline items, requests | SQLite on the hub | What the browser reads; searchable across machines |
| Attachments | Files on the hub, copied to the machine when sent | See [Chat interface](04-chat-ui.md) |
| Checkpoints | Hidden git refs in the repository on the machine | See [Git](07-git.md) |

The hub's tables are a **projection** of the runner log. If the hub database
is lost, a thread's timeline can be rebuilt by replaying its log through the
adapter. That is also the main test technique (see the plan).

## 3.2 Tables

SQLite, one file `papaya.db` in the state directory, pure-Go driver, WAL mode.

```sql
machines     -- stays in settings.json for now; referenced by name

threads(
  id TEXT PRIMARY KEY,          -- t_<uuid>; Papaya's id
  owner TEXT NOT NULL,          -- tailnet login, as terminal sessions have today
  name TEXT,                    -- "Henry", "Boxly": the agent's name, unique per owner when set
  title TEXT,                   -- generated from the first message
  machine TEXT NOT NULL, ssh_user TEXT NOT NULL,
  cwd TEXT NOT NULL, worktree_path TEXT, branch TEXT,
  agent TEXT NOT NULL,          -- 'claude' | 'codex'
  account TEXT,                 -- config dir label, see Machines and sessions
  model TEXT, effort TEXT,
  perm_mode TEXT NOT NULL,      -- supervised | accept-edits | auto | full | plan
  native_session_id TEXT,       -- Claude's session uuid, chosen by Papaya
  native_opened INTEGER NOT NULL DEFAULT 0,   -- 1 once a turn has been stored: resume from then on
  status TEXT NOT NULL,         -- see 3.4
  active_run_id TEXT, pending_request_id TEXT,
  last_error TEXT, last_error_class TEXT, limit_reset_at INTEGER,
  last_seq INTEGER NOT NULL DEFAULT 0,        -- last event sequence of this thread
  runner_seq INTEGER NOT NULL DEFAULT 0,      -- last runner log line applied
  context_tokens INTEGER, context_window INTEGER,
  parent_thread_id TEXT,        -- set for delegated children
  pinned_at INTEGER, settled_at INTEGER, archived_at INTEGER,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL
);

runs(
  id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
  user_item_id TEXT NOT NULL,
  status TEXT NOT NULL,         -- queued | starting | running | waiting | completed | interrupted | failed
  queue_pos INTEGER,            -- only while queued
  origin TEXT NOT NULL,         -- human | agent | wake | schedule
  sender_thread_id TEXT,        -- when origin = agent
  output_schema TEXT,           -- when a structured reply was asked for
  output_json TEXT,
  requested_at INTEGER, started_at INTEGER, completed_at INTEGER,
  failure_json TEXT, usage_json TEXT, checkpoint_before TEXT, checkpoint_after TEXT,
  UNIQUE(thread_id, ordinal)
);

items(
  id TEXT PRIMARY KEY,          -- derived from the agent's own ids, so replays are idempotent
  thread_id TEXT NOT NULL, run_id TEXT,
  pos INTEGER NOT NULL,         -- run ordinal * 1e6 + n: stable order
  type TEXT NOT NULL, status TEXT NOT NULL,
  parent_id TEXT,               -- subagent nesting
  streaming INTEGER NOT NULL DEFAULT 0,
  payload_json TEXT NOT NULL,   -- the type-specific fields
  body_ref TEXT,                -- large tool output stored outside the row
  started_at INTEGER, completed_at INTEGER, updated_at INTEGER NOT NULL,
  UNIQUE(thread_id, pos)
);

requests(
  id TEXT PRIMARY KEY, thread_id TEXT NOT NULL, run_id TEXT, item_id TEXT,
  kind TEXT NOT NULL,           -- command | file-change | file-read | tool | question | mcp-signin
  status TEXT NOT NULL,         -- pending | resolved | cancelled | expired
  native_id TEXT NOT NULL,      -- the agent's request_id
  payload_json TEXT NOT NULL, answer_json TEXT,
  answered_by TEXT,             -- tailnet login or 'agent:<thread>'
  created_at INTEGER NOT NULL, resolved_at INTEGER
);

events(
  seq INTEGER PRIMARY KEY AUTOINCREMENT, thread_id TEXT NOT NULL,
  type TEXT NOT NULL, payload_json TEXT NOT NULL, at INTEGER NOT NULL
);                              -- replay window only; pruned after a day

attachments(
  id TEXT PRIMARY KEY, thread_id TEXT, owner TEXT NOT NULL,
  name TEXT NOT NULL, mime TEXT NOT NULL, size INTEGER NOT NULL,
  path TEXT NOT NULL, remote_path TEXT, sent INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL
);

agent_messages(                 -- agent-to-agent mail, see Agent to agent
  id TEXT PRIMARY KEY, request_key TEXT UNIQUE,
  from_thread TEXT NOT NULL, to_thread TEXT NOT NULL,
  text TEXT NOT NULL, expect_reply INTEGER NOT NULL, output_schema TEXT,
  state TEXT NOT NULL,          -- queued | delivered | replied | needs_human | failed
  run_id TEXT, reply_text TEXT, reply_json TEXT, hop INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL, replied_at INTEGER
);
```

`sessions.json` keeps holding terminal tabs. A chat tab in the grid refers to
a thread id.

## 3.3 Timeline items

Every item has: `id`, `threadId`, `runId`, `pos`, `type`, `status`
(`pending`, `running`, `waiting`, `completed`, `failed`, `cancelled`,
`interrupted`), `parentId`, `startedAt`, `completedAt`.

| Type | Extra fields | From Claude |
|---|---|---|
| `user_message` | `text`, `attachments[]`, `intent` (`turn`, `queued`, `steer`), `sender {kind, name, threadId}` | what Papaya sent |
| `assistant_message` | `text`, `streaming`, `final` | text blocks |
| `reasoning` | `text`, `streaming` | thinking blocks |
| `command` | `input`, `output` (tail), `exitCode`, `outputBytes`, `background` | `Bash` tool_use and its result |
| `file_change` | `path`, `additions`, `deletions`, `diff`, `kind` | `Edit`, `Write`, `MultiEdit`, `NotebookEdit` |
| `file_read` | `path`, `range`, `isImage` | `Read` |
| `search` | `pattern`, `resultCount` | `Grep`, `Glob` |
| `web` | `query` or `url`, `resultCount` | `WebSearch`, `WebFetch` |
| `tool` | `name`, `server`, `input`, `output` | every other tool, MCP included |
| `todo_list` | `steps[] {text, status}` | `TodoWrite` |
| `plan` | `markdown` | `ExitPlanMode` |
| `subagent` | `name`, `prompt`, `progress`, `result`, `childThreadId` | `Agent`/`Task` and `task_*` system lines |
| `approval` | `requestId`, `kind`, `title`, `detail`, `options[]`, `decision` | `can_use_tool` |
| `question` | `requestId`, `questions[]`, `answers` | `can_use_tool` for `AskUserQuestion` |
| `notice` | `level`, `text` | `system` informational lines, MCP sign-in needed |
| `error` | `class`, `message`, `retry {attempt, max, delayMs}`, `resetAt` | failed `result`, `api_retry`, rate limit |
| `compaction` | `beforeTokens`, `afterTokens`, `summary` | `compact_boundary` |
| `checkpoint` | `ref`, `files[] {path, kind, additions, deletions}` | taken by Papaya at turn end |
| `interrupt` | `by`, `forced` | stop requests and their result |
| `agent_message` | `from`, `messageId`, `state` | agent-to-agent mail shown in the receiver |

Item ids are derived, not random: `claude:<message id>:text:<index>`,
`claude:tool:<tool_use_id>`, and so on. Replaying the same log lines produces
the same ids and overwrites the same rows, which is what makes "replay from
sequence N" safe to repeat.

Dropped from T3's list for v1: `handoff`, `fork`, `thread_created`,
`secret_request`, `link_request`, `feedback_request`, `html-render`, `mcp-app`.

## 3.4 States

Thread status shown in the sidebar is derived from its latest run and pending
request:

```
idle ──send──► starting ──init──► running ──result──► idle (unread until opened)
                                   │   ▲
                         request   ▼   │ answered
                                 waiting
running ──stop──► stopping ──result/exit──► idle
running ──agent exits / error──► failed
running ──rate limit rejected──► limited (with reset time)
any ──machine unreachable──► offline (keeps its previous status underneath)
```

- `starting` carries a phase from real signals only: `preparing machine`
  (runner upload), `launching` (process started), `loading tools` (after
  `initialize` returns, while MCP servers register), `connecting` (first
  `status: requesting`). The phase clears on the first real output.
- `waiting` means a request is pending. The row shows which kind: approval or
  question.
- Stop: the UI shows "Stopping" with a timer. If no end arrives in 15 s it
  offers Force stop, which kills the process tree through the runner.
- A usage limit is a failed run with `class: usage_limit` and a reset time,
  not a separate machine. The thread shows "Limited until 3:40 PM" with
  "resume at reset".

## 3.5 Queue and steering

- A message sent while a run is active becomes either a **steer** (delivered
  into the running turn with `priority: next`) or a **queued run** (a `runs`
  row with `status: queued` and its own user message item).
- Default is queue; the composer toggles per message. An agent-to-agent
  message always queues unless the sender asked to steer.
- A steer is marked delivered when Claude echoes its uuid. If the turn ends
  first, the steer becomes the next queued run instead of being lost.
- When a run ends, the oldest queued run starts. A stop pauses the queue; the
  user resumes it.

## 3.6 Sequences and resume

Two different sequence numbers exist and must not be confused:

- **Runner sequence**: position in a thread's `events.ndjson`. Used between
  hub and runner. `threads.runner_seq` is the last line applied.
- **Event sequence**: `events.seq` on the hub. Used between hub and browser.

Applying one runner line is a single SQLite transaction: update items,
requests, run and thread; insert the resulting events; advance `runner_seq`.
A crash between lines leaves nothing half-applied, and reattaching with
`--after runner_seq` continues exactly where it stopped.

Streaming text is the exception to "store every update". While an item is
streaming, the hub keeps the growing text in memory and writes the row at most
every 250 ms and at the end. Browsers get the in-memory version every 50 ms.
If the hub crashes mid-stream it rebuilds the text from the runner log.

Retention: `items` and `requests` are kept until the thread is deleted.
`events` is a replay buffer and is pruned after one day; a browser asking for
an older sequence gets a snapshot. Runner logs are kept while the thread
exists and deleted with it.

## 3.7 The adapter interface

The smallest interface that fits both Claude and Codex:

```go
type Adapter interface {
    Kind() string
    Capabilities() Caps // Steer, Interrupt, Resume, Images, Subagents, Plans, Questions, LiveModelSwitch
    // LaunchSpec builds what the runner needs to start or resume the agent.
    LaunchSpec(t Thread, opt LaunchOptions) (runner.Spec, error)
    // NewSession wraps an attached runner stream.
    NewSession(t Thread, rw runner.Conn) Session
}

type Session interface {
    // Apply feeds one runner log line and returns what changed.
    // It must be deterministic: same lines in, same updates out.
    Apply(line runner.Line) ([]Update, error)

    StartTurn(in TurnInput) error                 // runID, messageID, text, attachments
    Steer(messageID, text string, att []Attachment) error
    Interrupt() error
    Respond(nativeRequestID string, r Response) error  // decision, feedback, answers, scope
    SetModel(model string) error
    SetPermissionMode(mode string) error
    SetMCPServers(servers map[string]MCPServer) error
}

// Update is one of: ItemUpsert, RequestUpsert, RunUpdate, ThreadUpdate
// (native session id, model, context usage, limits), SteerUpdate,
// OutputDelta (not stored), TurnEnd{Status, Failure}.
```

`Apply` being a pure function of the log is the property everything else
leans on: rebuild after a crash, replay tests from recorded fixtures, and
re-deriving a timeline after an adapter fix.

T3's interface has more: `forkThread`, `rollbackThread`, `compactThread`,
`injectHistory`, about 60 capability flags. Fork and rollback are left for a
later phase; compaction is the `/compact` command typed as a message.
