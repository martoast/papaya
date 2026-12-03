# Progress: Henry2 (UI, branch `chat-ui`)

## Done

### U1 (merged from `chat-ui-u1` @ dd37af6)

Reviewed against 14 and 12 and kept as written; see `ui-u1.md`. After
merging `origin/chat`, the replay tests expect streamed text as
`thread.stream` frames and check that each one shows as an overlay until the
committed item replaces it.

### U2: timeline

| File (under `web/src/chat/`) | What it is |
|---|---|
| `rows.js` | Items → rows, pure. Finished work next to each other becomes one group ("Ran 3 commands, edited 2 files"). A finished run folds under "Worked for 3 m 12 s" / "You stopped after 40 s" / "Failed after 9 s". Never folded: the answer (`final`, else the part's last assistant message), errors, pending approvals, questions and plans, todo lists, notices, checkpoint, compaction. A steer starts a new part that folds on its own. "Working for" follows an active run only while nothing in it is live. A subagent's items (by `parentId`) nest under it. `createRowBuilder` keeps row identity. |
| `scroll.js` | Following means within 48 px of the end. A new turn of the person's own goes 24 px from the top (a spacer makes room and shrinks as the answer grows), clamped. When scrolled away, the row being read stays put: the browser's own anchoring is off, and the controller keeps the anchor row's offset through new content, folds, earlier turns and resizes. The jump button appears 150 ms after leaving the end and hides at once. |
| `timeline/Timeline.jsx` | Rows memoized by identity; an item row subscribes to its own entry. "Load earlier turns" (button, pages via `GET /api/threads/{id}/history`). Rows present at the first paint, and for two frames after it, never get the arrival animation. |
| `timeline/items.jsx` | One view per item type (all 19 v1 types). Work rows open to their detail; a body left out of the snapshot is fetched on open (`GET /api/items/{id}`), and a failure reads "Couldn't load. Click to retry." in place. Approval, question and plan cards show their state; their buttons are U5. A message from another agent is one folded line, "Atlas → Robin: first words…", which opens to the text and a link to the sender's thread (`papaya:open-thread` event; the sidebar acts on it in U6). |
| `timeline/bits.jsx` | `Elapsed` (the shared tick), `Spinner` (stepped, visible-only), `useDelayed` (400/400), `WithBody`, `Toggle`. |
| `store.js` | `applyHistory(threadId, page, cursor)`: adds earlier items once; a page for a stale cursor is dropped. |
| `devBigThread.js` | `?chat-fixture=big-<rows>`: a synthetic thread for the scroll test. |

No virtualization: bounded history plus `content-visibility: auto` (12,
"before the pilot"). "Work detail while running: all, failures or none" is
left to after the pilot (agreed with Henry).

### U3: Markdown and code

- **Markdown is rendered from markdown-it tokens straight to Preact elements.
  No HTML string exists and nothing is assigned as HTML; the token map in
  `markdown/render.js` is the allow list, and a token type it does not name
  renders as its text (unit test).**
- **highlight.js output is parsed by DOMParser and only text plus
  `span.hljs-*` classes are kept (`markdown/highlight.js`).** The core and
  each language load on first use, as separate chunks.
- `markdown/split.js`: blocks cut at blank lines, never inside a fence or a
  list; it gives up on link reference definitions, footnotes, setext headings
  and raw HTML lines. Each block is its own memoized component.
- Links: http, https and mailto only; external ones `target=_blank
  rel="noopener noreferrer"`. **Images:** the page's CSP (`img-src 'self'
  data: blob:`) blocks remote images, so instead of "load image" an image is a
  link to its address ("Image: alt"). Inline code that looks like a file path
  (`:line`, `:line-line`, `:line:col`, `#L10-L20`) is a chip that dispatches
  `papaya:open-file {path, line, endLine}` (the preview panel is S6).
- Code blocks: title from `title=` or a name-like token, Copy (a check for one
  second), Wrap, `diff` coloured by line; while the fence is open each line
  is its own component, so finished lines keep their nodes.
- Headings: `#` renders as h3 and `##` as h4, at 1.25 rem at most (14.5).
- In the built chunks, `innerHTML` appears only inside library code the chat
  never calls: Preact's `dangerouslySetInnerHTML` and highlight.js's
  `highlightElement`. `source.test.js` forbids it in the chat sources.

### Fixtures added (contract; the Go check passes)

- `06-long-stream.json`: a long user message, then an answer streamed in 14
  releases: a heading, a paragraph, a list released in two parts, a fence that
  streams open line by line and closes, a table, a bullet list, a closing line.
- `07-more-items.json`: a message from another agent (`sender.kind: "agent"`),
  a warning notice, a web search and a page fetch, and a subagent with a
  search and a read nested by `parentId`.

The generator is not in the repository; the files are the source.

## Verification (commit in the message to Henry)

| What | Where | Result |
|---|---|---|
| `npm run test:unit` | hub box, behind the lock | 144 pass |
| Go fixture check (`-run Fixture ./internal/agent/`) | hub box, behind the lock | ok (all 8 fixtures) |
| `npx vite build` | hub box, behind the lock | ok; the chat chunk is 173 kB (71 kB gzip), highlight core 21 kB, one chunk per language |
| Playwright, whole suite (`tests/`) | test workstation: page and dev server built on the hub box, run there | 151 pass, 0 fail |
| … of which `tests/chat/` | same | 16 pass: block renders while 06 streams = 16 for 14 frames and 8 blocks; 2,000-row scroll p95 frame gap 33 ms (headless) |

How the browser run is done: the test workstation has no Go or npm, so the
hub box builds `web/dist` and the dev server binary (`CGO_ENABLED=0 go build
./test/devserver`), copies `web/` (with `node_modules`), `bin/` and
`test/fixtures/` across, starts the server on 127.0.0.1:8099, and Playwright
reuses it.

## Checklist (14.13 as amended by 12 Part 5)

| # | Check | How it is covered |
|---|---|---|
| 1 | Loops stepped ≤ 30, transform/opacity only | `css.test.js` (every infinite animation uses `steps(n≤30)`; every keyframe touches only opacity and transform): pulse `steps(6)`, spinner `steps(8)` rotate |
| 2 | Loops paused unless seen | `css.test.js` (each loop reads `--visible-animation-state`, default paused); `Spinner` and the status dot use `markVisibleAnimation`; its unit tests (U1) |
| 3 | Reduced-motion fallback | `css.test.js` (each animated class in the reduced-motion block; transitions off there too) |
| 4 | Streamed block fades once, 600 ms, never replayed | `css.test.js` (600 ms); "once" is the `shown` set in `Markdown.jsx` keyed by item and block. Manual: watch 06 stream, scroll away and back, and open and close the fold above it: nothing fades again |
| 5 | Panels 0 ms; nothing animates two frames after navigation | Playwright "rows present at the first paint do not animate". Panels: not this package (S6, Henry2); thread switching: U6 |
| 6 | Fades 150, hover 200, dialogs 200 at 0.98 | `css.test.js` (jump fade 150, toggle hover 200, arrival 180 + 4 px). Dialogs: U5 |
| 7 | Pressed 0.97; disabled 64% | `css.test.js` (toggle, code buttons, disabled link). Composer buttons: U4 |
| 8 | Status after 400 ms, kept 400 ms | `delayedStatus` unit tests; used for "Loading…" (thread, body, earlier turns) |
| 9 | Transient status takes no height | "Loading…" sits in a zero-height overlay and the jump button is absolutely positioned. Manual: the timeline does not move when either appears. "Reconnecting": U7 |
| 10 | Banners fixed order | not this package (U4/U5) |
| 11 | Long user message folds at 11 rem only when ≥ 22 rem | Playwright "a long user message folds at 11 rem…" (06 folds, 01 does not, Show full message and Show less) |
| 12 | Timers on one tick, tabular numerals | `tick` unit tests; `Elapsed` is the only timer in rows ("Working for", live work, subagent, retry countdown) |
| 13–16 | Send, draft restore, stop guard, upload retry | not this package (U4) |
| 17 | Type to the composer | helper and tests from U1; wired in U4 |
| 18 | Stop, Scroll to end, Cancel take no focus | Scroll to end: Playwright jump-button test (`preventDefault` on pointer-down; focus not on it after the click). Stop and Cancel: U4 |
| 19, 20 | Focus return; Esc one layer | not this package (U5/U4) |
| 21, 22 | Shortcut labels; tooltip timing | not this package (U4) |
| 23 | New turn 24 px from top; jump button after 150 ms, hides at once, names what is below | `scroll.test.js` (48/24/150), Playwright jump-button test (not at once, then "Scroll to end", hides at once). Placement after Send is tested in U4, when there is a Send; the "· 2 queued" part comes with the queue (U4) |
| 24 | Row actions in the page; 44 px touch targets | All row actions (open, Copy, Wrap, Show full message) are real buttons, always in the page; none is hover-only. `@media (pointer: coarse)` gives toggles, links and the jump button 44 px. Manual at phone width: S8 |
| 25 | Sidebar rows recede | not this package (U6) |

Definition of done added by 12 Part 5, for the review: keyboard only (Tab to
each toggle, Enter or Space opens and closes, focus ring visible) and 200 %
zoom (the column reflows; tables and code scroll inside themselves) are manual
checks for this package. The screen-reader pass covers send, approve, deny
and stop, so it starts with U4/U5.

### U4: composer (pilot scope from 12)

Send, queue, stop and force stop, drafts, the model and permission pickers.
Steering and the effort picker are out of the pilot (12); attachments wait
for the hub side (S3).

| File (under `web/src/chat/`) | What it is |
|---|---|
| `composer/outbox.js` | Sends waiting for an answer. A valid Send adds the entry in the same handler that clears the composer, so both paint together. On `ok`, the entry stays until the committed `user_message` (the ack's `itemId`) is in the store, so it never blinks. If an ack has no `itemId`, a new committed message with the same text stands in. On a confirmed refusal (`offline`, or `ok:false`), the entry goes and the text returns in front of anything typed since, with the reason. On `unknown` (no ack in 10 s, or the socket closed), the entry stays, marked "May not have been sent", and "Send again" re-sends with the same `clientId`: the hub's receipt answers with the first result, so the message cannot be sent twice. "Edit" drops it and puts the text back. |
| `composer/drafts.js` | Per-thread drafts in localStorage, saved 300 ms after typing and at once on a send or a restore. Without storage, or when it throws, drafts live in memory. |
| `composer/Composer.jsx` | Enter sends (on a touch screen Enter is a new line); Arrow up in an empty composer recalls earlier prompts. The button says Queue while the agent works, and a queued message is listed above the composer (not in the timeline). Stop shows "Stopping…" with a timer and offers Force stop after 10 s, also when someone else started the stop. When the stop lands, Send ignores clicks for 500 ms. Stop and the other buttons beside the text do not take its focus. The pickers send `thread.set` and show the new value until the ack, then the thread's. Banners in a fixed order: machine offline, not connected (after 400 ms), usage limit, may-not-have-been-sent, error. Placeholders follow 14.9, but the default is "Ask anything" because @ and / do not exist yet. The composer is labelled "Message <thread>". |
| `shortcuts.js` | The binding table (key, command, when). Labels per platform (⌘. / Ctrl+.) and the key matching both read it. |
| `helpers/tooltip.js` | `data-tip` tooltips: 600 ms; at once within 400 ms of another closing; keyboard focus too; the shortcut comes from the table. |
| `rows.js` | A queued run's message is left out of the timeline. |
| `timeline/Timeline.jsx` | Pending rows; a just-sent message goes 24 px from the top while following. |
| `mockSocket.js` | Test controls: `refuseNext(ack)`, `loseNextAck({applied})`, plus receipts (the same `clientId` returns the first result). Like the hub, a send's ack names the `user_message` it created. |
| `tab.js`, `upload.js`, `main.js` | A chat tab focuses its composer. The keypad's paste goes into the composer and its key sequences do nothing in a chat. Dropped or pasted files and voice input on a chat tab show "not available yet" instead of reaching a terminal. |

Fixture `08-composer.json` (the Go check passes): send while idle; a second
message that queues; stop, then force stop; the queued run starting on its
own; then permission mode and model from the pickers. Every `_expect` is
exactly what the composer sends.

Contract gaps found (sent to Henry):
1. **Models**: the contract gives the thread's current model only. Until the
   hub reports what a login can use (11.4), the picker offers Default, Opus,
   Sonnet and Haiku (the CLI's aliases) plus the current model.
2. **Voice**: `/api/transcribe` types into a terminal session. A chat needs
   the text returned instead (no session, no injection).
3. **Removing or editing a queued message** (`queue.edit`) is left out: the
   run status a cancelled queued run ends in is not defined.

## Verification for U4

| What | Result |
|---|---|
| `npm run test:unit` (hub box, behind the lock) | 166 pass |
| Go fixture check | ok (9 fixtures) |
| Playwright `tests/chat/` (test workstation) | 25 pass, 9 of them composer: the full 08 flow with zero mismatches; Send → message on screen in the next frame, under 150 ms; the 500 ms guard after a stop; a refusal restores the draft with the reason; an unknown outcome and Send again with the same clientId; a draft survives a reload; typing outside a control; Arrow up recall; tooltip timing and label; 24 px placement |

Checklist items this package now covers (the U2/U3 table above still holds
for the rest):

| # | How |
|---|---|
| 7 | `.chat-btn:active` 0.97 and `:disabled` 0.64 (also the pickers) |
| 10 | Banners rendered in one fixed order in `Composer.jsx` (machine, connection, limit, unknown sends, error); the approval and question banners join between connection and limit in U5 |
| 13 | Playwright "the whole composer flow": composer empty and message shown in the first frame after Enter |
| 14 | Playwright "a refused send puts the text back"; `composer.test.js` (in front of what was typed since) |
| 15 | Playwright "after a stop lands, … ignores clicks for 500 ms" |
| 16 | not this package: uploads (S3) |
| 17 | Playwright "typing outside any control lands in the composer" |
| 18 | Playwright: focus stays in the text after clicking Stop; Scroll to end from U2. No Cancel button exists yet |
| 20 | Esc closes a tooltip; Esc layers come with dialogs (U5) |
| 21 | `shortcuts.test.js`; Playwright: the tooltip reads "Send · Enter" from the table |
| 22 | `tooltip.test.js` (600 ms, 400 ms window, switching); Playwright: hidden at 300 ms, shown by 900 ms |
| 23 | Playwright "a sent message goes 24 px from the top"; the jump button's "· 2 queued" is not done: queued messages show above the composer instead |

## Review of 59914f0 (Sol): fixes

`docs/chat/reviews/chat-ui-59914f0.md` on `chat-qa`. Evidence lives in
`docs/chat/evidence/henry2-review-59914f0/` and was produced from the code
commit named in the message to Henry.

| Finding | Fix | Proof |
|---|---|---|
| B1 fixture entry in production | `__PAPAYA_CHAT_FIXTURES__` is a build-time constant (`vite.config.js`): true only for `vite build --mode chat-test` (`npm run build:test`) and the dev server. In a production build the branch in `main.js` and the whole fixture entry are not emitted. The synthetic thread is capped at 5,000 rows. Playwright's web server now builds the test build (the same CSS, server and CSP). | `npm run check:dist` on a production build: "ok: 6 files, no chat test code" (it looks for the query name, the window globals, the mock's controls and the fixture names and files). `tests/chat/prodbuild.spec.js`, run against a production build served separately (`PAPAYA_PROD_URL`, project `production-build`): three fixture queries open the normal empty shell, no chat element, no chat globals, no fixture asset requested, and a terminal opens and runs `echo`: 1 pass |
| B2 closure and reopen | Store: `thread.closed` with `forbidden` drops the transcript at once; with `not_found` nothing is kept; both stop the loading and ignore events until a new snapshot. `behind` keeps the committed state and cursor, drops overlays, and the page resubscribes from the cursor. `gen` rises with every snapshot or closure; a history page or omitted body requested under an older `gen` is dropped. `disconnected()` runs on every socket state that is not open: all overlays go, `synced` resets, the committed cursor stays. The view says "You no longer have access to this thread." / "This thread no longer exists."; the composer is disabled. | `store.test.js`: closed during the initial load; forbidden on a populated thread (the transcript is gone from state; a stale history page is refused); a page from before a new snapshot is refused; behind; a stream restarted at rev 1 after reopen. `review.spec.js`: forbidden closure in the browser; close and reopen of the socket drops the overlay and a rev 1 stream shows |
| B3 touch targets | Under `(pointer: coarse)`, every control is at least 44 x 44 CSS px and grows instead of reaching out, so hit areas cannot overlap: toggles, links that are buttons, retry, jump, Copy and Wrap, file chips, the banner close button, composer buttons and pickers. Links inside running text keep the text's line height (WCAG 2.5.8 inline exception). | `review.spec.js` at 390 x 844 with touch and a coarse pointer, fixtures 01, 02, 06, 07 and 08, every fold opened: every enabled button and select is at least 44 x 44 and no two overlap within a scroll region; no sideways page scroll: 5 pass. Screenshots before (59914f0) and after |
| B4 evidence, #9 | Omitted body: the slot (`.chat-body-slot`) has the same minimum height in every phase, and "Loading…" is an overlay inside it. | `review.spec.js` #9: big thread, body loader delayed 2 s; the row below the opened command is at the same offset before and while "Loading…" shows (measured, equal). Evidence below |
| Should: hostile Markdown | Fixture `09-hostile-markdown.json` (Go check ok). | `review.spec.js`: no request to any host but the page's own, no `img`, `script` or `iframe`, no dialog. The links are exactly the image link, the docs link, the mailto link and one bare https address linkified from the text, which is allowed and never fetched. `javascript:` and `file:` targets stay text, and the hostile HTML inside a highlighted fence is text |
| Should: #4 and #5 lifecycle | The fade memory evicts the oldest keys past its cap (`markdown/fadeMemory.js`), never wholesale. | `fadeMemory.test.js`; `review.spec.js`: after 06 streamed, the view is re-created (`papayaChatDev.remount()`, what a navigation does); in that frame and the two after, no `.chat-row-new`, no `.chat-block-new`, no running animation in the timeline |
| Should: #23 | none needed | `review.spec.js`: "Load earlier turns" (synthetic thread with history pages) keeps the reading line within 2 px, and so does a resize from 1280 to 620 px wide |
| Should: mixed smoke | `&chat-shell=1` (test build) runs the normal start beside the chat tab. | `mixed.spec.js`: terminal through the real modal runs `echo`; keys in the terminal do not reach the composer; composer text does not reach a terminal; a reload keeps the terminal tab |

Found while recording the evidence, and fixed in 5da5524:
- File chips, Markdown links and the banner close button had the
  browser's 1 px focus ring. They now have the 2 px ring like every other
  control.
- **Scroll anchor:** after our own anchor correction, rows just above the
  view laid out at their real size, and the scroll event of that write
  re-captured the anchor from the moved layout. The next correction then
  kept the wrong line, 119 to 139 px off. It showed only when another test
  ran first in the same browser. Our own write is now recognised by its
  value, not by a "skip the next event" flag. The flag could also swallow
  the person's own scroll.
- **Reduced motion:** `style.css` shortens every transition to 0.01 ms under
  reduced motion, which still made a 0.01 ms height transition on the
  timeline's spacer. Inside the chat, reduced motion now means no
  transitions at all.

### Results on 5da5524

| What | Where | Result |
|---|---|---|
| `npm run test:unit` | hub box, behind the lock | 174 pass |
| Go fixture check | hub box, behind the lock | ok (10 fixtures) |
| Production build + `npm run check:dist` | hub box | "ok: 6 files, no chat test code" |
| Playwright, production-build project | test workstation, production build on :8098 | 1 pass |
| Playwright, evidence spec | test workstation, test build | 6 pass; files in `docs/chat/evidence/henry2-review-59914f0/` |
| Playwright, whole suite `tests/` | test workstation, test build | 179 pass, 0 fail |
| Chat specs twice in a row (`--repeat-each 2`) | test workstation | 88 pass |

### Recorded results (`results.json`)

| Check | Viewport | Input | Motion | Result |
|---|---|---|---|---|
| Screenshots | 1280 x 800 | mouse | no-preference | 01, 02 folded and unfolded, 06, 07, 09 |
| Screenshots before / after | 390 x 844 | touch (coarse) | no-preference | `before-touch-*` (59914f0) and `touch-*` (this revision) for 06 and 02 unfolded |
| 200% zoom | 640 x 400 CSS px at device scale 2 | none | no-preference | no sideways page scroll (06, 08); composer fully in view (08); the table stays inside the column; 06's code is narrow enough not to need its own scroll |
| Keyboard and focus | 1280 x 800 | keyboard only (Tab, Enter, Space) | no-preference | Tab reaches the fold, the file chip, the checkpoint toggle, the composer, both pickers, then wraps; every one shows a 2 px ring except the text area, whose focus is shown by the composer's border (`:focus-within`); Enter opens the fold, Space closes it |
| Reduced motion | 1280 x 800 | none | reduce, and no-preference as control | while 06 streams, running animations inside the chat sampled 25 times over 3 s: all 0 with reduce; 1 to 5 without |
| Motion recording | 1280 x 800 | none | no-preference | `motion-06-stream.webm`: 06 streaming at its recorded pace |

Seen in the touch screenshots, not this package: the terminal keypad still
shows under a chat tab on a phone (its keys do nothing there now). Hiding
it belongs with the mobile pass (S8) or U4's routing.

### U5: approval, plan and question cards

| File (under `web/src/chat/`) | What it is |
|---|---|
| `requests/respond.js` | Sends `request.respond` and keeps each request's outcome. `forbidden` reads "Approve from your phone or another enrolled device." ("Answer…" for a question; 12 T1). `already_answered` names who did. `unknown` says the answer may not have arrived, and answering again with the same answer reuses the `clientId`, so the receipt applies it once. A press while one is being sent does nothing. |
| `requests/question.js` | One question at a time: picks by index, multi-select toggles and joins with ", " (02 2.2), a typed answer replaces the picks, and the answers map is complete or null. |
| `requests/ui.js` | One per socket, shared by the card, the banner and the composer. A single-choice pick moves on after 250 ms. State is dropped once the request leaves pending. |
| `requests/RequestCard.jsx` | The card in the timeline and the banner above the composer, both answerable. Approval: Allow, "Always allow this session" (only when offered), Deny. Plan: "Approve and build", "Keep planning" (the composer's text as feedback), Copy. Question: numbered options, Back, Next or "Send answers". How each ended: cancelled ("the agent withdrew it"), expired, undeliverable ("Your answer did not reach the agent. It will ask again."), or the decision with its feedback. |
| `composer/Composer.jsx` | The banner takes its place in the fixed order (machine, connection, the waiting request, limit, unknown sends, error) with `role="alert"`. With a request waiting, the text answers it: it declines an approval or plan with the text as feedback, or answers the current question. The button says Decline, Keep planning or Answer, and a refused decline gives the words back. Keys, only with an empty composer (or focus on nothing that takes keys), never on a focused button: Enter allows or approves (or confirms a question), Esc denies and a held Esc does not repeat, 1 to 9 pick. With text in the composer, digits are text. |
| `shortcuts.js` | Allow (Enter) and Deny (Esc) are in the table, so tooltips read them from it. |
| `drafts.js` | `take()` hands the composer's text over as feedback and clears it. |
| `main.js`, `chat.css` | The terminal keypad is hidden while a chat tab is in front (Henry: a control that does nothing fails the checklist's spirit). |

Fixture `10-requests.json` (Go check ok): an approval declined by typing; one
withdrawn by the agent; one allowed for the session; a two-part question
(key 2, then typed); a plan approved with Enter; an answer that never reached
the agent.

`requests.spec.js` covers:
- the whole of 10 with zero mismatches;
- forbidden (the device rule on both card and banner, still answerable);
- already answered, by whom;
- a lost answer the hub applied (the store resolves it, one command);
- a lost answer it did not apply (the card says so; answering again reuses
  the id; zero mismatches);
- Esc without feedback, a held Esc sending nothing, digits as text;
- 44 px request controls at 390 x 844 touch.

`review.spec.js` covers the keypad: hidden under a chat tab, shown under a
terminal.

### U6: sidebar

| File (under `web/src/chat/`) | What it is |
|---|---|
| `sidebar/model.js` | Rows from the shell. Agents (named threads) come first, in pinned order then by name. Tasks follow, grouped by machine in the machines' order, newest activity first, with settled ones behind "Show settled (n)". One status per row, highest first: needs approval, needs an answer, failed, usage limit (with its reset time), working, new result, idle. Working rows and idle rows already read recede; a row that needs the person never does, and says so in words. Threads on an offline machine are marked. |
| `sidebar/unread.js` | Unread = an idle thread whose `lastSeq` is beyond what this browser saw (localStorage, memory if blocked). The first shell ever is adopted as read. A thread is seen only while it is shown and the window is visible and focused. Found in the browser and fixed: marking the shown thread before the first shell was adopted made every other row unread. |
| `sidebar/Sidebar.jsx` | Rows are buttons. Pressing one subscribes its thread before the click lands (04 4.12). Labels are visible for rows that need the person or carry news; otherwise they are for screen readers. The working dot is stepped and visible-only. |
| `sidebar/NewThread.jsx` | Stub: machines from the shell with installed agents, or offline and when last seen. Esc or Close goes back and focus returns to New (checklist 19 and 20). |
| `ChatShell.jsx` | Sidebar beside one thread. Under 640 px of window width it is one column: the sidebar is home and a thread pushes over it, with "‹ Chats" back. Switching threads re-creates the thread view (a committed navigation). A press's hold is handed to the opened thread, so it is subscribed once. |
| `index.js` | Threads are held by count. The last 8 left behind keep their state for an instant way back, resuming from their cursor; older ones are dropped. The shell is subscribed once per socket. |

Fixture `11-sidebar.json` (Go check ok): agents and tasks in every status, an
offline machine, a settled task, two threads with content, then Echo
finishing unseen and the queue task resuming.

`sidebar.spec.js` covers:
- the order, the labels in words, show and hide settled;
- 70% for working and read rows, 1 for those that need the person, and the
  shown thread is never receded;
- unread appears, clears on opening, and stays cleared after a reload;
- a press subscribes before the click, the click's frame and the two after
  animate nothing, and the thread is subscribed once;
- the new-thread screen, Esc, and focus back on New;
- phone: back and forth, rows 44 px, no sideways scroll.

Seen while testing, not chat code: for about 1.2 s after a page load, the
theme's reveal (a view transition, `glass.css`) takes every click, terminals
included. The test waits until the row is under the pointer.

Not in the contract yet: when a thread's run started (the sidebar says
"Working" without a time), and settle or pin commands (no row actions yet,
so no Undo).

### U7: connection

| File | What it is |
|---|---|
| `chat/connection.js` | The chat socket's half of one reconnect policy shared with the terminals. The same backoff (500 ms doubling to 10 s, reset by an open or a wake), and the same `reachability.check()` (`/healthz`, with its deadline) before every reopen. While unreachable nothing reopens, and reachability's own poll brings it back at once. `wake()` reconnects a closed socket at once and pings an open one, replacing it if no pong comes within 3 s. |
| `chat/tab.js`, `main.js` | The page's wake path (visible, online, focus, pageshow) already calls every tab's `wake()`; a chat tab now answers it. Resync's `reconnectNow()` reaches chat tabs too. |
| `ChatThread.jsx`, `Timeline.jsx`, `chat.css` | Stale marking: while not open the section has `data-stale`, the header says "· not live" and its dot stops. A zero-height transient line, after 400 ms, says "Reconnecting…", "Papaya is not reachable. Showing what arrived before." or "Catching up…" (open again, not yet synced). The transcript stays on screen. |
| `mockSocket.js` | `hubDrop()` (the hub closes the socket), `mutePings(n)`, and a resubscribe after playback began is answered `thread.synced` at the cursor, as the hub does for an empty replay. |

Resume by sequence was already in socket.js (each subscribe carries the
committed cursor) and store.js (overlays dropped, `synced` reset on any
non-open state).

`connection.test.js` covers the backoff numbers, probe before every reopen,
nothing while unreachable then at once, ping and replace, and nothing after
dispose. `connection.spec.js` covers:
- a drop: marked not live, the `/healthz` probe, resubscribe with
  `afterSeq` 11, the mark cleared, the transcript kept;
- `/healthz` failing: the unreachable words and no resubscribe, then back
  when it answers;
- a dead socket found by the page's own wake;
- an overlay discarded and a rev 1 restart shown;
- terminal and chat through the same wake path.

## Review of df28b53 (Sol): fixes

`docs/chat/reviews/chat-ui-df28b53.md` on `chat-qa`.

| Finding | Fix | Proof |
|---|---|---|
| B1 unknown Send bypasses reconciliation | `outbox.js`: an unknown attempt is never sent again from the page. It is reconciled instead: by a late ack (the socket hands every ack to listeners), or with `command.status` (new in the contract) when the socket reports that capability. A stored ok settles it. A stored refusal means not applied: the text comes back with the reason. "No receipt" (never arrived, or expired) leaves it uncertain for good, said in words ("Papaya has no record of it any more. It may have been sent: check the thread before sending it again."). Without the capability (today's hub) the row stays "May not have been sent." The only action is "Keep as draft copy": a copy goes to the composer and the attempt stays visible. Unsettled attempts (sending, unknown, uncertain) and their client ids are kept in localStorage and come back after a reload as unknown, then are asked about. `socket.js`: `capabilities` (none in production until the hub reports them), `can(name)`, `status(clientId)`. | `composer.test.js`: never resent without the capability; a late ack; status applied, refused, and no receipt; status with no answer is asked again on the next open; survives a reload with its id and is asked about. `review-df28b53.spec.js` without the capability: stays uncertain, no Send again, Edit or Retry, keeping a copy leaves the attempt, a late ack settles it, it survives a reload with its client id in storage. With it: applied (one `command.status`, one send), confirmed not delivered (text back with the reason), no receipt (uncertain), expired after a reload (uncertain) |
| B2 closed thread still actionable | `thread.closed` with forbidden or not_found drops the thread's attempts (`outbox.dropThread`), and a late ack for one is ignored. The closed view renders no pending rows and no may-not-have-been-sent banner. Pickers, Stop, Send and the text are disabled, `change()` and `requestStop()` refuse, and the request keys and shortcuts do nothing. `outbox.send` refuses a closed thread. | `review-df28b53.spec.js`: with an unknown send, a focused picker and a draft, closure removes the pending row and banner and disables every control. Then Enter, Ctrl+., Ctrl+Shift+M, 1, Esc, a scripted picker change and a late ack produce zero commands from the view. `composer.test.js`: the same for the outbox |
| B3 composer promises | U5 (63825b9) wired typed replies to `request.respond`, so the copy now says what happens. The button reads Decline, Keep planning or Answer, and the placeholder matches. Plan mode is offered only when the socket reports `plan-mode` (or the thread is already in it). | `review-df28b53.spec.js`: with an approval waiting, typing and Enter sends `request.respond` and no `message.send`; plan absent without the capability, present with it. `requests.spec.js` covers every waiting state against the commands emitted |
| Should: zoom | Two runs, described for what they are. (a) 640 x 400 CSS px at device scale 2. Chrome's own 200% page zoom shows a page exactly these two values: the window width divided by the zoom as its CSS viewport, and the device pixel ratio multiplied by it. So this is the faithful reproduction we can drive (Playwright cannot press the browser's zoom control). Result: no sideways scroll, the composer in view, the table inside the column. (b) CSS `zoom: 2` on the root at 1280 x 800, tried as a second view. It is NOT equivalent: it also doubles `vh` units, so the app becomes 1600 px tall in an 800 px window and the composer falls below it (`composerInView: false`). It was kept in `results.json` as a recorded negative, not as evidence. A manual 200% check in a real browser by the owner or Sol would close this for good. | `evidence.spec.js`, `docs/chat/evidence/henry2-review-df28b53/results.json` |
| Should: #23 count | The jump control reads "Scroll to end · 1 queued" when messages are queued. | `review-df28b53.spec.js` |
| Should: screen readers | `helpers/announce.js` (14.11): two polite regions used in turn, spoken once focus has been still for 250 ms, a newer message of the same kind replacing a waiting one, cleared after 7 s. It announces Sending, Queued, Sent and "The message may not have been sent"; Working, Stopping, Stopped, Finished, Failed and "Usage limit reached"; Reconnecting, "Papaya is not reachable" and "Connected again". What needs the person stays `role="alert"` where it is drawn. | `announce.test.js`; `review-df28b53.spec.js` records every text written to the regions: Sending or Sent, Queued, Stopping, Reconnecting, Connected again |

## The hub's hello (origin/chat 17f6fc9)

- `socket.js`: on every connection every capability is false until the
  `hello` frame arrives. A later hello replaces them; a close clears them.
  `can(name)` takes the contract's names (`commandStatus`, `planMode`,
  `steer`, `queueEdit`, `attachments`, `approveHere`). `models()` returns
  string aliases only. `watchCapabilities(fn)`.
- Plan mode is offered only with `planMode`. The model picker lists the
  hello's models, with Default and the thread's current model. Steer, queue
  editing and attachments have no controls yet, so there is nothing to show.
- Without `approveHere`, approval and plan buttons are disabled and say
  "Approve from your phone or another enrolled device", on the card and the
  banner. Enter and Esc do nothing for them. Typing is an ordinary message:
  no decline placeholder, and the button says Send or Queue. Questions stay
  answerable (not authority-bearing).
- Uncertain sends:
  - Send again (a new message with a new id, its tooltip warning that it may
    have arrived) and Edit (text back, attempt dropped) appear only with
    `commandStatus`, and only after `command.status` answered "no receipt".
  - A stored ack settles the attempt without asking the person.
  - Without `commandStatus`, only "Keep as draft copy".
  - A refusal by the hub itself is an ordinary refused ack, kept as is; no
    status is asked.
- "Confirm it is you": `connection.refresh()` (and `ChatTab.refreshSession()`)
  closes and reopens at once, so the new connection's hello carries
  `approveHere`. Nothing in the page calls it yet: the enrolment step it
  belongs to does not exist in the web app.
- The mock sends a hello on every connection: the pilot's by default
  (`commandStatus` and `approveHere` true, `models` opus, sonnet, haiku).
  `&chat-caps=none` sends none, and `&chat-caps=a,b` grants only those.
  `setHello(caps, {now})` changes it on this connection or the next.
- Tests:
  - `mockSocket.test.js`: false before the hello, cleared on close, the next
    connection's own hello, non-string models dropped.
  - `composer.test.js`: Send again and Edit only after "no receipt", nothing
    without the capability.
  - `hello.spec.js`: no hello, everything off; the pilot hello; approval
    without `approveHere`; a new hello enabling approval; refresh reading the
    next connection's hello.
  - `review-df28b53.spec.js` updated: no receipt, then Edit, and Send again
    with a new id.

## Review of bd56c46 (Sol): fixes (contract origin/chat f8b458b)

| Finding | Fix | Proof |
|---|---|---|
| B1 a lookup error became a claimed refusal | `command.status` is answered by its own frame (`state` found, none or error). `socket.js` routes it to the waiting lookup, and an ack is now only ever the command's own outcome. `outbox.js`: found settles with the embedded ack. None means uncertain, and only then Send again and Edit. Error means nothing is known: the attempt stays "May not have been sent." and is asked again after 5 s and on every reconnect. A real ack wins in either order: a lookup answer is applied only while the attempt is still being checked, and a real ack settles an unknown, checking or uncertain attempt. | `composer.test.js`: an error lookup, then a real ack, ends sent and nothing is restored; a real ack before and after a stale "none". `review-bd56c46.spec.js`: `failLookups(1)` then a late ack, with no "Not sent" and no text restored; an expired receipt ("none"), then a real ack settles it |
| B2 delayed question answer after closure | `requests/ui.js`: every answer passes one boundary, `live()`, which reads the store at send time: the thread is still open and the request still pending. `dropThread()` on `thread.closed` (forbidden, not found) clears the thread's pick timers, question states and answer states. | `requests.test.js`: a final pick, closure, the timer fires: zero sent; nothing is answered for a resolved request. `review-bd56c46.spec.js`: question 2's final pick and the closure in the same task, then 800 ms: zero `request.respond` |
| B3 no way to enable approvals | `hello.capabilities.approval`. "here": approve. "confirm": a "Confirm it is you" action on the card, the banner and the thread header (`requests/ApprovalGate.jsx`). It POSTs `/api/chat/session` (same origin, no body), then `connection.refresh()` reconnects and the new hello decides; a refusal leaves the action disabled with the hub's reason (`requests/session.js`). "other_device": "Approve from your phone or another enrolled device". "paused": "Approvals are paused until an admin verifies a machine". Neither has an action. Typing declines, and Enter or Esc decide, only with "here". | `requests.test.js` (mint, refresh, back to idle on the new hello; refusal kept, no second request). `review-bd56c46.spec.js`: no cookies, then the action on the card and in the header, the mint (POST, no body), a resubscribe, approving enabled, one approval declined by a reply exactly as the fixture expects; a refused mint leaves both actions disabled with the reason and no reconnect; the other-device and paused words with no action. The route is answered by the test, because `/api/chat/session` is not in the hub yet. |
| Should: unknown request answer | `respond.js` keeps the earlier answer. A late ack settles it, and only the same answer can go again (same id). Conflicting decisions are disabled, question options are locked, and the card says "You answered “Allowed”." | `review-bd56c46.spec.js` |
| Should: 200% zoom | **Still open.** The 640 x 400 at device scale 2 run covers layout at those values. The browser's own zoom interaction is not verified: it needs a manual check in a real browser, recorded here when done. | (open) |

## chat-ui-2: Sol's should-fix items after 655f69e

- **Same-answer-only retries, in the responder itself** (`requests/respond.js`). While an answer's outcome is unknown, only that exact command (decision, feedback or answers) may go again, with the same client id. Anything else is refused at the send boundary, whatever the view allows; a typed decline gets its words back. A definite refusal of the earlier answer ends the wait. Tests: `requests.test.js` (changed feedback, changed decision and answers refused; the same answer with the same id; a new id after a definite refusal); `followup-ui2.spec.js` (a typed decline with different words is not sent and the words stay; the same words go with the same id and the fixture continues, zero mismatches).
- **Confirm it is you after a temporary failure** (`requests/session.js`, `ApprovalGate.jsx`). No answer, a 5xx, 408 or 429 gives "Try again" with the reason. Any other 4xx is the hub's refusal and stays disabled. Approving stays off until a hello says "here". Tests: `requests.test.js` (network, then 503, then success); `followup-ui2.spec.js` (the same through the page: Try again twice, Deny disabled throughout, then enabled).
- **200% browser zoom: closed** with the browser's own zoom (see below).
- **The merged result, origin/chat 5505a1b**, verified from a clean worktree: 212 unit, Go fixture check ok, whole Playwright suite 223/223 on the test workstation, production build `check:dist` ok, production-build spec 1/1.

## Enrolment: Settings > Devices (contract origin/chat 002ce6c)

| File (under `web/src/chat/devices/`) | What it is |
|---|---|
| `api.js` | The hub's device routes (`GET /api/chat/devices`, `PUT`/`DELETE /api/chat/devices/{nodeId}`, `POST /api/chat/session`). A refusal's `code` is put in words: bad_code, needs_session, worker, not_self, paused, not_enrolled, forbidden; anything else keeps the hub's words. No answer, 5xx, 408 and 429 are temporary. Code shape: exactly 43 base64url characters, checked before sending; spaces and line breaks from a paste are dropped. A default label comes from the browser ("Safari on Mac"). A rename sends `{label}` only. |
| `DevicesPanel.jsx` | This device's standing: enrolled (label), a machine that runs agents (never approves, no form), or not enrolled (the form). The form takes a label and the code from `papaya chat-enrol-code` on the Papaya host, says what is wrong with a code before sending, and shows refusals in place. After enrolling: "Enrolled as X. Next: Confirm it is you." (enrolling does not sign in). Confirm it is you mints a session, then every chat connection on the page reconnects to read its new hello (`papaya:chat-session`); a temporary failure offers Try again. The list shows label, who enrolled it and when, and "this device", with Rename (the hub's refusal in the row) and Remove (asked first). "Approvals need Papaya over HTTPS" when the page is not on HTTPS. |
| `index.js`, `devices.css` | Opened over the page, Esc or a click outside closes, focus returns to the opener. 44 px controls on touch. Loaded only when opened. |
| `main.js`, `index.html` | A Devices menu item for the admin, shown when `/api/capabilities` says `chat: true` and the hub answers the device list. Asking a hub without chat logged a 404 in the console, and the whole suite caught it. **Needs the hub to add `chat` to its capabilities**; until then the item stays hidden. A `papaya:open-devices` event opens the panel from a card. |
| `requests/ApprovalGate.jsx`, `ChatThread.jsx` | `approval: "enrol"` shows "Enrol this device" on the card, the banner and the header. |
| `composer/Composer.jsx` | Found by the browser test and fixed: Esc that closed the panel also reached the approval keys and denied the waiting approval. Request keys now do nothing while any dialog is open. |

Tests:
- `devices.test.js`: code shape and cleaning, every refusal's words, labels, HTTPS, the routes and bodies, temporary vs refused.
- `devices.spec.js`, against a stateful stand-in for the hub's routes:
  - enrolling from Settings: a wrong-length code never sent, a pasted code with a line break accepted, the PUT body, no session minted by enrolling, Confirm it is you announced to the chat;
  - `not_self` in words, and a worker device without a form;
  - `bad_code` in words, a rename refused with `needs_session` in the row, remove asked first, then DELETE;
  - from the approval card through enrolling, the new hello (enrol to confirm), Confirm it is you, the reconnect, the hello "here", and one approval exactly as the fixture expects;
  - 44 px controls at 390 x 844 touch.

## 200% browser zoom (closed)

Playwright cannot press the browser's zoom control, and the test workstation
has no virtual display. Typing into its live desktop session was ruled out.
But Chrome exposes its own page zoom to extensions: `chrome.tabs.setZoom(tab,
2)` is the same zoom as Ctrl and +. `tests/chat/zoom.spec.js` loads a
four-line unpacked extension (`tests/chat/zoom-extension/`) in a persistent
Chromium context and sets 200% on 06, 08, 10 and 11 in a 1280 x 800 window.
Chrome reports zoom 2, and the page sees a 640 x 400 CSS viewport at device
pixel ratio 2, the values the earlier emulation used. For every view: no
sideways scroll, the composer and its button in view. The chat window is
under 640 px, so it takes its one-column layout (thread first, "‹ Chats" back).
Results and screenshots: `docs/chat/evidence/henry2-browser-zoom/`.

Observed, not changed: with a request waiting, the banner and the card are
both on screen at this size, leaving the timeline about 110 px. Hiding the
banner while its card is in view would give that space back; a design call
for the owner.

## Review of chat-ui-2 7c799eb (Sol): Devices panel fixes, against the real B7 routes (origin/chat ed9b8bf)

| Finding | Fix | Proof |
|---|---|---|
| B1 Settings claimed approvals before a socket did | Confirm it is you no longer reports success on the session POST. The chat (`index.js`) answers the panel's `papaya:chat-session` event during dispatch: how many connections there are, then the NEW connection's hello. The panel shows "Confirming…" until that hello arrives. "here" says approving is on; "confirm" says the browser may have refused the cookie (Try again); "paused", "other_device" and "enrol" each say so. No chat open on the page means "Confirmation requested. It is checked when a chat is open". No hello within 10 s means Try again. | `devices.spec.js`: a successful POST followed by a hello saying paused shows the paused words, never "approving is on", and the cards stay disabled. From the card, a hello of "here" confirms. |
| B1 plain HTTP | `needsHttps` is now `!window.isSecureContext`, exactly when a browser keeps a Secure cookie (localhost counts as secure). Off a secure context, the one-time code is never sent: the form is still shown but the button is disabled and the submit refuses. Confirm it is you is disabled in Settings and refused on the card (`session.js`) with "Approvals need Papaya over HTTPS … Open Papaya at its https:// address (turn on HTTPS certificates for the tailnet in Tailscale…)". | `devices-http.spec.js` (plain HTTP on a tailnet name mapped to the test server, `isSecureContext` false): neither a PUT nor a session request is sent, from the card or Settings; `requests.test.js` (nothing fetched). |
| B2 modal boundary | While the panel is open, every element outside it (each ancestor's siblings up to body) is `inert`, restored on close. The panel moves focus itself on Tab and Shift+Tab, wrapping at both ends. The chat's request keys AND its shortcuts (Ctrl+. Stop, Ctrl+Shift+M) do nothing while any dialog is open. The test found Ctrl+. still sending `run.interrupt` underneath. Focus returns to the opener, or to the composer if the opener is gone. The enrol button no longer disables for a wrong-shaped code (a focused button that disables drops focus to the body); pressing it says what is wrong, sends nothing and focuses the field. | `devices.spec.js`: with an approval waiting underneath, 12 Tabs and 12 Shift+Tabs stay in the panel, the chat is inert, and Enter, 1 and Ctrl+. send zero chat commands; Esc closes and focus is back on the card's button. |

Checked against the real handlers (`chat_caller.go`, `chat_codes.go`, `chat.go`, `transcribe.go`):
- Routes, the `{label, proof}` body (unknown fields refused), the `{devices, self{nodeId, enrolled, worker}}` list, the seven codes, `chat` in `/api/capabilities`: all match.
- `POST /api/chat/session` answers 200 `{expiresAt}`, not 204. The page handled both; the stand-in now answers like the hub.
- "paused" comes back as 409: the page treats it as the hub's answer (no Try again), which is right.
- The session cap: decided with Henry as its own code, `too_many_sessions` (still 429). The page says "End a session on another device first", in Settings and on the card, and offers no Try again. Any other 429 keeps "Try again". Tests: `devices.test.js`, `requests.test.js`, `devices.spec.js` (Settings at the cap: the words, no Try again, button disabled).
- With chat off, the routes answer 503 from `chatOn`, without `{code}`. The page shows the hub's words with Try again.

## chat-ui-3: Stop and Force stop against the forced-stop contract (B8, origin/chat cb59f96)

The contract: the Ack of a forced `run.interrupt` means only "accepted for that process". The outcome arrives as thread events: the stop's item completes when the process exits, or fails with a notice saying that process already ended. With no exit within 15 s, a warning notice arrives and the item stays running. A later Force stop is refused (conflict) with the same words.

| Found | Change | Proof |
|---|---|---|
| The stop's row went by `payload.done` only. The hub writes a Stop's item completed without `done`, and a forced item that fails keeps `done` unset, so both would have shown "Stopping…" for good. | `interruptText` (`rowText.js`) reads the item's status. Running: "Stopping…" or "Force stopping…". Completed: "You stopped", "Stopped by …" or "Force stopped". Failed and forced: "Force stop not needed: the process had already ended". An item without a status (an older log) still goes by `done`. | `rowText.test.js` |
| `by` is a login, so the owner's own stop read "Stopped by <login>". | Compared with the thread's owner: "You stopped". | `rowText.test.js` |
| After "already ended" the hub puts the thread back to running, but the composer stayed in its stopping stage. | Leaving `stopping` for another active status ends the stage, with the 500 ms guard; Stop is offered again. | `force-stop.spec.js`, run 2 |
| A Force stop refused after the 15 s notice left a disabled "Stopping…" without its timer. | The stage stays, with its timer, and offers nothing more until the process ends. The hub's words are shown. | `force-stop.spec.js`, run 3 |

Sol's review of a5d0fdf (blocking, fixed): a plain Stop's item is completed when the stop is asked for, so its row now says "Stop requested" ("Stop requested by …"), never "Stopped". The run's own end says it stopped ("You stopped after …"). `force-stop.spec.js` checks the row after the completed plain item and before the exit or Force stop: "Stop requested", the run's work still live and unfolded, and no row saying stopped.

New fixture `12-force-stop.json` (generated in the hub's shapes and item ids) holds three runs: accepted, then the exit; accepted, then "that process already ended"; accepted, then the unconfirmed notice at 15 s and the exit at 25 s. `force-stop.spec.js` walks all three with Playwright's clock, and `replay.test.js` checks the final state.

## chat-ui-4: not sent (a queued message or an answer whose session ended first)

From the hub's wiring revision: a queued message whose sender's session ends (or device is removed, rights change, hub restarts) before it starts has its run end `cancelled`, with a notice. An approval answer in the same spot ends its request `undeliverable`, with a notice.

| Found | Change | Proof |
|---|---|---|
| A queued run is hidden from the timeline only while `queued`. Cancelled, its message came back into the timeline still labelled "Queued", with no way to send it again. | A user message whose run is cancelled says "Not sent." and offers **Edit and send again**, which puts its text in the composer in front of what was typed and focuses it. The queue strip drops it, as before. | `not-sent.spec.js` |
| An undeliverable answer said "Your answer did not reach the agent. It will ask again.", which is a promise the withdrawn case does not keep, and it hid what was answered. | "Your answer “Denied” · “the words” was not sent. If the agent still needs it, it asks again." With words, **Put the words back in the composer**. The hub's notice sits beside it. | `not-sent.spec.js`, `requests.spec.js` |

New fixture `13-not-sent.json`: a run, a queued message, an approval declined with words, then the session ends. The answer is undeliverable and the queued run cancelled, each with its notice, and the first run ends. `replay.test.js` checks the final state.

A queued message that the person removes from the queue also ends `cancelled`, so it would show the same "Not sent / Edit and send again". The page has no Remove yet. If one comes, the hub could mark a removed run so the page can hide it.

## Next

Sol's review of U1 to U4 (df28b53), then U5 to U7.
