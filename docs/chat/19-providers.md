# 19. Other providers in chat: Codex, Gemini, and one place for sign-ins

The owner's request (2026-12-05): chat only offers Claude. The machines also
have Codex (OpenAI) and Antigravity / Gemini (Google) installed and signed
in, and in a terminal they already work (`codex --yolo`,
`agy --dangerously-skip-permissions`). Chat must offer them too, with "very
clean and elegant model and account auth storage for different accounts and
providers", studied from T3 Code. A second request the same day: keep one
store of sign-ins on the hub so each machine does not need its own.

This document says what was verified, what Papaya builds, and in what order.
[11](11-accounts-models.md) stays the plan for accounts and the picker; this
one makes it concrete for drivers other than Claude and changes the parts
noted in 19.9.

Sources:

- **Codex, live**: `codex app-server` 0.160.1 on a signed-in macOS machine,
  driven from a script on 2026-12-05: handshake, account, models, limits, a
  plain turn, a command approval. Recordings become the adapter's fixtures.
- **Codex, schema**: `codex app-server generate-json-schema` from 0.174.0
  (110 client requests, 10 server requests, 87 notifications).
- **T3 Code** at its main of 2026-12-05, read by a sub-agent; file references
  were not re-checked by a second reader.

## 19.1 What is there today

- `agent.Adapter` and `agent.Session` are the only seam; `claude.Adapter` is
  the only implementation. `agent.KindCodex` and `runner.Spec.Agent` already
  name Codex. `createThread` refuses any agent but `claude`.
- The hello carries one hub-wide `models` list of four Claude aliases.
- The page already groups models by provider and reads an optional
  `providers` list (`composer/modelGroups.js`): nothing sends it.
- The runner finds an agent executable by a fixed search and a
  trusted-executable rule (`cmd/papaya-runner/resolve.go`); readiness asks the
  same code.

## 19.2 Three things kept apart (T3's rule, kept)

| Thing | What it is | In Papaya |
|---|---|---|
| **Driver** | the integration for one kind of agent | `claude`, `codex`, `antigravity`; one Go package each under `internal/agent/` |
| **Account** | one sign-in for a driver | a record on the hub: id, driver, label, colour, where its credential lives |
| **Selection** | what a chat runs on | `{account, model, effort}` on the thread and on each run |

"Route by provider instance, not driver kind. Session state, catalogs, and
credentials belong to a provider instance so two accounts on the same driver
cannot share mutable state. Strip ambient credentials the instance did not
configure." (T3, `docs/internals/03_providers.md`.)

A thread has one driver for its whole life. Changing the model inside the
driver is a setting; changing the driver is a new native session with a
handoff (19.8).

## 19.3 Codex on the wire (verified)

Start: `codex app-server`, speaking newline-delimited JSON on stdin and
stdout. Frames are JSON-RPC without the `jsonrpc` field: a request is
`{id, method, params}`, a notification `{method, params}`, a response
`{id, result}` or `{id, error: {code, message}}`. Ids may be strings. The
server also sends requests, which the client must answer.

This is the same shape of pipe the runner already carries for Claude, so the
runner needs no change: one `codex app-server` per thread, started by the
thread's runner. (T3 shares one app-server per account between threads.
Papaya keeps one per thread: the runner, its log, idle close and ownership
rules all stay per thread, and a thread's process holds no other thread's
state.)

| Step | Line | Verified |
|---|---|---|
| Handshake | `initialize {clientInfo:{name,title,version}}` → `{userAgent, codexHome, platformOs}`; then the notification `initialized` | live |
| Who is signed in | `account/read` → `{account: {type:"chatgpt", email, planType} \| {type:"apiKey"} \| null, requiresOpenaiAuth}` | live |
| Models | `model/list` → `[{id, displayName, isDefault, hidden, defaultReasoningEffort, supportedReasoningEfforts[]}]`, paged by `nextCursor` | live |
| Limits | `account/rateLimits/read` → `{rateLimits:{primary:{usedPercent, windowDurationMins, resetsAt}, secondary}}` | live |
| New session | `thread/start {cwd, model?, approvalPolicy, sandbox}` → `{thread:{id}, model, ...}` | live |
| Resume | `thread/resume {threadId, cwd, ...}`; an archived thread needs `thread/unarchive` first | schema, T3 |
| A message | `turn/start {threadId, input:[{type:"text",text}], clientUserMessageId?, model?, effort?, approvalPolicy?, sandboxPolicy?}` → `{turn:{id}}` | live |
| Into a running turn | `turn/steer {threadId, expectedTurnId, input}` | schema |
| Stop | `turn/interrupt {threadId, turnId}` | schema, T3 |
| Text | `item/started {item:{type:"agentMessage", id}}`, `item/agentMessage/delta {itemId, delta}`, `item/completed {item:{text}}` | live |
| A command | `item/started {item:{type:"commandExecution", id, command, cwd}}`, `item/commandExecution/outputDelta`, `item/completed {item:{aggregatedOutput, exitCode, durationMs}}` | live |
| Approval | server request `item/commandExecution/requestApproval {itemId, command, cwd, availableDecisions}` answered `{decision:"accept"\|"acceptForSession"\|"decline"\|"cancel"}`; `item/fileChange/requestApproval` the same; then `serverRequest/resolved` | live (command) |
| A question | server request `item/tool/requestUserInput {questions}` answered `{answers:{<id>:{answers:[...]}}}` | schema, T3 |
| Usage | `thread/tokenUsage/updated {tokenUsage:{last, total, modelContextWindow}}` | live |
| End | `turn/completed {turn:{id, status:"completed"\|"interrupted"\|"failed", error}}` | live |
| Failure | `error {error:{message}, willRetry}`: only `willRetry:false` ends the turn | schema, T3 |

Rules taken from T3's code, each one a bug they met:

- Always send an effort with a turn: "Without an explicit effort Codex falls
  back to config.toml, which may name one the model rejects."
- `never` as the approval policy "also rejects browser and app access prompts
  before the client sees them": full access uses the granular policy instead.
- "The outcome of an unanswered request is unknown, so it fails rather than
  retries."
- Gate Stop on the turn-started signal: a cancel before the provider has
  registered the prompt can be ignored.
- Every way a turn ends must settle its open tool calls and requests.

### Permission modes

T3: "Never emulate missing permission modes. Expose only modes the provider
enforces natively." Codex enforces these itself:

| Papaya | approvalPolicy | reviewer | sandboxPolicy |
|---|---|---|---|
| supervised | `untrusted` | `user` | `readOnly` |
| accept-edits | `on-request` | `user` | `workspaceWrite` |
| auto | `on-request` | `auto_review` | `workspaceWrite` |
| full | `{granular:{mcp_elicitations:true, rules:false, sandbox_approval:false}}` | `user` | `dangerFullAccess` |

Full access keeps Papaya's own rule: only after the hub has checked that the
thread's owner may run it there (`LaunchOptions.AllowFullAccess`).

### How it fits `agent.Session`

- `Initialize(id)` writes three lines: `initialize` (id), `initialized`, and
  `thread/start` or `thread/resume` (ids derived from `id`, so a retry is the
  same writes). The control outcome for `id` is reported when the thread
  answer arrives, with the native session id in a `ThreadDelta`. Until then no
  turn is written.
- Codex mints the native session id. `Adapter.NewSessionID` returns `""` for
  Codex and the thread manager must accept that (today it assumes the hub
  mints it).
- `StartTurn` writes `turn/start` with the message id as the JSON-RPC id and
  as `clientUserMessageId`; the turn is open when its answer or
  `turn/started` comes back through `Apply`.
- `SetModel` and `SetPermissionMode` take effect on the next `turn/start`
  (T3: `apply_on_next_turn`). Each must still write a line and be confirmed
  through `Apply`, because the manager waits for the confirmation. Open
  question for the build: which request carries it (T3 uses
  `thread/settings/update`, which the 0.174 schema lists only as a
  notification; to be settled against a recording, 19.10).
- `Respond` writes the JSON-RPC result for the stored server request. The
  request's identity is the stored id and the process, as for Claude: Codex's
  own request ids start at 0 in every process.
- `Interrupt` writes `turn/interrupt` with the open turn's id.

Capabilities declared for Codex at first: interrupt, resume, images,
questions, live model and mode switch. Not declared until built and proven:
steer, documents, subagents, plans, MCP.

## 19.4 Antigravity and Gemini (from T3, not yet verified here)

- `agy acp` is an Agent Client Protocol server: JSON-RPC 2.0 over stdio,
  `initialize`, `authenticate`, `session/new`, `session/resume`,
  `session/prompt`, `session/cancel`, `session/set_config_option`; streaming
  through `session/update`; approvals through `session/request_permission`.
  One process per session. `agy` 1.5.22 is on the hub box; its `acp`
  subcommand is there.
- Models and the thinking level are config options the session advertises,
  not a list that can be read without a session.
- "The probe must not spawn. The agent is a PyInstaller one-file bundle that
  unpacks about 1 GB per launch." So for Antigravity the readiness check
  reports installed and its version; signed-in is unknown until a chat runs.
- Gemini CLI has no driver of its own in T3: it is one more ACP agent.

One ACP driver in Papaya then serves Antigravity, Gemini CLI and any other
ACP agent. It is the second driver to build, after Codex.

## 19.5 What a machine has: detection

Per machine and driver, three questions, cheapest first:

1. **Installed?** The runner's `resolve` for the driver's executable name
   (`codex`, `agy`, `gemini`), with the same search and the same trusted-
   executable rule as for `claude`. No shell, no rc file.
2. **Version?** From the handshake where one is cheap (Codex: the `userAgent`
   of `initialize`); otherwise `--version`. Below the driver's minimum the
   provider shows "Update needed" and cannot be picked.
3. **Signed in, as whom, with which models?** A passive probe: start the
   agent, handshake, read, close. Codex: `initialize`, `account/read`,
   `model/list`, `account/rateLimits/read`; no thread is started, so no MCP
   server, hook or login flow runs. Claude: as in 11.3. Antigravity: not
   probed (19.4).

When: on connecting to a machine, when the picker or the accounts page opens
and the last answer is older than 5 minutes, and on an explicit refresh. One
failed probe keeps the last good answer and marks it stale.

The probe runs through the runner (`papaya-runner probe --driver codex`), so
it is the account's own process on that machine, found by the same rule that
will launch it.

## 19.6 What the page is told

The hello's `models` (hub-wide names) is replaced by providers per machine:

```json
"providers": [
  {"machine": "node:workstation", "driver": "codex", "account": "codex",
   "label": "Codex", "state": "ready",
   "version": "0.174.0",
   "who": {"kind": "chatgpt", "email": "a…@example.com", "plan": "plus"},
   "models": [
     {"id": "gpt-x", "label": "GPT-X", "isDefault": true,
      "efforts": ["low", "medium", "high"], "defaultEffort": "medium"}
   ],
   "limits": {"primary": {"usedPercent": 12, "resetsAt": 1799091359}},
   "checkedAt": 1796499357830}
]
```

`state`: `ready` | `sign_in` | `not_installed` | `update_needed` |
`unknown` | `unreachable`. The email is masked on the hub. `default` stays a
sentinel that is never sent to a provider.

The old `models` field stays for one release with the Claude aliases, so an
older page keeps working.

## 19.7 Accounts and the one store of sign-ins

### What T3 does

- A sign-in belongs to an account, never to the driver. Two Codex accounts on
  one machine are two `CODEX_HOME`s; T3's "shadow home" symlinks everything
  except `auth.json` so both see the same history.
- Its own secret store is files of mode 600 in a directory of mode 700,
  written atomically, **not encrypted**; the browser only ever sees
  `{redacted: true}`.
- For ChatGPT sign-ins it owns the tokens itself: its own OAuth flow, and a
  "token broker" (a private socket) that Codex asks for the current access
  token. One lock makes token rotation atomic "across servers sharing a secret
  store". The reason is real: a refresh token is used once. Two copies of one
  sign-in that both refresh break each other.

### What Papaya builds

An account record on the hub:

```
id          slug, unique per owner            codex-personal
driver      claude | codex | antigravity
label       "Personal"
color
credential  where the sign-in comes from: see below
machines    which machines may use it ("all my machines" is a choice, not the default)
```

Three kinds of credential, in the order they are built:

1. **The machine's own sign-in** (`credential: machine`). What exists today
   for Claude: the CLI on that machine is signed in, Papaya stores nothing.
   Every installed and signed-in CLI appears as such an account without setup.
   This is all the first release needs.
2. **A secret the hub holds and hands to the launch** (`credential: hub`).
   For credentials that do not rotate:
   - Claude: the token from `claude setup-token`, passed as
     `CLAUDE_CODE_OAUTH_TOKEN`.
   - Codex: an API key, given with `account/login/start {type:"apiKey"}`
     on the app-server's own stdin after `initialize`.
   - Gemini / Antigravity: an API key in `GEMINI_API_KEY`.
   The secret is stored on the hub only, mode 600, outside the settings file,
   and reaches a machine inside the launch spec, marked so the runner keeps it
   out of its log (the redaction the runner already has for attachments and
   MCP headers). The machine holds it in the agent's memory, never in a file.
3. **A rotating sign-in the hub owns** (`credential: hub-session`). For a
   ChatGPT subscription, which is what the owner's machines use. Codex has
   this built in: `account/login/start {type:"chatgptAuthTokens",
   accessToken, chatgptAccountId, chatgptPlanType}` makes the client the
   owner of the tokens, and when the access token nears its end the
   app-server asks the client with the server request
   `account/chatgptAuthTokens/refresh`. So the hub keeps the one refresh
   token, refreshes in one place, and answers every machine's app-server from
   it. No machine holds a refresh token, and two machines cannot break each
   other's sign-in. The owner signs in once: **Sign in** opens a terminal on
   the hub's own machine with a `CODEX_HOME` that belongs to that account and
   runs `codex login`; the hub takes the tokens from that home and from then
   on is the only reader and writer of it.
   Google sign-ins for Antigravity have no such hook known yet: until one is
   found they stay per machine (kind 1) or use an API key (kind 2).

### What this costs, said plainly

- A sign-in on the hub can be used from every machine the account is allowed
  on. A machine that is taken over can then use the account while it runs an
  agent, as it can today with its own sign-in. It cannot take the refresh
  token (kind 3) but it does hold a short-lived access token, or the whole
  secret (kind 2). Hence `machines` on the account, off by default for a new
  machine.
- The hub becomes the place where all sign-ins sit, unencrypted on disk like
  T3's. Its state directory is already what holds every chat and the device
  enrolments; this adds to what a copy of that directory is worth.
- A provider may limit how many places one subscription runs at once. That is
  the provider's rule for the account and Papaya does not work around it.

Kinds 2 and 3 are authority-bearing and are not built before the reviewer has
accepted this section.

## 19.8 Choosing and switching

- **New chat**: machine first, as today; the model control lists that
  machine's ready providers and their models, grouped by provider. The driver
  of the chosen model becomes the thread's driver. Last used selection per
  machine is remembered; with nothing remembered, Claude's default.
- **Same driver, other model or effort**: applied to the next message, in the
  same native session. No restart.
- **Same driver, other account**: restart and resume when both accounts see
  the same history (Codex accounts that share a home); otherwise as below.
- **Other driver**: the conversation cannot be resumed there. Offered as
  "Continue with …": a new native session whose first message carries a
  handoff. T3's budget and order are taken as they are: 16,000 tokens (4 bytes
  a token), filled in this order: the last user message, the last answer, the
  first user message, the newest tool item, then the conversation newest
  first; a command's output is cut to its last 2,000 characters; file changes
  are paths only; what was left out is listed by id. The timeline shows a
  divider: "Context handed off from Claude".
  Built after Codex works on its own.
- A row that cannot be chosen says why: "Sign in on this machine", "Not
  installed", "Update needed".

## 19.9 What changes in earlier documents

- 11.2: an account is not tied to a machine. `machine` becomes `machines`,
  and the credential kinds of 19.7 replace `homeDir` + `env[]` as the way a
  sign-in is described. (`homeDir` stays as an advanced field for kind 1.)
- 11.3: the probe is per driver (19.5); Antigravity is not probed.
- 11.4: the list of models comes from the CLI. The bundled manifest only
  classifies (legacy, new, minimum version); it adds no model.
- 02: gains section 2.3, the Codex lines of 19.3, with the recordings.
- 03: `threads.account` holds the account id; `threads.agent` the driver.

## 19.10 Build order

Each step ends with tests that pass and something that can be shown.

1. **Codex driver** (`internal/agent/codex`): launch spec, session, commands,
   replay tests from recordings of the real CLI (plain turn, command approval
   accepted and declined, file change, interrupt, resume in a new process, a
   failed turn, reasoning). Settles the open question of 19.3.
2. **Thread manager**: a session id minted by the agent; the adapter chosen by
   the thread's driver everywhere `claude.Adapter{}` is named today.
3. **Detection**: `papaya-runner probe`, the per-machine provider list, the
   hello's `providers`.
4. **Page**: the picker from `providers`; the driver's mark; "sign in" rows.
   Create a chat with `agent: "codex"`.
5. **Pilot on one machine** with its own Codex sign-in (kind 1), reviewed.
6. **ACP driver** for Antigravity and Gemini CLI.
7. **Accounts page and the hub's store** (19.7 kinds 2 and 3), after review.
8. **Handoff between drivers** (19.8).

## 19.11 Open questions for the reviewer

1. One `codex app-server` per thread instead of T3's one per account: accepted
   cost, or a reason to share?
2. `Initialize` writing three lines under ids derived from one outbox row.
3. A model or mode change confirmed by a carrier request rather than by the
   agent stating its new mode: is "applied on the next turn, confirmed by the
   turn's own answer" acceptable for a permission *downgrade*, which the
   manager must be able to rely on?
4. 19.7 kind 3: the hub answering `account/chatgptAuthTokens/refresh` for
   every machine's app-server. What must hold before an access token is handed
   to a machine (the thread's owner, the account's `machines`, the machine's
   verified identity this run)?
5. Where the secret enters the launch: in the spec's environment (kind 2) it
   is in the agent's process environment, readable by the account's other
   processes on that machine. Acceptable for a single-person pilot?

## 19.12 After the review (2026-12-05)

The reviewer's rulings are in `reviews/providers-design-c8c406f.md` (branch
`chat-qa`). Where they differ from the sections above, they win. In short:

| Ruling | What changed |
|---|---|
| One app-server per thread: accepted | As designed. Native history and resume stay bound to the same owner, account, machine, OS account and provider home: no shared-history shortcut between accounts (19.7) and no resume across accounts (19.8). A handoff must show what leaves the first account and ask. |
| **Start-up in stages** (blocking) | `Initialize` writes the handshake alone. Only when the process has answered it does the manager call `agent.SessionStager.OpenSession`, which writes `initialized` and `thread/start` or `thread/resume`, in the same commit as the answer. A start-up that fails ends the waiting run and retires the process. |
| **A downgrade must be proven before any input** (blocking) | No live mode switch for Codex. A chat's mode is fixed when it starts; `thread.set` of the mode is refused for such a kind, and it is never started in full access. The answer to `thread/start` carries the effective approval policy, reviewer and sandbox: the session is open only when they are exactly what was asked for. |
| Model and effort | Pinned to each run when it starts (`agent.TurnInput.Model`, `.Effort`) and sent with its `turn/start`. No carrier request: the extra-field trick of 19.3 is not used. |
| Approvals | One-shot only: allow, deny, cancel. Never `acceptForSession`, never a policy amendment. A server request of an unknown kind is never allowed. The request id keeps its JSON type. |
| Declared capabilities | Interrupt and resume. Images, questions, steering, MCP, subagents, plans: off until each is exercised on the version that offers it. |
| **Hub-held credentials: held** | Neither kind 2 nor kind 3 of 19.7 is built. No secret in a launch environment or a stored launch spec; no copying of a CLI's OAuth state. A separate threat model and protocol come first. Until then: the machine's own sign-in only (kind 1). |

Because a turn's line is stored before the session id exists, the line names
the session by `agent.SessionPlaceholder`; the sender holds the row until the
running process reports its session open (`agent.SessionOpener`) and puts the
id in at the moment of the write, after checking it cannot change the line.

### What each mode really does (recorded, Codex 0.160.1, macOS)

Three tasks per mode, every approval declined
(`internal/agent/codex/testdata/mode-*.ndjson`):

| Mode sent | A file in the chat's folder | A command that needs the network | Approvals asked |
|---|---|---|---|
| supervised (`untrusted`, `readOnly`) | asked, declined, not written | asked, declined, not run | one per command |
| accept-edits (`on-request`, `workspaceWrite`) | written | ran, got nothing: the sandbox has no network | none |
| auto (`on-request`, `auto_review`, `workspaceWrite`) | written | ran, got nothing | none |

- The effective settings in the `thread/start` answer matched what was asked
  in all nine runs.
- `workspaceWrite` also lets the agent write under the temporary directory
  (`excludeTmpdirEnvVar: false`): a write to another folder under it
  succeeded without a question. "Outside the folder" was therefore not really
  tested, and neither was the automatic reviewer: no run reached it.
- So in chat a Codex in auto is sandboxed and has **no network**, unlike
  `codex --yolo` in a terminal. Giving it the network
  (`sandboxPolicy.networkAccess: true`) is a decision for the owner and the
  reviewer, not a default.
- Not yet recorded: Linux (another sandbox), 0.174, a true write outside the
  writable roots, the automatic reviewer deciding.

## 19.13 One source of sign-ins for every machine (owner's decision, 2026-12-05)

The owner decided: **the hub holds the sign-ins, once, and every machine uses
them through Papaya.** A machine needs the agent CLI installed, not signed in.
This replaces "held" in 19.12 with "build it, in this order, each step
reviewed". The review's conditions are kept as the acceptance tests of each
step, not as a reason to wait.

Scope that makes this reasonable: one person, his own subscriptions and keys,
his own machines, all on his tailnet. Not a shared or multi-tenant broker.

### Why the hub, and not a copied file

A ChatGPT refresh token is single-use. Two machines holding copies of one
`auth.json` log each other out the first time either refreshes. So "share the
file" cannot work for the provider that matters most; "one holder that
refreshes, everyone else asks it" does. The hub is that holder.

### The vault

- One file, `<state>/vault/accounts.json`, mode 0600, in a 0700 directory,
  owned by the hub's user. Outside the chat database, outside every backup,
  export, support bundle and git tree. Written whole (temp file, fsync,
  rename). No encryption at rest in step one: the key would sit beside it.
  (T3 Code does the same.)
- An entry: `id`, `driver`, `label`, `kind` (`subscription` | `api_key`),
  the secret, `addedAt`, `rotatedAt`, and `machines` (the machines it may be
  used on; empty means none, never all).
- Nothing reads the file but one small package, `internal/vault`, whose API
  hands out a secret only for (account, machine, thread, process) and logs
  who asked, for what, and the outcome, never the secret.
- The page sees: label, driver, masked identity, plan, which machines, last
  used, last refreshed. Never a secret, not even on enrollment.

### How a secret reaches an agent process

Never in the launch spec, the launch environment, the outbox, the runner's
log, a frame to the page, or a transcript. Per driver, the narrowest path
the CLI offers:

| Driver | Kind | Path | To prove before it ships |
|---|---|---|---|
| Codex | ChatGPT subscription | `account/login/start {type:"chatgptAuthTokens"}` after the handshake, on the process's stdin; Codex then asks the client with `account/chatgptAuthTokens/refresh` when it needs a new access token. The hub refreshes; the machine only ever holds a short-lived access token, in memory. | Nothing is written under `CODEX_HOME` in this mode; the refresh request is answered only for the process and account it was issued to. |
| Codex | API key | `account/login/start {type:"apiKey"}` on stdin, with a private `CODEX_HOME` for the thread. | Whether Codex writes the key to `auth.json`; if it does, the private home is on tmpfs and removed at exit. |
| Claude Code | subscription | A long-lived token from `claude setup-token`, handed to the process on an inherited pipe, not in the environment. | That the CLI reads a token from a file descriptor; otherwise a 0600 file on tmpfs that the runner deletes once the process has read it. |
| Antigravity / Gemini | either | ACP `authenticate`. | What `agy acp` offers; not known yet. Last. |

The line that carries a secret uses the runner's existing redaction: the
runner writes it to the process and logs only that it did.

### Refresh, with one writer

- Only the hub refreshes, under one lock per account. The new refresh token
  is written to the vault **before** the new access token is handed to
  anyone.
- If the hub dies between the provider's answer and the write, the account is
  marked `needs_sign_in`. It fails closed and says so; nothing retries with
  the old token.
- A refresh request from a machine is a question, not an authorisation: it is
  answered only when the asking process, its thread, its machine and the
  account all still match what the vault granted.

### Enrollment and removal

- Owner only, from an enrolled device, with a fresh confirmation. Audited.
- Codex subscription: the hub runs the sign-in itself; no CLI's stored state
  is read or copied. OpenAI's sign-in has no device-code endpoint
  (`auth.openai.com/.well-known/openid-configuration`: authorization code
  with PKCE and refresh only), so it is the browser flow: the page shows a
  link, the owner signs in, and pastes the address he is sent back to. The
  attempt is bound to the owner who started it and expires in ten minutes.
  Open question, to settle by trying it once: whether OpenAI's agent client
  registration (`client_id=dynamic_agent_client`, what T3 Code uses) accepts
  Papaya. API keys are pasted
  once. Claude: paste the `setup-token` output once.
- Removing an account or a machine's grant stops every process started with
  it and refuses the next refresh. The page says plainly that an access token
  already handed out works until it expires (about an hour for ChatGPT).

### Build order

1. `internal/vault`: file, API, audit, tests (wrong owner, wrong machine,
   wrong process, concurrent refresh, crash between rotate and write).
2. Codex subscription end to end on one machine that is **not** signed in
   (omarchy2): enroll on the hub, start a chat, prove nothing lands on disk
   there, prove refresh.
3. The accounts page: add, grant to machines, remove.
4. Codex API key; then Claude; then ACP.
5. A machine's own sign-in (kind 1) stays as the fallback when no hub account
   is granted.

### Ruling on this plan (`reviews/providers-auth-9625bef.md`, chat-qa)

Accepted, step by step, with these changes, which are now part of the plan:

- Vault: one broker (an exclusive lock on the vault for the hub's life), no
  symlinks, owner checked, the rotation marker on disk before the provider is
  asked. Built so: `internal/vault`.
- Handoff: a typed credential message of its own on the checked runner
  connection, never a stored outbox row made unreadable afterwards. The grant
  is checked again at the moment of the handoff, and again after a refresh
  returns.
- A Codex API key in an ordinary persistent `CODEX_HOME` fails the design.
- Claude by pipe only if the pinned CLI documents it; a provider that can
  only take a credential from its environment stays on the machine's own
  sign-in.
- A hub account that expires or is revoked stops the chat and says why. It
  never falls back to the machine's own sign-in by itself.
- Stated plainly: a credential delivered to a process can be used or copied
  by the account that runs it. Grant only machines you trust.
- **Pooled by default (owner, 2026-12-05).** A new account is usable on every
  machine of the team, machines added later included ("that's the whole reason
  we are on a team: pool our resources"). A machine is switched off per
  account (vault `Excluded`); switching it off stops its processes like a
  revoked grant. `NewAccount.OnlyGranted` keeps an account to granted machines
  instead. Where it was signed in has nothing to do with where it is used.

### Several accounts of one provider (owner, 2026-12-05)

The owner has two Claude accounts today and may have several Codex ones.
The vault holds any number of accounts per driver; nothing in it is keyed by
driver alone.

- **Picking.** The new-chat picker lists, per driver, every account granted
  to the chosen machine, by label ("Claude · work", "Claude · personal",
  "Codex · Plus"), then the machine's own sign-in if it has one. The last
  account used for that driver is the default. A chat shows its account in
  its header.
- **Limits.** Each account carries its own usage and reset time (19.6), so
  "this one is out, use the other" is visible before a message is sent.
- **Switching in a running chat.** An explicit choice in the chat's header,
  never automatic, also not when an account runs out. The process is stopped
  and the next message starts a new one with the other account.
  - Claude Code: the history is the transcript file on the machine, not the
    account's, so the same session resumes under the other account, provided
    both accounts use the same config folder there. One process at a time
    per session.
  - Codex: history lives with the account at the provider. A switch starts a
    new native session and carries the conversation over as a handoff
    (19.9), after showing what will be sent to the other account.
- **Storage on the machine.** A hub account never uses a signed-in config
  folder of the machine: Codex gets a private home per (thread, account)
  with no `auth.json`; Claude Code runs in the machine's ordinary config
  folder with the hub's token in place of the stored login.
- **The existing Claude tokens.** The two one-year `claude setup-token`
  tokens that are copied to every machine today become two vault accounts;
  the copies on the machines can then go.

### How the ChatGPT sign-in really works (checked 2026-12-05)

Two things in the table above were wrong for a ChatGPT subscription and are
replaced by this.

- **Sign-in.** OpenAI's agent client registration: authorization code with
  PKCE at `auth.openai.com`, `client_id=dynamic_agent_client`, an agent name
  and a stable host id (`urn:uuid:…`), scope `chatgpt.tokens.use.direct`,
  resource `https://api.openai.com/v1`. The provider registers the install
  and sends back its own client id (`oaiapp_…`), which every refresh names.
  A request with Papaya's name is accepted up to the sign-in page (checked,
  not signed in). Built: `internal/vault/chatgpt` (begin, complete with the
  identity token verified, refresh with the four outcomes the vault needs,
  revoke).
- **Delivery.** The token is for the API, not for Codex's own ChatGPT login,
  so `chatgptAuthTokens` is not the path. Codex is started with a model
  provider whose `auth` is a **command** (a documented Codex setting; T3 Code
  does the same):
  `-c model_provider="openai_token_sharing" -c model_providers.openai_token_sharing={… auth={command, args, refresh_interval_ms=30000}}`.
  Codex runs the command whenever it wants a token, about every 30 seconds.
  The command is `papaya-runner token <socket>`: it asks the thread's own
  runner process over a private Unix socket (directory 0700, owner checked)
  and prints the access token. The runner holds the token in memory only; it
  got it from the hub in a typed credential message on the checked
  connection. Nothing is written to disk on the machine, nothing is in the
  environment or the launch spec, and the refresh token never leaves the hub.
- **Hub away.** The hub pushes a new access token before the old one runs
  out. If the hub cannot be reached, the runner keeps answering with the
  token it has until it expires, then the command fails and Codex stops the
  turn with a sign-in error. It never falls back to another sign-in.
- **Models** for such an account come from `GET /v1/models` with the token,
  not from the machine's Codex.
