# UI package U1: chat module foundation

Branch `chat-ui-u1`. Scope: docs/chat/08-implementation-plan.md U1, as
briefed: Preact and build wiring, the socket client, a mock socket that plays
the fixtures, the store, the shared interface helpers of document 14, a
minimal thread view, tab kind `chat`, and a development entry. No Go file and
no other document was changed.

## What exists

All paths under `web/`.

| File | What it is |
|---|---|
| `package.json`, `package-lock.json` | `preact` (11.2.0) added as the only runtime dependency; script `test:unit`. |
| `vite.config.js` | esbuild compiles JSX for Preact (`jsx: 'automatic'`, `jsxImportSource: 'preact'`); no plugin, no eval. |
| `src/chat/socket.js` | `createSocket({url, onFrame, onState})`: parses frames, `send(command)` adds a `clientId` to every state-changing command and resolves with its `ack`; `ok:false` rejects with the ack's code; no ack in 10 s (or a close) rejects with code `unknown`, keeps the command listed as pending and never re-sends. Subscriptions are remembered and sent on every open. `close()` / `reopen()`, no reconnect policy (U7). |
| `src/chat/mockSocket.js` | `createMockSocket({fixture, realtime, clock})`: the real `createSocket` talking to a fake hub through a fake WebSocket. Plays frames in order (at `at` pace with `realtime`, else as fast as the injected clock allows), stops at `_expect` until a command equal in every field (clientId only has to be a non-empty string) arrives, acks it, continues. A wrong state-changing command gets `ok:false, code:"invalid"` and goes into `mismatches`. |
| `src/chat/store.js` | Framework-free client state: shell list, and per thread: thread, runs, items sorted by (pos, id), requests, last seq, synced flag, stream overlays. The R2 rules; immutable updates; per-thread subscribers; selectors that keep references while nothing changed. |
| `src/chat/rowText.js` | Pure functions: row label, one-line text per item type, thread title, status words. |
| `src/chat/ChatThread.jsx` | Minimal Preact view: header (name or title, machine, status with a stepped pulse) and the timeline as a list. Rows take an id and subscribe to their own entry; all content is text nodes. |
| `src/chat/index.js` | `mountChat(container, {socket, threadId})` returns `unmount`; one store per socket (`storeFor`), thread subscribed while at least one view shows it. |
| `src/chat/chat.css` | The view's styles (14 px text, 46 rem column, 11 px metadata, 150 ms opacity arrival fade, reduced-motion fallbacks, status colours as variables over the app's tokens). |
| `src/chat/tab.js` | `ChatTab`: the parts of `TerminalTab`'s interface the tab bar, grid and main.js use; mounts a chat thread in the cell. |
| `src/chat/devFixture.js` | `?chat-fixture=<name>` entry: one chat tab driven by the mock socket and that fixture; `&chat-realtime=0` plays at full speed; the mock is `window.papayaChatMock`. |
| `src/chat/helpers/clock.js` | The injectable clock type and the system clock. |
| `src/chat/helpers/equal.js` | `deepEqual` for JSON values. |
| `src/chat/helpers/delayedStatus.js` | A status shows after 400 ms, stays at least 400 ms; urgent states show at once. |
| `src/chat/helpers/tick.js` | One shared one-second tick writing `textContent`, class `chat-tabular` for tabular numerals, drops removed elements. |
| `src/chat/helpers/visibleAnimation.js` | Sets `--visible-animation-state` running/paused from viewport intersection, document visibility and reduced motion; `will-change` only while running. |
| `src/chat/helpers/composerFocus.js` | Forwards a printable key or a paste to the end of the composer only when nothing else has a claim (focused control, terminal, dialog, editor, modifier, IME, pointer held). |
| `src/chat/fakes/manualClock.js` | Manual clock for the unit tests (never imported by the page). |
| `src/chat/*.test.js`, `src/chat/helpers/*.test.js` | Unit tests (Node's runner), listed below. |
| `src/tabs.js` | `registerKind(kind, make)`; `add()` builds a registered kind instead of a terminal when `session.kind` is set; the dot reads the tab's state; `close()` deletes a server session only for a terminal; rename is not offered for a chat tab. Terminal tabs behave as before. |
| `src/main.js` | The dev entry (dynamic import, only with `?chat-fixture`); `term?.cols`, search only for a terminal, resync never forgets a chat tab. |
| `tests/chat/fixture.spec.js` | Playwright spec, written and **not run** (see below). |

Preact and the chat code are in their own lazily loaded chunk; without the
parameter the page loads nothing of them. The built chunk contains the string
`innerHTML` once: Preact's own implementation of `dangerouslySetInnerHTML`,
which no chat code uses (`source.test.js` forbids it in the sources).

## Commands run and results

All from `web/`, each behind `flock /tmp/papaya-chat-build.lock nice -n 15`,
after checking `uptime`.

| Command | Result |
|---|---|
| `npm install --no-audit --no-fund --save preact` | added 44 packages (the existing dependencies plus preact 11.2.0) |
| `npm run test:unit` (three runs in a row at the end) | 99 tests, 99 pass, 0 fail, each run |
| `npx vite build` | built in about 5 s; chunks `index-*.js` (app) and `devFixture-*.js` (chat, 33.9 kB, 13.3 kB gzip) plus one chunk per fixture. The existing warning about the main chunk being over 500 kB is unchanged. |

The script is `node --test "src/chat/**/*.test.js"`, not `node --test
src/chat` as briefed: Node 22 treats a directory argument as a file and fails;
the glob is expanded by Node itself.

Unit tests: `socket.test.js` (clientId added, ack resolves, `ok:false`
rejects with code, timeout reports unknown and never re-sends, late ack,
offline, close, reopen, subscriptions), `store.test.js` (duplicate and older
seq ignored, snapshot clears overlays, overlay ignored once committed, lower
rev ignored, identity of unchanged items, sort with equal pos and moved pos,
selector stability, shell list), `mockSocket.test.js` (waits at `_expect`,
match acks and continues, mismatch recorded and not advancing, missing
fields not advancing, realtime pacing, close and reopen, every fixture played
to the end), `replay.test.js` (every fixture through the mock into the store:
final status, seq, items by type, runs and requests per fixture),
`rowText.test.js`, each helper's test, and `source.test.js` (no HTML sinks,
eval, `new Function`, console.log or leftover markers in the chat sources).

## Not run here: the Playwright spec

Browsers must not run on this machine, so `tests/chat/fixture.spec.js` was
written and not run. It checks: `01-plain-answer` renders the header and the
final assistant text; `05-attachments-xss-agent-message` shows
`<script>alert(1)</script>` as text, has no `.chat script` or
`.chat img[onerror]`, no image or `javascript:` link, and fires no dialog;
`02-tools-approval` waits for the allow command (sent through
`window.papayaChatMock`) and then completes; without the parameter no chat
code is loaded.

To run it elsewhere (a machine where Playwright may run, with Go available,
since the config builds the page and starts `test/devserver`):

```
cd web
npm install
npx playwright install chromium
npx playwright test tests/chat/fixture.spec.js
```

To look at a fixture by hand: `npm run dev` there, then open
`http://localhost:5173/?chat-fixture=01-plain-answer` (any fixture name
without `.json`; add `&chat-realtime=0` to skip the recorded pace).

## The checklist (docs/chat/14-interface-feel.md 14.13)

| # | Check | State after U1 |
|---|---|---|
| 1 | Loops use `steps()`, at most 30, transform or opacity only | Satisfied: the only loop, the working pulse, is `2s steps(6)` on opacity. |
| 2 | A loop is paused unless on screen and the tab visible | Satisfied by `visibleAnimation.js` (unit tested); the pulse's CSS reads `--visible-animation-state` and defaults to paused. |
| 3 | Every animation has a reduced-motion fallback | Satisfied for both animations (arrival fade, pulse); the helper keeps loops paused under reduced motion. |
| 4 | A streamed block fades in once, 600 ms, never replayed | U3 (Markdown blocks). |
| 5 | Panels open in 0 ms; nothing animates two frames after navigation | U2 (thread switch in the timeline) and U6 (sidebar navigation); no panels in U1. |
| 6 | Fades 150 ms, hover 200 ms, dialogs 200 ms at 0.98 | Partly: the row arrival fade is 150 ms opacity. Hover reveals: U2; dialogs: U5. |
| 7 | Pressed button 0.97; disabled 64% | U4 (no buttons in U1). |
| 8 | A status appears after 400 ms and stays 400 ms | Helper satisfies it (`delayedStatus.js`, tested) and the view uses it for "Loading…"; reconnect states use it in U7, send states in U4. |
| 9 | Transient status lines take zero layout height | Satisfied for "Loading…" (zero-height overlay); "Reconnecting" in U7. |
| 10 | Banners have a fixed order and never swap | U4/U5 (banners above the composer). |
| 11 | Long user message folds at 11 rem only when 22 rem or more | U2. |
| 12 | Timers on one shared tick, tabular numerals | Helper satisfies it (`tick.js`, tested); first used by "Working for" in U2. |
| 13 | Sent message on screen in the same frame the composer clears | U4. |
| 14 | A failed send restores the draft | U4 (the socket already distinguishes `offline`, a refusal code, and `unknown`). |
| 15 | After a stop lands, 500 ms click guard | U4. |
| 16 | Upload failure shows Retry on the chip | U4. |
| 17 | A printable key outside an input goes to the composer | Helper satisfies the amended rules (`composerFocus.js`, tested); wired to the composer in U4. |
| 18 | Stop, Scroll to end, Cancel do not take focus | U4 (Stop, Cancel), U2 (Scroll to end). |
| 19 | Closing a dialog or palette returns focus | U5 (cards and dialogs); the palette has no package yet. |
| 20 | Esc one layer; held Esc does not repeat | U4/U5. |
| 21 | Shortcut labels from the binding table, in tooltips | Not assigned to a package in 08; first needed by U4. |
| 22 | Tooltips 600 ms, at once within 400 ms | Not assigned to a package in 08; first needed by U4. |
| 23 | New turn 24 px from the top; jump button rules | U2. |
| 24 | Row actions in the page; 44 px touch targets | U2 (row actions), U6 (sidebar rows). |
| 25 | Working or read sidebar rows recede to 70% | U6. |

## Found in the contract and fixtures (not changed here)

1. **No fixture uses `thread.stream`.** 12 R2 says streaming text travels as
   `thread.stream` (no seq, rising `rev`) and only the final item is a
   committed `thread.event`. Fixtures 01, 02 and 05 send every streaming
   version as a `thread.event` with `streaming: true`, each taking a seq.
   They should be rewritten: each streaming version becomes
   `{"type":"thread.stream","threadId","itemId","itemType","runId","pos","rev","text"}`
   and only the completed item stays a `thread.event`. The store handles both;
   the overlay path is covered by unit tests only until then.
2. **The fixtures do not record the page's subscribe.** The mock starts on
   the first `shell.subscribe` / `thread.subscribe` it receives. Each fixture
   should begin with an `_expect` for it (for example
   `{"type":"thread.subscribe","threadId":"t_demo1"}`), so the subscribe
   shape is checked like every other command.
3. **03-question-plan never resolves `q_2`.** After the answer, the question
   item completes and the thread runs again, but no `request` event moves
   `q_2` to `resolved`; the store therefore ends with it pending (the replay
   test records this). Add a `request` event with `status: "resolved"` and
   the answer after the `_expect`.
4. **`Request.payload` has no defined shape per kind.** It is a raw message in
   types.go; 02's `q_1` payload is `{toolName, input}` while 03's `q_3`
   payload is Approval-like (`requestId, kind, title, detail`). U5 needs one
   shape per kind, written in types.go.
5. **`shell.removed` has a constant but no struct**; the store assumes
   `{type, seq, threadId}`. `shell.snapshot`, `shell.thread` and
   `thread.synced` have no structs either, and `machines[]` in
   `shell.snapshot` has no type (the fixture uses `name, online, agents,
   lastSeen`). They should be Go structs in wire.go.
6. **A failed subscribe has no answer.** Subscribes carry no `clientId`, so
   an `ack` cannot be matched to one; a thread the person may not see (12 T2)
   or that does not exist needs a frame such as
   `{"type":"thread.error","threadId","code"}`, or subscribes need a
   `clientId`.
7. **Document 04 4.3 step 7** shows `"event":{"kind":"item","item":{…}}`;
   wire.go and the fixtures use `"event":{"kind","payload"}`. Document 04
   should say `payload`.
8. **Document 02 section 2.3** still lists `scope` on `request.respond`,
   `mode` on `thread.set`, `clientId` only on `message.send`, an event kind
   `steer` that types.go does not have, and lacks `thread.stream`,
   `shell.removed` and `output.unsubscribe`. It should be brought in line with
   wire.go (12 says the implementing package does this; this package was told
   not to touch documents).
9. **`Thread.lastSeq` in fixture payloads** is 0 in every thread event except
   the last of 01 (22). If the field is meant to be the thread's committed
   sequence it should rise; if not, it should not be on the wire.
10. **Overlays on reconnect (for U7).** R2 discards every overlay on
    reconnect; the store discards them on `thread.snapshot` only, and a
    resume by `afterSeq` brings no snapshot. U7 needs a store call that drops
    a thread's overlays when its socket reopens.
11. **Terminal-only paths reachable from a chat tab** (only via the dev entry
    today): voice input transcribes into the active tab's session, the touch
    key pad writes to the active tab, and drag-and-drop uploads target it.
    When chat tabs become real these must route to the composer (U4).
