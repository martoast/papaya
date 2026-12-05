# 2. Protocols

Three wire formats matter: the agent's own (Claude Code first), the one between
hub and runner, and the one between hub and browser.

Source labels used below: **help** = seen in `claude --help` (CLI 2.1.334 on
the hub box); **sdk** = read in the source of `@anthropic-ai/claude-agent-sdk`
0.3.334; **doc** = official documentation; **t3** = read in T3 Code;
**unverified** = to be confirmed in Phase 0.

## 2.1 Claude Code over stdin and stdout

The Agent SDK is a thin wrapper that spawns the `claude` binary and exchanges
newline-delimited JSON with it. Papaya does the same from Go.

### Launch

```
claude --output-format stream-json --input-format stream-json --verbose \
       --include-partial-messages \
       --permission-prompt-tool stdio \
       --session-id <uuid>            # first open
       --resume <uuid>                # every later open
       --permission-mode <mode> --model <model> \
       --add-dir <dir> ... --setting-sources user,project,local
```

- The SDK passes exactly these format flags and does not pass `-p` (sdk).
  Help says the stream formats "only work with --print". Whether `-p` is
  needed when spawning by hand is **unverified**; Phase 0 settles it.
- `--permission-prompt-tool stdio` is what makes the CLI ask the host for
  permission over the stream. It is hidden from help but referenced in the
  docs (doc). `--permission-prompts host` is the visible spelling (help);
  which one to use is **unverified**.
- Permission modes (help): `manual`, `acceptEdits`, `auto`, `plan`, `dontAsk`,
  `bypassPermissions`.
- The system prompt addition is not a flag in the SDK path: it travels in the
  `initialize` control request as `appendSystemPrompt` (sdk).
  `--append-system-prompt` also exists as a flag (help).
- Environment the SDK sets: `CLAUDE_CODE_ENTRYPOINT=sdk-ts`. Papaya would
  set `CLAUDE_CODE_ENTRYPOINT=papaya`, as T3 sets `t3-code`. Whether the CLI
  changes any control-protocol behaviour on this value is **unverified**;
  Phase 0 checks it and falls back to `sdk-ts` if so.
- Full access (`bypassPermissions`) also needs
  `--allow-dangerously-skip-permissions` at launch (t3). A thread that may
  ever be switched to full access must be launched with it.

### What the agent writes (stdout)

One JSON object per line. The ones Papaya must handle:

| `type` | Meaning | Key fields |
|---|---|---|
| `system` / `init` | Session is up | `session_id`, `cwd`, `tools`, `mcp_servers`, `model`, `permissionMode`, `slash_commands`, `skills`, `claude_code_version`, `capabilities` |
| `system` / `status` | e.g. requesting, compacting | status text |
| `system` / `compact_boundary` | Context was compacted | `compact_metadata {trigger, pre_tokens}` |
| `system` / `api_retry` | A request is being retried | attempt, delay |
| `system` / `task_started`, `task_progress`, `task_notification` | Subagent and background task lifecycle | task id, summary |
| `stream_event` | Token-level stream | `event` (a Messages API stream event), `parent_tool_use_id` |
| `assistant` | A complete assistant message | `message` (content blocks: text, thinking, tool_use), `parent_tool_use_id`, `uuid` |
| `user` | Tool results, and echoes of host input | `message` (tool_result blocks) |
| `result` | A turn ended | `subtype` (`success`, `error_during_execution`, `error_max_turns`, ...), `is_error`, `result`, `usage`, `total_cost_usd`, `num_turns`, `permission_denials` |
| `rate_limit_event` | Subscription limits | `rate_limit_info {status, resetsAt, rateLimitType, utilization}` |
| `control_request` | The agent asks the host something | `request_id`, `request {subtype, ...}` |
| `control_response` | Answer to a host request | `response {subtype, request_id, ...}` |
| `keep_alive`, `tool_progress`, `prompt_suggestion`, ... | Minor | |

Rules for the adapter:

- Unknown types and unknown fields are ignored, never an error. The format
  gains fields with most CLI releases.
- Feature detection uses `system/init.capabilities`, not version strings (doc).
- A `result` is not always the end of activity: a background task finishing
  can start another turn (doc).

### What the host writes (stdin)

A user message:

```json
{"type":"user","message":{"role":"user","content":"List files"},
 "parent_tool_use_id":null,"uuid":"<uuid chosen by Papaya>","priority":"next"}
```

- `content` is a string or a list of content blocks. Images go in as Messages
  API image blocks (sdk).
- `priority` is `now`, `next` or `later` (sdk). T3 uses `next` for steering
  because `now` cancels tool calls in flight (t3).
- The `uuid` is ours. Claude echoes it when it accepts a steer, which is how
  the UI can say "read" or "not confirmed" (t3).

### The control protocol

Both sides can send requests. Envelope (sdk):

```json
{"type":"control_request","request_id":"r1","request":{"subtype":"initialize", ...}}
{"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{...}}}
{"type":"control_response","response":{"subtype":"error","request_id":"r1","error":"..."}}
{"type":"control_cancel_request","request_id":"r1"}
```

Host to agent, the ones v1 uses:

| Subtype | Use |
|---|---|
| `initialize` | First message. Carries `appendSystemPrompt`, hooks. The response lists commands, models, account, and `pending_permission_requests`. |
| `interrupt` | Stop the current turn. |
| `set_permission_mode {mode}` | Change mode without restarting. |
| `set_model {model}` | Change model without restarting. |
| `mcp_set_servers` | Register MCP servers after boot, so tokens never appear in the process arguments. |
| `get_context_usage` | Context window numbers for the thread header. |
| `rewind_files {user_message_id}` | Claude's own file rewind (v1 uses git checkpoints instead). |
| `stop_task {task_id}` | Stop one background task. |

Agent to host:

| Subtype | Use |
|---|---|
| `can_use_tool` | A permission request. Fields: `tool_name`, `input`, `tool_use_id`, `permission_suggestions`, `title`, `description`, `decision_reason`, `agent_id` and more. |
| `hook_callback` | A hook registered in `initialize` fired. |
| `elicitation` | An MCP server wants input (e.g. sign-in). Default answer: decline. |
| `mcp_message` | Only for in-process MCP servers. Not used: Papaya's MCP server is HTTP. |

Answering a permission request (sdk):

```json
// allow
{"behavior":"allow","updatedInput":{...},"updatedPermissions":[...],"toolUseID":"toolu_01"}
// deny
{"behavior":"deny","message":"Not on main.","interrupt":false,"toolUseID":"toolu_01"}
```

`updatedPermissions` with destination `session` is what "always allow this
session" sends (t3). `interrupt:true` is what Cancel sends.

Leaving plan mode is also a `can_use_tool`, for `tool_name:"ExitPlanMode"`,
carrying the plan. T3 stores the plan as a card and answers **deny** with a
message telling the agent to stop and wait for the person (t3). If the adapter
does not answer it, plan mode hangs.

Two more cases the adapter must handle or cards get stuck:

- `control_cancel_request` from the agent withdraws a request it sent (for
  example when the turn was interrupted). The matching request becomes
  `cancelled` and its card closes.
- The `initialize` response lists `pending_permission_requests`. After a
  reattach or a resume, these are matched against stored requests: unknown
  ones are created, stored ones that are no longer listed are cancelled.

A question to the user is a normal `can_use_tool` with
`tool_name:"AskUserQuestion"`. The answer is an allow whose `updatedInput` is
`{questions: <the original>, answers: {"<question text>": "<chosen label>"}}`
(doc). Multi-select answers are joined with `", "`.

### A complete exchange

`>` is Papaya to Claude, `<` is Claude to Papaya. Shapes from the SDK source;
values illustrative.

```
> {"type":"control_request","request_id":"r1","request":{"subtype":"initialize","appendSystemPrompt":"..."}}
< {"type":"control_response","response":{"subtype":"success","request_id":"r1","response":{"commands":[],"models":[],"pending_permission_requests":[]}}}
> {"type":"user","message":{"role":"user","content":"List files"},"parent_tool_use_id":null,"uuid":"6f1c..."}
< {"type":"system","subtype":"init","session_id":"9a2e...","cwd":"/srv/app","model":"...","permissionMode":"default","tools":["Bash","Read"]}
< {"type":"stream_event","event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"I'll"}},"session_id":"9a2e..."}
< {"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_01","name":"Bash","input":{"command":"ls"}}]},"uuid":"..."}
< {"type":"control_request","request_id":"c7","request":{"subtype":"can_use_tool","tool_name":"Bash","input":{"command":"ls"},"tool_use_id":"toolu_01"}}
> {"type":"control_response","response":{"subtype":"success","request_id":"c7","response":{"behavior":"allow","updatedInput":{"command":"ls"},"toolUseID":"toolu_01"}}}
< {"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_01","content":"README.md\nmain.go"}]}}
< {"type":"result","subtype":"success","is_error":false,"num_turns":2,"result":"README.md main.go","usage":{},"session_id":"9a2e..."}
```

Unverified in this example: whether `system/init` arrives before or after the
first user message, and the format of the agent's own request ids.

### Session files

- Transcripts live at
  `$CLAUDE_CONFIG_DIR (default ~/.claude)/projects/<slug>/<session-id>.jsonl`,
  where slug is the cwd with every non-alphanumeric character replaced by `-`
  (doc, sdk). Kept 30 days by default (`cleanupPeriodDays`).
- The entry format is "internal to Claude Code and changes between versions"
  (doc). Papaya reads only what import needs (cwd, session id, title, and the
  plain user and assistant text), and tolerates anything else.
- `--resume <id>` fails with `No conversation found with session ID: <id>`
  when the transcript is gone, expired, under another config dir, or present
  in more than one project (doc).
- Two processes resuming the same id write to one file and lose messages
  (doc). Papaya must never resume a session that is live elsewhere.

### What can break

- The control protocol is described only in the SDK's type definitions, not in
  a protocol specification. Several flags Papaya needs are hidden from help.
- The SDK is released in lockstep with the CLI (0.3.334 with 2.1.334), so
  changes can land on any release.

Mitigations: tolerate unknown input; keep recorded fixtures from the real CLI
and replay them in tests; show the CLI version per machine and warn when it is
newer than the newest one tested; keep the adapter in one package so a format
change is one place.

## 2.1b Verified against the real CLI (Phase 0, 2026-12-01)

Run by Henry on the hub box with `claude` 2.1.334, model haiku, eight
scenarios, about $0.02 in all. Raw recordings (scrubbed) are the fixtures in
`internal/agent/claude/testdata/`. Everything in 2.1 marked unverified is
settled here; where this section and 2.1 differ, this section is right.

**Launch**

- `-p` is **not** needed. `claude --output-format stream-json --input-format
  stream-json --verbose --include-partial-messages --permission-prompt-tool
  stdio --permission-mode default --session-id <uuid>` starts and waits on
  stdin.
- `--session-id <uuid>` is honoured: the session id in every line is ours.
  A second process with `--resume <uuid>` continues the conversation (it
  remembered the earlier turns).
- `CLAUDE_CODE_ENTRYPOINT=papaya` works; nothing in the control protocol
  changed because of it.
- The process must not inherit the parent's `CLAUDE*` variables. The spike
  removed all of them.
- Boot to the `initialize` answer took about 11 s cold and 1.4 s warm on the
  hub box.

**Order of lines**

1. We send `initialize`; the answer carries `commands`, `models` (aliases
   `default`, `opus`, `fable`, `sonnet`, `haiku` plus full ids), `account`,
   `capabilities`, `current_permission_mode`, `session_state`, `pid`.
2. We send a user message with our `uuid`.
3. `command_lifecycle` `queued`, then `started`, both carrying
   `command_uuid` = our uuid.
4. **`system/init` arrives only now**, after the first user message.
5. `system/status` with `status:"requesting"` and `user_message_uuids`.
6. `stream_event` lines, `assistant` and `user` lines, possibly
   `control_request`s.
7. `result`, then `command_lifecycle` `completed` for our uuid.

**`command_lifecycle` is the delivery receipt** and was not in the plan.
States seen: `queued`, `started`, `completed`, `cancelled`. It is keyed by the
uuid we put on the user message, so the hub knows exactly when a queued
message or a steer was taken, without guessing from echoes.

**Stream events seen:** `message_start`, `content_block_start` (kinds `text`,
`thinking`, `tool_use`), `content_block_delta` (`text_delta`,
`thinking_delta`, `signature_delta`, `input_json_delta`),
`content_block_stop`, `message_delta`, `message_stop`. Also
`system/thinking_tokens` with a running estimate.

**Permission requests**

- A read-only command (`ls`) in `default` mode does **not** ask: it just runs.
  `touch d.txt` asks.
- The request carries `tool_name`, `display_name`, `input`, `description`,
  `tool_use_id`, `permission_suggestions` (rules to add, directories to add,
  `setMode acceptEdits`, each with a `destination` of `session` or
  `localSettings`), and `blocked_path` when a path is the reason.
- Allow with `{behavior:"allow", updatedInput, toolUseID}`: the tool ran.
- Deny with `{behavior:"deny", message, toolUseID}`: the model got the message
  and the final `result` lists the call under `permission_denials`.

**Question.** `AskUserQuestion` arrives as `can_use_tool` with
`requires_user_interaction: true` and `input.questions[]` (`question`,
`header`, `options[{label, description}]`, `multiSelect`). Answering with
allow and `updatedInput: {questions, answers: {"<question text>": "<label>"}}`
worked: the model reported the chosen option.

**Plan mode.** With `--permission-mode plan` the model's `ExitPlanMode` arrives
as `can_use_tool` with `input.plan` (Markdown) and `input.planFilePath`.
Denying it with a "wait for the user" message ended the turn cleanly with the
plan presented.

**Stop.** `interrupt` during a running `sleep 40`:

- the control response is `{still_queued: []}`;
- a `result` with `subtype:"error_during_execution"`, `is_error:true`;
- `command_lifecycle` `cancelled` with `idle:true`;
- the process stays alive, and the next user message runs normally.

**Steer.** A second user message with `priority:"next"` sent while a tool was
running: `queued` at once, `started` when the tool finished, and the model
obeyed it in the same turn. Its `completed` arrives before the original
message's `completed`.

**Live changes**

- `set_permission_mode {mode}` → `{mode}`, plus a `system/status` line with
  the new `permissionMode`.
- `set_model {model:"sonnet"}` → `{model:"claude-sonnet-5-5"}` (the alias is
  resolved).
- `mcp_set_servers {servers}` → `{added, removed, errors}`. An unreachable
  server is reported in `errors` and does not fail the call.
- `mcp_status` → every server with its status **and its full config,
  including headers**. Never log or forward this response unfiltered.
- `get_context_usage` → `{categories[{id, name, tokens, kind}], …}`. It took
  about 20 s to answer; call it lazily, never on a path that waits.

**Rate limits.** `rate_limit_event.rate_limit_info` has `status`,
`resetsAt`, `rateLimitType` (`seven_day` seen), `overageStatus`, and
`unifiedWindows.<window>.{utilization, resetsAt, status}`.

**Background commands.** A foreground Bash call produces
`system/task_started` (`task_id`, `tool_use_id`, `task_type:"local_bash"`,
`is_backgrounded:false`, `description`) and `system/task_notification`
(`status`, `duration_ms`, `output_file`). `output_file` was empty for a
foreground command, so **live output tailing needs a backgrounded command or
another source: still open**, as 04 section 4.3 says.

**Data that must be scrubbed before anything is stored or shown outside the
owner's view:** the `initialize` answer (`account`, organisation id,
installed commands and skills), `system/init` (`memory_paths`,
`messaging_socket_path`, `plugins`, `skills`, `mcp_servers`), and
`mcp_status` (server configs with headers).

**Phase 0b (same day): a tool server over stdio, and an inline image.**

- `mcp_set_servers` with `{"papaya": {"type": "stdio", "command": …, "args":
  […], "env": {…}}}` answers `{added: ["papaya"], errors: {}}`. The agent
  starts the command as its own child; the `env` values reach it and the
  arguments are passed as given. No extra file descriptors are inherited by
  that child, which is why the tool channel cannot be an inherited descriptor
  ([12 T4](12-review-resolutions.md)).
- The agent first sends the server a `server/discover` request, then
  `initialize`, `notifications/initialized`, `tools/list`. A tool server must
  answer methods it does not know with an empty result or a proper error, not
  silence.
- **Calling such a tool asks permission**: `can_use_tool` with
  `tool_name: "mcp__papaya__papaya_agents"`, `mcp_server: {name, source:
  "dynamic"}`, and `server_policy_ask_only: true`. So Papaya's own tools would
  interrupt the person on every call unless the hub answers these itself: the
  adapter recognises a request for a tool of Papaya's own server and the hub
  allows it at once, after its own policy check for that call. They are never
  shown as approval cards.
- An image sent as a base64 `image` block ahead of the text was read
  correctly (a red square: "Red"). The model also tried to `Read` the path
  given in the "[Attached image … is saved at: …]" line, which asks
  permission when the path is outside its folder: the attachments directory
  must be passed with `--add-dir`, as planned.

**Still unverified:** `control_cancel_request` from the agent, PDF blocks in a
user message, `pending_permission_requests` after a resume with a
request open, subagent lines, compaction lines, what a crash mid-turn leaves
behind.

## 2.2 Hub and runner

Transport: an SSH exec channel running `papaya-runner attach`. Newline-delimited
JSON both ways.

Runner to hub:

```json
{"k":"hello","runner":"0.1.0","thread":"t_...","state":"running|idle|stopped","lastSeq":412,"agentPid":1234}
{"k":"line","seq":413,"t":1764600000000,"src":"agent","line":{...}}
{"k":"synced","seq":412}
{"k":"ack","id":"w1","seq":414,"deduped":false}   // answer to a write: the sequence it was logged at
{"k":"state","state":"stopped","reason":"idle|exit|killed","code":0}
{"k":"err","msg":"..."}
```

Hub to runner:

```json
{"k":"attach","gen":7}                                    // first frame; newest generation is the writer
{"k":"write","id":"w1","line":{...},"redact":["/request/servers/papaya/headers/Authorization"]}
{"k":"idle_ok","v":true}                                  // the hub's view of whether closing is safe
{"k":"tail","id":"o1","path":"/tmp/…","from":0}             // follow a file on the machine (live command output); answers with "tail" frames, never logged
{"k":"untail","id":"o1"}
{"k":"stop","force":false}
{"k":"ping"}
```

Rules:

- `attach --after N` replays every stored line with `seq > N`, then sends
  `synced`, then follows. The hub drops any line it has already applied.
- Every `write` is logged as a `src:"hub"` line before it reaches the agent
  and acknowledged with its sequence number, so the log is a complete record
  of the conversation in both directions.
- **Secrets never reach the log.** A write can name JSON paths to redact.
  The runner sends the real line to the agent and stores the line with those
  values replaced by `"[redacted]"`. The MCP bearer token in
  `mcp_set_servers` is the case that needs it: without this the token would
  sit in plain text on disk and be replayed to every later attach.
- More than one `attach` at a time is allowed (hub restart overlap), but only
  the newest generation may write; the others are read-only. A write whose
  `id` was already applied is acknowledged and ignored.
- A heartbeat line every 20 s keeps idle SSH channels and proxies open.

The launch spec given to `start`:

```json
{"thread":"t_...","agent":"claude","argv":["claude","--output-format","stream-json", "..."],
 "cwd":"/home/dev/projects/x","env":{"CLAUDE_CONFIG_DIR":"...","CLAUDE_CODE_ENTRYPOINT":"papaya"},
 "unsetEnv":["CLAUDECODE","CLAUDE_CODE_SESSION_ID","TMUX","TMUX_PANE"],
 "idleCloseSec":600,"scope":{"cpuWeight":10,"memoryMax":"auto"}}
```

The hub builds `argv`; the runner does not know what the flags mean.

## 2.3 Hub and browser

> The exact shapes are the Go types in `internal/agent/wire.go` and
> `internal/agent/types.go`, checked against the fixtures by
> `TestFixturesMatchContract`. Where the tables below differ from those
> files, the files are right: streaming text travels in `thread.stream`
> frames (no sequence), committed changes in `thread.event` frames whose
> `event` is `{kind, payload}`; every state-changing command carries
> `clientId`; a refused or ended subscription is answered with
> `thread.closed {threadId, code}`.

Chat uses a new WebSocket, `GET /ws/chat`, separate from the terminal socket.
One socket per browser tab carries every thread the page is showing. All
frames are JSON text. Auth is unchanged: tailnet identity on the request, then
the same scope checks as terminals for each thread.

Browser to hub:

| `type` | Fields | Meaning |
|---|---|---|
| `shell.subscribe` | `afterSeq?` | The sidebar list and its updates |
| `thread.subscribe` | `threadId`, `afterSeq?` | One thread's timeline |
| `thread.unsubscribe` | `threadId` | |
| `message.send` | `threadId`, `clientId`, `text`, `attachments[]`, `mode: auto\|queue\|steer` | |
| `run.interrupt` | `threadId`, `force?` | Stop, or force stop |
| `request.respond` | `requestId`, `decision`, `feedback?`, `answers?`, `scope?: once\|session` | Approval or question answer |
| `thread.set` | `threadId`, `model?`, `mode?`, `title?`, `pinned?` | |
| `queue.edit` | `runId`, `op: cancel\|edit\|reorder\|promote`, `newText` (edit) | Only a run still queued: `conflict` once it started. `cancel` ends it cancelled with its message marked `removed`; `edit` replaces the words in place, from the person who queued it. `reorder` and `promote` are refused for now. |
| `output.subscribe` | `itemId` | Live output of one command, only while its row is open |
| `ping` | | |

Hub to browser:

| `type` | Fields | Meaning |
|---|---|---|
| `shell.snapshot` | `seq`, `threads[]`, `machines[]` | |
| `shell.thread` | `seq`, `thread` (the whole row) | |
| `thread.snapshot` | `threadId`, `seq`, `thread`, `runs[]`, `items[]`, `requests[]`, `historyCursor?` | |
| `thread.event` | `threadId`, `seq`, `event` | One of: `item` (full item), `run`, `request`, `thread`, `steer` |
| `thread.synced` | `threadId`, `seq` | Replay finished; what follows is live |
| `output.delta` | `itemId`, `offset`, `text` | Not stored |
| `ack` | `clientId`, `ok`, `error?`, ids | Result of a command |
| `pong` | | |

Rules, taken from T3 and kept because they are right:

- **Items are sent whole, not as deltas.** A streaming assistant message is
  re-sent with its full text so far. The hub coalesces: within a 50 ms window
  only the latest version of each item goes out.
- **Subscribe, then replay.** The hub registers the subscriber before reading
  history, and the browser drops duplicates by sequence number.
- **Replay or snapshot.** On reconnect with `afterSeq`, the hub replays the
  missed events if there are at most 128 and under 1 MB; otherwise it sends a
  fresh snapshot.
- **Commands are never replayed automatically.** `clientId` makes a manual
  retry safe: the same id returns the same result.
- **A slow browser is dropped, not buffered without limit**, and comes back
  with a snapshot. The terminal socket already works this way.
- The existing architecture test allows socket writes only in
  `internal/hub/ws.go`. The chat socket reuses that writer: the write pump is
  exported from `internal/hub` and `/ws/chat` sends through it.

## 2.4 Codex (later phase)

`codex app-server` speaks JSON-RPC over stdio, one message per line, with the
`"jsonrpc"` field omitted (doc, t3). One process serves many threads.

- Handshake: `initialize {clientInfo}` then the `initialized` notification.
- Host calls: `thread/start`, `thread/resume`, `turn/start`, `turn/steer`,
  `turn/interrupt`, `thread/fork`, `thread/list`, `model/list`.
- The agent calls the host for approvals:
  `item/commandExecution/requestApproval`, `item/fileChange/requestApproval`,
  `item/tool/requestUserInput`. Decisions: `accept`, `acceptForSession`,
  `decline`, `cancel`.
- Notifications: `turn/started`, `turn/completed`, `item/started`,
  `item/completed`, `item/agentMessage/delta`,
  `item/commandExecution/outputDelta`, `thread/tokenUsage/updated`,
  `account/rateLimits/updated`.
- `codex app-server generate-json-schema --out DIR` produces a schema for the
  installed version. Go types are generated from it.

For Papaya the difference is the process model: one runner per Codex account
on a machine instead of one per thread. The runner protocol already allows
this because the runner only forwards lines.

Codex is not installed on the hub box, so none of this was checked against a
real binary.

## 2.5 Other agents

ACP (Agent Client Protocol) is JSON-RPC over stdio with `session/new`,
`session/prompt`, `session/cancel`, `session/update` and
`session/request_permission`. T3 uses it for everything that is not Claude or
Codex. A single ACP adapter would add many agents at once. Not in v1.
