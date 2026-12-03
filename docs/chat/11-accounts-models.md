# 11. Accounts, settings and switching models

The owner singled this out in T3 Code: connecting several accounts and
switching models is easy there. This document says how T3 does it and what
Papaya builds. T3 findings were read by a sub-agent on 2026-12-01 and not
re-checked; file references are to the T3 Code repository.

## 11.1 The three things T3 keeps apart

| Thing | What it is | Example |
|---|---|---|
| **Driver** | The integration for one kind of agent | Claude Code, Codex |
| **Provider instance** | One configured login for a driver, with its own settings | "Claude (work)", "Claude (personal)" |
| **Model selection** | What a thread or message runs on: instance, model, options | work · opus · effort high |

"Route by provider instance, not driver kind. Session state, catalogs, and
credentials belong to a provider instance" (T3, `docs/internals/03_providers.md`).
Everything that feels easy in T3 follows from this: an account is a thing with
a name and a colour that you pick from a list.

Papaya adds a fourth, because its agents live on several machines:

| **Account on a machine** | An instance is tied to one machine: the same person's Claude login on the hub box and on a workstation are two instances, usually with the same label. |

## 11.2 An instance

```
id            slug, unique per owner          claude-work@hub
machine       where it lives
driver        claude | codex | (later: acp kinds)
label         "Work"
color         shown as a dot in the picker and the sidebar
homeDir       CLAUDE_CONFIG_DIR / CODEX_HOME ("" = the default)
binaryPath    "" = found on PATH
launchArgs    extra flags, e.g. --chrome
env[]         {name, value, sensitive}
customModels  extra model ids this account may use
defaultPermMode   see 11.7
enabled
```

- The default instance for a driver on a machine exists without setup: default
  directory, binary on PATH.
- **Secrets**: a sensitive env value is stored outside the settings file, in
  the hub's state directory with mode 600. The browser receives
  `{redacted: true}`, never the value; saving the form with the redacted
  marker untouched keeps the stored value (T3,
  `apps/server/src/auth/ServerSecretStore.ts`). The value is handed to the
  runner in the launch spec and marked for redaction in its log.
- Renaming or recolouring an instance does not disturb its running agents.
  Any other change applies from the next start.
- The settings form is generated from the instance schema, so a new driver
  brings its own fields without new screens (T3 does this with annotations in
  `packages/contracts/src/settings.ts`).

## 11.3 Knowing which account it is

A **passive probe** per instance, on demand and every 5 minutes while the
settings or picker is open:

- Start the agent with the stream protocol, send only `initialize`, read the
  answer, close. No prompt, no session saved, hooks disabled, no MCP servers,
  no login flow. T3's rule: "Background status and model probes must never
  open a session that starts MCP servers, runs hooks, or launches a login
  flow."
- From the answer (verified shape in [02 section 2.1b](02-protocols.md)):
  account email and plan, the models this login can use, the CLI version.
- **Not logged in** only when the agent reports no token source and no key,
  email or plan. "Probe completion only proves Claude started" (T3,
  `ClaudeProvider.ts:210`).
- One failed probe keeps the last good model list.

What the person sees per instance: label, colour, masked email (click to
reveal), plan, limits (5-hour and weekly bars from `rate_limit_event`), CLI
version with "update available", and one of: **Ready**, **Sign in needed**,
**Not installed**, **Unreachable**.

**Signing in.** Claude has no in-app login in T3 either: it shows the exact
command. Papaya can do better because it already has terminals: **Sign in**
opens a terminal panel on that machine with
`CLAUDE_CONFIG_DIR=<dir> claude auth login` typed in. The person completes it
there; the probe runs again when the panel closes.

## 11.4 The model catalog

Three sources, merged per instance, in this order:

1. **A bundled manifest**, `models.json` in the repository: for each driver,
   the models (id, name, short name, aliases, current or legacy, release
   date, minimum CLI version) and their **profiles** (context window, and the
   option descriptors below). Papaya can refresh it from its own repository
   between releases; the newer `updatedAt` wins.
2. **What the CLI reports** in `initialize` for that login. A model the
   manifest does not know still appears, with default options. This is what
   makes a new model usable the day it ships.
3. **Custom models** typed into the instance (for routers and gateways).

Options are generic descriptors the browser renders without knowing the
driver:

```json
{"id":"effort","label":"Effort","type":"select","role":"reasoning",
 "options":[{"id":"low","label":"Low"},{"id":"medium","label":"Medium","isDefault":true},{"id":"high","label":"High"}]}
{"id":"fast","label":"Fast mode","type":"boolean"}
```

Rules from T3's hard-won list:

- `default` is a sentinel, never a model id to send. Choosing "Default" clears
  the selection.
- Options are sometimes advertised only after a session opens. Stored options
  the agent does not offer are skipped, never an error.
- Leaving an option unset means the agent's own default.
- Tests use made-up model names, so adding a model never touches a test.

Per owner, stored on the hub: favourites, hidden models, model order.

## 11.5 Switching

**The picker.** One popup from the composer (`Ctrl/Cmd+Shift+M`, or `/model`):

```
┌ Favourites ┬──────────────────────────────┬─────────────┐
│ hub        │ search…                      │ Effort      │
│ ● Work     │ ★ Opus          200k   new   │ ○ Low       │
│ ● Personal │   Sonnet        200k         │ ● Medium    │
│ workstation│   Haiku         200k         │ ○ High      │
│ ● Work     │ ▸ Legacy                     │ ☐ Fast mode │
│ ○ Codex    │                              │             │
└────────────┴──────────────────────────────┴─────────────┘
```

Left: accounts, grouped by machine, with their colour and state. Middle:
models for the chosen account, searchable. Right: that model's options. A row
that cannot be chosen says why ("Sign in needed", "Start a new thread to use
this model").

**What a change does**, decided by the hub (T3:
`ProviderSessionTransitionPolicy.ts`):

| Change | What happens | Verified |
|---|---|---|
| Model or effort, same account | Applied live with `set_model`; takes effect on the next message | yes, 02 section 2.1b |
| Thinking on or off, or effort cleared | Agent restarted and resumed (T3: "Thinking requires a new process") | no |
| Permission mode | Applied live with `set_permission_mode` | yes |
| Another account with the **same** config directory | Restart and resume | no |
| Another account, another driver, or another machine | The conversation cannot be resumed there. A new session starts with a budgeted handoff: the original request, recent turns and outcomes, up to 16k tokens; the rest stays readable through a tool. Offered as "Continue on …", built after the pilot | no |

- While a turn is running, a model change is queued for the next message; an
  account change is refused with a clear message.
- Each queued message carries its own selection, so "send this one with Opus"
  works without changing the thread.
- The timeline shows every switch as a divider with only what changed:
  "Opus high → Sonnet medium". A handoff shows "Context handed off from
  Work on hub".

**Remembered choices.** A new thread starts with the last account, model and
options used; options are remembered per model. A project default overrides
that.

**Several models at once** (later): shift-click models on the new-thread
screen to start one thread and worktree per model, for comparing answers.

## 11.6 Settings: where each one lives

| Level | Stored | Examples |
|---|---|---|
| This device | The browser | Theme, queue-or-steer default, work detail level, sidebar width |
| Owner, on the hub | The hub's settings file, written sparse and atomically | Instances, favourites, default selection, notification rules, node roles |
| Machine | Same file, per machine | Idle close time, agent cap, memory reserve, worktree folder |
| Project | `.papaya.json` in the repository, plus per-project overrides on the hub | Default model, setup command, default permission mode |

Resolution for any setting: **project override on the hub → project file →
machine → owner → built-in default**. A changed setting reaches open browsers
at once over the socket, already redacted. Settings are not synced between
people.

**Fallback model.** T3 has a `fallbackModelSelection` used automatically for
new threads when the default's limit window is exhausted. Papaya takes it:
when an account is limited, a new message offers "Send with <fallback>"
instead of failing.

**Small model for titles** and other short text: `haiku` on the same account
by default, changeable in settings.

## 11.7 Permission mode at start: autonomous by default

The owner's instruction: an agent session should always start in the most
autonomous mode its kind has, never in the mode that asks before every step.

| Agent kind | Default start mode |
|---|---|
| Claude Code | `auto` (the agent decides, with its own safety checks) |
| Codex | its full-auto mode |
| Others | the most autonomous mode the adapter offers |

- This is the built-in default of the setting `defaultPermMode`, overridable
  per owner, machine, instance and project, by the resolution order above.
- A thread shows its mode in the header and it is one click to change.
- Two rules still hold whatever the mode: a run started by another agent runs
  at the lower of the two agents' modes
  ([12 T5, 05](12-review-resolutions.md)); and an agent started by an agent
  never gets more than its parent ([13](13-orchestration.md)).
- For teammates the admin sets the highest mode allowed per machine.

Launching in `auto` still installs the permission channel, so the few things
the agent does ask about arrive as cards.

## 11.8 What changes in the plan

- `threads.account` becomes `threads.instance_id`; the model selection
  `{instanceId, model, options[]}` is stored on threads, runs and defaults.
- New: `instances` in the hub settings, the secrets directory, `models.json`,
  the probe, the picker, the switch divider item.
- Phase 6 in the implementation plan is this document. The parts the pilot
  needs (default instance, model picker with what the CLI reports, start in
  `auto`) move into Phase 1.
