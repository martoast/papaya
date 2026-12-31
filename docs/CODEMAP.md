# Papaya code map

Start with the symptom. Follow the links to the code that owns the decision, then open the test beside it. [Performance review](PERFORMANCE.md) lists measured work and the next experiments.

**Fast routes** · [Home and chat loading](#open) · [Send and recover](#send) · [Switch models](#switch) · [Agents and permissions](#agents) · [Feature index](#features) · [Tests](#tests)

## Where to start

| If you are changing… | Open first | Check alongside it |
| --- | --- | --- |
| A screen or gesture | [Browser entry](../web/src/main.js) and [chat UI](../web/src/chat/) | [Playwright flows](../web/tests/chat/) and adjacent `*.test.js` files |
| A chat command or event | [Wire types](../internal/agent/wire.go) and [thread commands](../internal/threads/commands.go) | [Socket handler](../internal/httpapi/chat_ws.go) and [browser reducer](../web/src/chat/store.js) |
| State that survives restart | [Store interface](../internal/store/store.go) and [SQLite](../internal/store/sqlite.go) | [Durability tests](../internal/threads/durability_test.go) and [migration tests](../internal/store/sqlite_internal_test.go) |
| A remote process | [Runner protocol](../internal/runner/protocol.go) and [runner entry](../cmd/papaya-runner/main.go) | [Binary selection](../internal/runnerbin/runnerbin.go) and [install tests](../internal/runner/install_test.go) |
| A command-line helper | [Tools](../bin/) and [bundled skills](../skills/) | [Agent messaging guide](AGENT-MESSAGING.md) and [theme guide](THEMES.md) |
| Build or packaging | [Make targets](../Makefile), [Docker build](../Dockerfile) and [deployment files](../deploy/) | [CI](../.github/workflows/ci.yml) and [release](../.github/workflows/release.yml) |

## How the pieces fit

```mermaid
flowchart TD
  U["Browser · web/src/main.js"] --> C["Chat · live.js"]
  U --> T["Terminal · terminal.js"]
  C -->|"HTTP + /ws/chat"| H["internal/httpapi"]
  T --> H
  H -->|"chat commands"| A["internal/threads · one actor per live thread"]
  H -->|"terminal sessions"| B["internal/hub"]
  A <-->|"batch + replay"| S[("internal/store · SQLite")]
  H -->|"scoped reads"| S
  A <-->|"commands and updates"| D["internal/agent · provider adapters"]
  A <-->|"runner protocol"| R["internal/runner · hub client"]
  R --> X["internal/sshx · verified target"]
  B --> X
  X --> P["cmd/papaya-runner · target process"]
  X --> Y["Remote shell or tmux"]
  P <--> Z["Agent CLI"]
```

[Hub startup](../cmd/papaya/main.go) starts the tailnet node, SSH pool and HTTP server. Follow `enableChat` into [chatwire.Open](../internal/chatwire/chatwire.go) for production chat wiring. [Routes](../internal/httpapi/routes.go) cover the app and terminals. [Chat routes](../internal/httpapi/chat.go) register the chat endpoints. The browser bundle comes from [web](../web/) and is embedded for release. [site](../site/) is separate.

| Term | What to follow |
| --- | --- |
| Thread | The durable conversation. Follow `threadId` across the [wire](../internal/agent/wire.go), [manager](../internal/threads/manager.go) and [store](../internal/store/store.go). |
| Run | One turn in a thread. Follow `runId` for queueing, status and result. Background work can outlive the turn. |
| Item | One timeline entry, such as a message, tool call or file. The UI can group several items into a row. |
| Session | Check which layer uses the word. A [terminal session](../internal/hub/session.go), a provider's native session and a [person's approval session](../web/src/chat/requests/session.js) have different lifetimes. |

<a id="open"></a>
## Open Home or a chat

1. **Before the first screen** — [boot.js](../web/public/boot.js) starts a one-shot recovery timer and uses the previous chat-mode hint to start downloads and a socket. [Cold launch tests](../web/tests/chat/startup-recovery.spec.js) cover stale files and stalled requests. [main.js](../web/src/main.js) checks capabilities in `initChat`. [earlySocket.js](../web/src/chat/earlySocket.js) buffers the handshake. The hint grants no access.
2. **Home** — [live.js](../web/src/chat/live.js) chooses the layout. [PhoneHome](../web/src/chat/sidebar/PhoneHome.jsx) and desktop use [HomeView](../web/src/chat/home/HomeView.jsx). Follow `GET /api/chat/home` to [homeFor](../internal/httpapi/chat_home.go) and [waitingForChats](../internal/httpapi/chat_waiting.go). The shell is the live list of accessible threads and machines.
3. **Tap a row** — `openThread` in [live.js](../web/src/chat/live.js) selects a [tab](../web/src/chat/tab.js). [index.js](../web/src/chat/index.js) counts subscriptions. [socket.js](../web/src/chat/socket.js) sends `thread.subscribe` to [chat_ws.go](../internal/httpapi/chat_ws.go). In [commands.go](../internal/threads/commands.go), `handleSub` chooses complete replay or a snapshot. [subscribe.go](../internal/threads/subscribe.go) streams changes after that boundary.
4. **Paint messages** — [browser store](../web/src/chat/store.js) → [row grouping](../web/src/chat/rows.js) → [Timeline](../web/src/chat/timeline/Timeline.jsx) → [item renderers](../web/src/chat/timeline/items.jsx). The snapshot's 40 items and the phone's first 10 rendered rows are separate limits. Check [scroll anchoring](../web/src/chat/scroll.js) when older content loads.
5. **Return after sleep** — `wake` in [main.js](../web/src/main.js) → [chat connection](../web/src/chat/connection.js) and [reachability](../web/src/connectivity.js). Test Home with zero open tabs too. Recent pages stay in memory. [Persistent transcript caching](../web/src/chat/threadCache.js) is disabled.

<a id="send"></a>
## Send a message and recover it

| Symptom | Trace |
| --- | --- |
| Tap Send and nothing changes | [Composer](../web/src/chat/composer/Composer.jsx) → [browser outbox](../web/src/chat/composer/outbox.js) → [socket](../web/src/chat/socket.js). Follow `clientId` through acknowledgment and status lookup. A lost acknowledgment leaves an uncertain result. Check the receipt before resending. |
| Follow-up waits while a chat works | [Composer](../web/src/chat/composer/Composer.jsx) → [outbox](../web/src/chat/composer/outbox.js) → [decideSend](../internal/threads/commands.go) → [joinTurn / joinOnStart](../internal/threads/join.go). Check [burst and promotion tests](../internal/threads/join_test.go) and [phone and desktop](../web/tests/chat/follow-up.spec.js). |
| Command refused or queued twice | [Socket command lane](../internal/httpapi/chat_ws.go) → [caller](../internal/httpapi/chat_caller.go) → [handleCmd / decideSend](../internal/threads/commands.go). Read [the actor rules](../internal/threads/doc.go) before changing ordering. |
| Accepted, but the agent never starts | [Actor](../internal/threads/actor.go) → [runner client](../internal/runner/client.go) → [target daemon](../cmd/papaya-runner/daemon.go). Check [machine identity](../internal/httpapi/chat_target.go), [SSH pool](../internal/sshx/pool.go), then [adapter launch](../internal/agent/). |
| Output missing after restart | [Target log](../cmd/papaya-runner/log.go) and [lost lines](../cmd/papaya-runner/lost.go) → [actor](../internal/threads/actor.go) → [batch](../internal/threads/batch.go) → [SQLite](../internal/store/sqlite.go). Check runner progress separately from the browser's committed sequence. |
| Stop hangs or work resumes unexpectedly | [Forced stop](../internal/threads/forcestop.go), [retry](../internal/threads/retry.go), [idle shutdown](../internal/threads/idle.go) and [machine verification after restart](../internal/httpapi/chat_restart.go). Verify the real target process and its log before trusting a UI status. |

**Two outboxes** — The browser tracks commands to the hub. The durable outbox tracks work from the hub to the runner. The actor commits the visible changes, events, delivery state and command receipt together. Preserve the [store contract](../internal/store/store.go) and update the [in-memory test implementation](../internal/threads/memstore/memstore.go) when it changes.

<a id="switch"></a>
## Switch models or investigate lost context

- **Missing option** — [discovery](../internal/providers/discovery.go) → [provider API](../internal/httpapi/chat_providers.go) → [grouping](../web/src/chat/composer/modelGroups.js) → [picker](../web/src/chat/composer/ModelPicker.jsx). Check the target machine, installed CLI version and selected account. [Display names](../web/src/chat/composer/modelName.js) are separate from IDs.
- **Wrong account or engine** — [accounts](../internal/httpapi/chat_accounts.go), [payer](../internal/httpapi/chat_payers.go), [driver](../internal/threads/driver.go) and [switch state](../internal/threads/switch.go). Inspect the [adapter contract](../internal/agent/adapter.go) and the relevant [Claude](../internal/agent/claude/), [Codex](../internal/agent/codex/) or [Gemini](../internal/agent/gemini/) implementation.
- **Missing history** — Compare the saved items with [state](../internal/threads/handoff/state.go), [digest](../internal/threads/digest.go) and [handoff selection](../internal/threads/handoff/handoff.go). For explicit history requests trace [tool](../internal/peers/history.go) → [scoped reads](../internal/httpapi/chat_history.go) → [formatting and pagination](../internal/threads/handoff/history.go). Test switching away and back.

<a id="agents"></a>
## Agent tools and trust boundaries

For Conductor recall, start with the [memory API](../internal/httpapi/chat_memory.go) and [per-person memory store](../internal/memory/store.go). Thread handoff and Conductor memory are separate reads.

[Tool launch](../internal/agent/papayatools.go) → [runner bridge](../cmd/papaya-runner/) → [thread peer handling](../internal/threads/peer.go) → [tool dispatch](../internal/peers/peers.go) → [hub operations](../internal/httpapi/chat_peers.go). Follow the calling thread identity through every step.

- **Access changed mid-request** — Start with [tailnet identity](../internal/tsnode/), [scope](../internal/httpapi/scope.go), [security middleware](../internal/httpapi/security.go) and [guarded writes](../internal/httpapi/chat_guard.go). Check revocation during delivery and reconnect. Keep host verification in [sshx](../internal/sshx/hostkey.go).
- **Who can act** — [Foreground tracking](../web/src/chat/foreground.js), [request UI](../web/src/chat/requests/), [hub policy](../internal/httpapi/chat_policy.go), [mode transitions](../internal/threads/mode.go) and [approval relay](../internal/httpapi/chat_relay.go). A peer message alone cannot grant a person's authority.
- **Sharing** — Trace [local shares](../internal/httpapi/chat_shares.go) separately from [linked hubs](../internal/httpapi/federation.go) and [federated peers](../internal/httpapi/federation_peers.go). Credentials stay on their own hub. Use synthetic identities in tests and examples.

<a id="features"></a>
## Feature index

| Area | Browser | Hub or target | Start testing here |
| --- | --- | --- | --- |
| Projects, leads, settled rows | [Groups](../web/src/chat/projects/), [navigation](../web/src/chat/sidebar/navModel.js) | [Projects](../internal/httpapi/chat_projects.go), [lead tools](../internal/peers/lead.go) | [Project flows](../web/tests/chat/projects.spec.js) |
| Conductor, goals, waiting | [Conductor](../web/src/chat/conductor/), [goals](../web/src/chat/goal/) | [Watcher](../internal/httpapi/chat_watcher.go), [tools](../internal/httpapi/chat_conductor_tools.go), [timers](../internal/httpapi/chat_timers.go) | [Watcher](../internal/httpapi/chat_watcher_test.go) |
| Replies, images, video | [Replies](../web/src/chat/reply/), [gallery](../web/src/chat/timeline/Gallery.jsx), [zoom](../web/src/chat/timeline/imageZoom.js), [uploads](../web/src/chat/composer/attachmentQueue.js) | [Attachments](../internal/httpapi/chat_attach.go), [media](../internal/httpapi/chat_media.go), [inspection](../internal/attach/) | [Media](../web/tests/chat/proof-media.spec.js), [zoom](../web/tests/chat/image-zoom.spec.js) |
| Usage and billing display | [Usage](../web/src/chat/usage/) | [API](../internal/httpapi/chat_usage.go), [usage](../internal/usage/), [vault](../internal/vault/) | [Usage](../web/tests/chat/usage.spec.js) |
| Terminal tabs and reconnect | [Tabs](../web/src/tabs.js), [terminal](../web/src/terminal.js) | [Sessions](../internal/httpapi/sessions.go), [terminal hub](../internal/hub/), [SSH](../internal/sshx/) | [Reconnect](../test/reconnect_test.go) |
| Push and voice | [Devices](../web/src/chat/devices/), [voice](../web/src/voice.js) | [Push](../internal/httpapi/chat_push.go), [voice calls](../cmd/papaya/voicecalls.go), [transcription](../internal/transcribe/) | [Voice](../test/voice_test.go), [push](../internal/webpush/) |
| Setup, assets and themes | [Setup](../web/src/setup.js), [theme picker](../web/src/themepicker.js) | [Setup](../internal/setup/), [assets](../internal/httpapi/assets.go), [themes](../internal/themes/) | [Assets](../internal/httpapi/assets_test.go), [themes](../internal/httpapi/themes_test.go) |

<a id="tests"></a>
## Pick a narrow test

Run from the repository root unless the example changes directory. These are independent starting points. See [development setup](../README.md#development) and [the browser configuration](../web/playwright.config.js) for prerequisites.

```sh
go test ./internal/threads -run 'Test(ReceiptIsCommittedWithItsEffects|SubscribeSnapshotThenLiveUnderAConcurrentTurn)$'
go test ./internal/threads/handoff -run '^TestHistory'
go test ./internal/httpapi -run '^TestHomePage'
(cd web && node --test src/chat/connection.test.js src/chat/rows.test.js)
(cd web && npm test -- tests/chat/home.spec.js)
```

[Architecture checks](../test/arch/arch_test.go) cover boundaries such as listeners, WebSocket writers and host keys. [Chatflow](../test/chatflow/doc.go) exercises real wiring with a fake CLI. [Browser fixtures](../web/tests/chat/live-hub.js) can simulate delays, access changes and disconnects. A mocked browser pass alone cannot establish real SSH or database latency.

When moving an entry point, update its link and nearest test here. Keep [design history](chat/README.md) for rationale. Check current behavior against code and focused tests.

### Updating the UI without restarting the hub

[Release handler](../internal/httpapi/releases.go) · [Switch and fallback tests](../internal/httpapi/releases_test.go)

By default the hub serves its embedded build. For independent UI releases, set
`PAPAYA_UI_RELEASES` to a dedicated read-only mount containing only trusted
production builds. Create a new immutable directory per build and atomically
replace a relative symlink named for the running hub version with its directory
name. Keep previous hashed assets available for tabs still open. Never mount
the data volume or a source checkout here.

Verify the served HTML and scripts before accepting the switch. Restore the
old link to roll back, or remove it for the embedded build. A different hub
version uses its own link. UI releases must remain compatible with the running
API. Changes to storage formats or migrations require a verified backup.
