# 15 — Other Agents Study (Codex, Gemini CLI, Antigravity CLI)

Study of how to add Codex (`codex`), Gemini CLI (`gemini`), and the Antigravity CLI (`agy`) alongside Claude Code behind `internal/agent/adapter.go` so mixed agent teams can run in one Papaya chat interface.

**Provenance tags** used in every mapping cell below:
- `verified-from-help` — observed directly from `--version` / `--help` on the hub box.
- `from-documentation` — taken from `docs/chat/02-protocols.md` (§2.4–2.5) and public protocol/CLI documentation; not yet verified against a live binary.
- `unknown` — not stated in `--help` or public documentation; requires a Phase 0 recording spike.

**Installed binaries on the hub box (checked without running model turns):**
| Binary | Status | Version | Machine-readable modes found |
|---|---|---|---|
| `claude` | installed | `2.1.334 (Claude Code)` | `stream-json` (already implemented in `internal/agent/claude`) |
| `agy` | installed | `1.5.21` | `agy acp` (ACP over stdio); `agy --print --input-format stream-json --output-format stream-json` |
| `codex` | not installed | — | `codex app-server` (from documentation) |
| `gemini` | not installed | — | `gemini --acp` / `--experimental-acp`; `gemini --output-format stream-json` (from documentation) |

---

## 1. Non-Interactive Machine-Readable Modes

### 1.1 Antigravity CLI (`agy` 1.5.21)

`agy --help` and `agy acp --help` expose two machine-readable stdio modes (`verified-from-help`):

1. **`agy acp` (recommended for `agy`):** Runs an Agent Client Protocol (ACP) server over stdio (`--stdio` is default). Verified launch flags: `--add-dir <dir>` (repeatable), `--agent <name>`, `--dangerously-skip-permissions`, `--sandbox`, `--process-per-session`, `--app-data-dir`, `--gemini-dir`, `--log-file`, `--disable-telemetry`, `--include-default-customizations`.
   - **Stream format:** JSON-RPC 2.0 NDJSON over stdin/stdout (`from-documentation`, ACP). Agent emits `session/update` notifications (`agent_message_chunk`, `agent_thought_chunk`, `tool_call`, `tool_call_update`, `plan`, `available_commands_update`, `current_mode_update`) while `session/prompt` is in flight.
   - **Resume:** `session/load` with `sessionId`, `cwd`, `mcpServers` (`from-documentation`); whether `agy acp` advertises `loadSession: true` in `initialize` is `unknown`.
   - **Interrupt:** Client sends `session/cancel` notification with `sessionId`; `session/prompt` resolves with `stopReason: "cancelled"` (`from-documentation`).
   - **Permissions & questions:** Agent sends `session/request_permission` JSON-RPC request with `toolCall` and `options` (`allow_once`, `allow_always`, `reject_once`, `reject_always`); client replies with `optionId` or `{outcome: "cancelled"}` (`from-documentation`). Structured multi-choice user questions (`AskUserQuestion`) are not in core ACP (`unknown` whether `agy acp` defines a vendor extension).
   - **Mid-session mode / model change:** ACP defines `session/set_mode` and unstable/draft `session/set_model` (`from-documentation`); which `agy acp` supports is `unknown`.
   - **Images:** `session/prompt` accepts `prompt: ContentBlock[]` including `image` blocks (base64 + MIME type) when `promptCapabilities.image` is advertised in `initialize` (`from-documentation`).

2. **`agy --print --input-format stream-json --output-format stream-json`:** Verified from `agy --help`: *"stream-json reads one NDJSON message per line from stdin and runs a turn for each; it requires --output-format stream-json."* Also supports `--conversation`/`--resume`/`-r <id>`, `--continue`/`-c`, `--mode <accept-edits|auto|plan>`, `--model`, `--effort <low|medium|high|xhigh|max>`, `--add-dir`, `--sandbox`, `--dangerously-skip-permissions`, `--settings`, `--print-timeout`.
   - **Gap:** `agy --help` lists **no** `--permission-prompt-tool stdio` flag and **no** control-request protocol. Permission prompting, mid-turn interrupt, mid-session model/mode switching, and exact NDJSON schemas over `stream-json` are `unknown`. `agy acp` is strictly better specified for interactive approval and cancellation.

### 1.2 Gemini CLI (`gemini`, not installed)

From public Gemini CLI documentation (`from-documentation`):

1. **`gemini --acp` (older builds: `--experimental-acp`, recommended):** JSON-RPC 2.0 ACP server over stdio, sharing the same ACP wire model as `agy acp`:
   - **Stream format:** JSON-RPC 2.0 NDJSON (`initialize`, `session/new`, `session/load`, `session/prompt`, `session/update`, `session/request_permission`, `session/cancel`).
   - **Resume:** `session/load` (`from-documentation`; exact support and persistence path `unknown`).
   - **Interrupt:** `session/cancel` notification (`from-documentation`).
   - **Permissions & questions:** `session/request_permission` for tool approval (`from-documentation`); startup `--approval-mode default|auto_edit|yolo` (`from-documentation`). Dedicated question RPC is not in core ACP (`unknown`).
   - **Mid-session mode / model change:** `session/set_mode` (`from-documentation`); live `session/set_model` support is `unknown`.
   - **Images:** ACP `image` content blocks in `session/prompt` (`from-documentation`; capability bit `unknown`).

2. **`gemini --output-format stream-json --prompt "..."`:** One-shot headless NDJSON (`init`, `message`, `tool_use`, `tool_result`, `error`, `result`) (`from-documentation`). Because it has no multi-turn stdin control channel or interactive approval round-trip, it is unsuitable as a live Papaya adapter; use `--acp`.

### 1.3 Codex CLI (`codex`, not installed)

From `docs/chat/02-protocols.md` §2.4 and OpenAI Codex `app-server` documentation (`from-documentation`):

- **Mode:** `codex app-server` (default `--listen stdio://`). JSON-RPC 2.0 NDJSON over stdin/stdout (note §2.4: `"jsonrpc": "2.0"` is omitted on the wire). Ships `codex app-server generate-json-schema --out <dir>` to emit the exact schema for the installed version.
- **Stream format:** `initialize` + `initialized` handshake; `thread/start` or `thread/resume` returns a `threadId`; `turn/start` starts a turn; notifications stream `turn/started`, `item/started`, `item/agentMessage/delta`, `item/reasoning/summaryTextDelta`, `item/commandExecution/outputDelta`, `item/completed`, `turn/completed`, and `account/rateLimits/updated`.
- **Resume:** `thread/resume` with `threadId` (`from-documentation`).
- **Interrupt:** `turn/interrupt` JSON-RPC request with `threadId` + `turnId` (`from-documentation`).
- **Mid-turn steer:** `turn/steer` JSON-RPC request with `threadId`, `expectedTurnId`, and `input` (`from-documentation`).
- **Permissions & questions:** Server-initiated JSON-RPC requests: `item/commandExecution/requestApproval` and `item/fileChange/requestApproval` (client replies accept / accept-for-session / decline / cancel), plus `item/tool/requestUserInput` for structured questions (`from-documentation`).
- **Mid-session mode / model change:** Per-turn overrides (`model`, `approvalPolicy`, `sandboxPolicy`, `effort`) can be passed on `turn/start`, and `model/list` enumerates models (`from-documentation`). Whether a standalone mid-turn mode/model switch exists is `unknown`, though per-turn overrides on the next `turn/start` cover idle switches cleanly.
- **Images:** `turn/start` `input` array supports `text`, `image` (URL/data URL), and `localImage` (`path` on the machine) (`from-documentation`).

---

## 2. Contract Mapping Table (`internal/agent/adapter.go`)

Every cell lists the protocol mechanism and its provenance (`verified-from-help`, `from-documentation`, or `unknown`).

| Contract Method | ACP (`agy acp` / `gemini --acp`) | `agy` `stream-json` | Codex `app-server` |
|---|---|---|---|
| `Adapter.NewSessionID()` | Agent mints `sessionId` in `session/new` (`from-documentation`); return `""` | `--conversation <id>` exists (`verified-from-help`); UUID format `unknown` | Agent mints `threadId` in `thread/start` (`from-documentation`); return `""` |
| `Adapter.LaunchSpec(t, opt)` | `agy acp --stdio [--add-dir ...] [--sandbox]` (`verified-from-help`); `gemini --acp` (`from-documentation`) | `agy --print --input-format stream-json --output-format stream-json [-r id] [--mode ...] [--model ...]` (`verified-from-help`) | `codex app-server` (`from-documentation`) |
| `Session.Initialize(id, opt)` | `initialize` -> `session/new` (or `session/load` if `NativeOpened`) (`from-documentation`) | No explicit init RPC documented (`unknown`) | `initialize` -> `initialized` -> `thread/start` (or `thread/resume`) (`from-documentation`) |
| `Session.StartTurn(in)` | `session/prompt` request (`id = in.MessageID`, `prompt: [...]`) (`from-documentation`) | Write one NDJSON message line to stdin (`verified-from-help`); schema `unknown` | `turn/start` request (`id = in.MessageID`, `threadId`, `input: [...]`) (`from-documentation`) |
| `Session.Steer(in)` | Not in core ACP (`from-documentation`); `Caps.Steer = false` | `unknown` | `turn/steer` request (`threadId`, `expectedTurnId`, `input`) (`from-documentation`) |
| `Session.Interrupt(id)` | `session/cancel` **notification** (no `id`/reply; `session/prompt` returns `cancelled`) (`from-documentation`) | `unknown` (possibly SIGINT only) | `turn/interrupt` request (`id`, `threadId`, `turnId`) (`from-documentation`) |
| `Session.SetModel(id, m)` | `session/set_model` (draft ACP) (`from-documentation`); binary support `unknown` | Startup `--model` (`verified-from-help`); live switch `unknown` | Store desired model and pass on next `turn/start` (`from-documentation`); mid-turn `unknown` |
| `Session.SetPermissionMode(id, mode)` | `session/set_mode` (`from-documentation`); mode IDs per binary `unknown` | Startup `--mode accept-edits\|auto\|plan` (`verified-from-help`); live switch `unknown` | Pass `approvalPolicy` + `sandboxPolicy` on next `turn/start` (`from-documentation`); mid-turn `unknown` |
| `Session.SetMCPServers(id, srvs)` | Passed in `session/new` / `session/load` `mcpServers` (`from-documentation`); live update `unknown` | `unknown` | Startup config/flags (`from-documentation`); live RPC `unknown` |
| `Session.Respond(reqID, proc, r)` | JSON-RPC response to `session/request_permission` with `optionId` (`from-documentation`) | `unknown` (no `--permission-prompt-tool` in `--help`) | JSON-RPC response to `requestApproval` / `requestUserInput` (`from-documentation`) |
| `Session.Apply(line)` | Parse JSON-RPC responses + `session/update` + `session/request_permission` (`from-documentation`) | Parse NDJSON output lines (`verified-from-help`); event schemas `unknown` | Parse JSON-RPC responses + `item/*`, `turn/*`, `account/rateLimits/*` (`from-documentation`) |
| `Session.Flush(nowMs)` | Pure in-adapter text coalescing (same as Claude) (`from-documentation`) | Pure in-adapter text coalescing (`from-documentation`) | Pure in-adapter text coalescing (`from-documentation`) |
| `Session.IdleOK()` | No open `session/prompt`, no pending `request_permission` (`from-documentation`) | No open turn (`unknown` for background tasks) | No active `turnId`, no pending approval/question (`from-documentation`) |

---

## 3. Unmappable Items & Contract Adjustments Needed

Seven concrete gaps surface when mapping ACP and Codex onto `internal/agent/adapter.go` and the thread manager:

1. **Agent-minted `NativeSessionID`:** Claude Code accepts a caller-minted UUID via `--session-id`, so `Adapter.NewSessionID()` currently returns a non-empty ID before launch. Both ACP (`session/new` -> `sessionId`) and Codex (`thread/start` -> `threadId`) mint the session ID inside the agent.
   - **Contract change:** Allow `NewSessionID()` to return `""`. When empty, the thread manager must persist `ThreadDelta.NativeSessionID` and mark `NativeOpened = true` upon receiving it from `Initialize` (before the first `StartTurn`).
2. **Multi-step `Initialize` handshake:** `Session.Initialize(id, opt)` currently assumes *"A command writes one line"* (`adapter.go` line 90). ACP needs `initialize` -> response -> `session/new` (or `session/load`); Codex needs `initialize` -> response -> `initialized` -> `thread/start` (or `thread/resume`).
   - **Contract change:** Either let `Session.Apply` emit a follow-up write (or return an `Outbox` / next-step trigger) while holding `ControlOutcome{ID: id, Subtype: "initialize"}` until the final step (`session/new` or `thread/start`) succeeds, OR add a two-phase `OpenSession(id, opt)` method on `Session`. The two-step method keeps `Apply` 100% pure/deterministic during replay (critical: `Apply` must never perform I/O on replay!).
3. **Notification-based `Interrupt` in ACP:** `session/cancel` is a JSON-RPC notification, so it has no JSON-RPC response carrying `id`.
   - **Contract change:** In the ACP adapter, `Interrupt(id)` records the pending interrupt outbox `id` in session state when the runner echoes the written `session/cancel` line through `Apply`, and synthesizes `ControlOutcome{ID: id, Subtype: "interrupt", OK: true, Verified: true}` when the in-flight `session/prompt` response arrives with `stopReason: "cancelled"`. No `adapter.go` signature change required, but the thread manager must tolerate `ControlOutcome` arriving alongside `TurnEnd{Status: RunInterrupted}`.
4. **Startup-time MCP registration vs live `SetMCPServers`:** Core ACP passes `mcpServers` inside `session/new` and `session/load`, not via a live mid-session RPC.
   - **Contract change:** Add `MCPServers map[string]MCPServer` to `LaunchOptions` (or pass them to `Initialize`/`OpenSession`) so adapters with `Caps.MCP = true` but no live-reload RPC can still register Papaya's agent-to-agent MCP endpoint at session open.
5. **Idle-only model/mode changes (Codex):** Codex applies `model`, `approvalPolicy`, and `sandboxPolicy` per `turn/start`.
   - **Contract change:** Either keep `Caps.LiveModelSwitch` / `Caps.LiveModeSwitch` = `false` for Codex (UI allows switching only when idle, persisted on `Thread` and sent on the next `turn/start`), or allow `SetModel`/`SetPermissionMode` while idle to emit an immediate verified update without a wire write (breaks the "every command writes one line" rule; better to keep them idle-only via `Thread` state when `Live*Switch == false`).
6. **Capability differences (`Caps`):** Core ACP lacks mid-turn steering (`Caps.Steer = false`) and structured user questions (`Caps.Questions = false`, only tool approvals). Codex supports both (`Steer = true`, `Questions = true`) and live command output (`OutputDelta` via `item/commandExecution/outputDelta`), whereas ACP's live terminal output depends on optional `terminal/*` client capabilities. Existing `Caps` booleans already model this cleanly—no new `Caps` fields needed unless we distinguish startup-MCP from live-MCP (`LiveMCP`).
7. **Process topology (Codex `app-server`):** Codex `app-server` is designed as one process per account serving multiple threads, whereas `papaya-runner` spawns one agent process per thread (`--thread <id>`).
   - **Contract change:** None required for v1—running one `codex app-server` process per active thread fits `papaya-runner` and idle-reap (`IdleOK()`) with zero runner changes, at the cost of ~1 process per active Codex thread. Sharing one `app-server` across threads is a future optimization only if memory becomes an issue.

---

## 4. Phase 0 Verification Spikes (Do Not Run Yet)

Before writing any adapter code, run the same recording discipline as `docs/chat/02-protocols.md` §2.1b and `internal/agent/claude/testdata/` (`{"dir":"in"|"out","line":<obj>}` NDJSON, scrubbed of real paths/accounts to `/home/dev`). **Do not run these until authorized**—each turn consumes subscription quota.

### 4.1 Spike A — `agy acp` (Ready to run on hub box today, `agy 1.5.21`)

Launch in a disposable empty directory (`/tmp/spike-agy`) with a thin stdio recorder script wrapping:
```sh
agy acp --stdio --log-file /tmp/spike-agy/agy-acp.log
```
Record scrubbed fixtures under `internal/agent/acp/testdata/agy/`:

| Fixture | What to send / test | Unknowns resolved |
|---|---|---|
| `01-init-and-tool.ndjson` | `initialize`, `session/new` (`cwd: "/tmp/spike-agy"`, `mcpServers: []`), `session/prompt` (`"Run ls and report the output"`) | Exact `initialize` capabilities (`loadSession`, `promptCapabilities.image`, `mcpCapabilities`), `sessionId` format, `session/update` shapes, `stopReason`, usage/token reporting |
| `02-approve.ndjson` | `session/prompt` (`"Create a file named hello.txt"`); reply to `session/request_permission` with `allow_once` | Exact `session/request_permission` payload (`toolCall`, `options[].optionId`, `kind`) and post-approval `tool_call_update` |
| `03-deny.ndjson` | Same write prompt; reply with `reject_once` | How denial surfaces in `tool_call_update` and assistant message |
| `04-interrupt.ndjson` | `session/prompt` (`"Run sleep 40"`); after 2s send `session/cancel`; then send a second `session/prompt` | Whether `session/prompt` returns `stopReason: "cancelled"` promptly and the process stays reusable |
| `05-resume.ndjson` | New `agy acp` process; `initialize`, `session/load` with `sessionId` from `01`, follow-up `session/prompt` | Whether `loadSession` works across processes and whether history replays as `session/update` notifications |
| `06-settings.ndjson` | `session/set_mode` (test modes advertised in `session/new`), `session/set_model` (if advertised), `session/new` with an HTTP `mcpServers` entry | Exact mode IDs, whether live model switch exists, whether HTTP MCP headers work |
| `07-image.ndjson` | `session/prompt` with a tiny 1x1 PNG `image` block + text | Whether `promptCapabilities.image` is true and accepted inline |

### 4.2 Spike B — `gemini --acp` (Once `gemini` is installed)

First run `gemini --version` and `gemini --help` to confirm `--acp` vs `--experimental-acp` and `--approval-mode` flags. Then run the exact same 7 scenarios above against `gemini --acp` into `internal/agent/acp/testdata/gemini/`, verifying any divergences from `agy acp` (mode names, `loadSession` replay behavior, usage metadata).

### 4.3 Spike C — `codex app-server` (Once `codex` is installed)

First (zero quota cost):
```sh
codex --version
codex app-server --help
codex app-server generate-json-schema --out /tmp/codex-schema
```
Then wrap `codex app-server` in a disposable directory and record under `internal/agent/codex/testdata/`:
- `01-plain-tool.ndjson` (`initialize` -> `initialized` -> `thread/start` -> `turn/start` with read-only command; verify `"jsonrpc"` omission and `item/*` deltas).
- `02-approve.ndjson` & `03-deny.ndjson` (`item/commandExecution/requestApproval` and `item/fileChange/requestApproval` accept vs decline).
- `04-interrupt.ndjson` (`turn/interrupt` on `sleep 40`, then a second `turn/start`).
- `05-steer.ndjson` (`turn/steer` with `expectedTurnId` mid-turn).
- `06-resume-and-settings.ndjson` (new process -> `thread/resume`, `model/list`, next `turn/start` with changed `model` and `approvalPolicy`).
- `07-question.ndjson` (prompt triggering `item/tool/requestUserInput` and replying).
- `08-image.ndjson` (`turn/start` with `localImage` path).

---

## 5. Recommendation

1. **Build a generic ACP adapter (`internal/agent/acp`) first.**
   - **Why first:** `agy 1.5.21` is already installed on the hub box with `agy acp`, so Spike A can run immediately without waiting for new CLI installations, and the exact same adapter will cover **both `agy` and `gemini --acp`** (plus any future ACP-speaking agent) with only thin per-kind launcher wrappers (`Kind()`, binary/flag defaults, and mode-name mapping).
   - **Small prerequisite refactor:** Before implementing `internal/agent/acp`, land the two small `internal/agent/adapter.go` updates from §3 (allow empty `NewSessionID()` populated from `ThreadDelta.NativeSessionID`, and split `Initialize` + `OpenSession` so multi-step JSON-RPC handshakes keep `Apply` pure during replay).
2. **Build a dedicated Codex `app-server` adapter (`internal/agent/codex`) second—do not force Codex through ACP.**
   - While a generic ACP adapter cleanly covers `agy` + Gemini CLI, Codex's native `codex app-server` provides capabilities core ACP lacks: mid-turn `turn/steer`, structured `item/tool/requestUserInput`, streaming `item/commandExecution/outputDelta`, `account/rateLimits/updated`, and generated JSON schemas (`generate-json-schema`). Those map directly onto `agent.Caps` and `agent.Update` (`Steer`, `Questions`, `OutputDelta`, `ThreadDelta.Limits`).
   - Summary: **one generic `internal/agent/acp` adapter covers `agy` and `gemini`; `codex` gets its own native `internal/agent/codex` adapter.**
