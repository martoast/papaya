# 4. Chat interface

How the chat looks and behaves, how text, images and files travel in both
directions, and how one token gets from the agent to the screen. Each section
says what T3 Code does (with the numbers it uses) and what Papaya does.

## 4.1 Layout

```
┌──────────────┬───────────────────────────────────────────┬──────────────────┐
│ Sidebar      │ Thread header: name · machine · branch ·  │ Right panel      │
│              │ model · mode · context · limits           │ (opens on demand)│
│ AGENTS       ├───────────────────────────────────────────┤                  │
│ ● Henry  hub │                                           │ Diff             │
│ ◐ Atlas  om  │ Timeline                                  │ Terminal         │
│ ○ Echo   mac │                                           │ File preview     │
│              │                                           │ Command output   │
│ TASKS        │                                           │                  │
│ hub          │                                           │                  │
│  fix deploy  ├───────────────────────────────────────────┤                  │
│ the test workstation     │ Banners (approval, limit, queue)          │                  │
│  …           │ Composer                                  │                  │
│ + New        │                                           │                  │
└──────────────┴───────────────────────────────────────────┴──────────────────┘
```

**Sidebar.** T3 lists threads in sections Pinned, Active, Snoozed and Settled,
with the machine as a small badge. Papaya's order is different because of how
it is used:

- **Agents** first: named, pinned threads (Henry, Atlas, Echo), each with its
  machine. These are the tabs of today.
- **Tasks** below, grouped by machine, newest activity first. Settled tasks
  are hidden behind a "show settled" row.
- One status icon per row, highest priority first: needs approval, needs an
  answer, failed, limited (with reset time), working (with elapsed time),
  unread result, idle. Offline machines grey their rows.
- Each row shows the last visible line of the conversation, as a chat list
  does.

**Grid.** Papaya's split grid stays. A cell holds a terminal tab or a chat
thread. Two agents side by side is the normal desktop view.

**Right panel.** One panel per thread with tabs: diff, terminal (the existing
terminal component, opened in the thread's folder), file preview, command
output. Closed by default.

**Phone.** The sidebar is the home screen; a thread pushes over it; the right
panel becomes a full-screen sheet. Queued messages show above the composer.
The existing touch keypad stays for the terminal panel only.

## 4.2 The timeline

Items come from the hub as described in [Data model 3.3](03-data-model.md).
The browser turns them into rows.

### Rows

| Row | Built from | Looks like |
|---|---|---|
| User message | `user_message` | Right-aligned bubble; Markdown; attachments grid; folds past about 11 rem with "show more" |
| Agent message | `user_message` with a sender, or `agent_message` | One folded line "Henry → Atlas: first words…", opens to the text and a link to the sender |
| Assistant text | `assistant_message` | Full-width Markdown, no bubble |
| Work row | `command`, `file_change`, `file_read`, `search`, `web`, `tool` | One line: icon, verb, target, duration, result mark. Opens to the detail |
| Work group | consecutive finished work rows | "Ran 3 commands, edited 2 files", opens to its rows |
| Live work | the newest running work row | Same line with a spinner and elapsed time |
| Thinking | `reasoning` | One line with the first words; "Thinking…" while empty; opens to the text |
| Todo list | `todo_list` | Checklist, always open while the run is active |
| Plan | `plan` | A card with the plan in Markdown and "Approve plan" / "Keep planning" |
| Approval | `approval` | A card in the timeline and the same request in the banner above the composer |
| Question | `question` | Card with options; answered questions stay as one line with the answer |
| Subagent | `subagent` | A nested block with its own folded work rows |
| Notice, error | `notice`, `error` | Coloured line; errors with retry show "retrying in 8 s (2 of 5)" |
| Compaction | `compaction` | A divider: "Context compacted · 182k → 24k tokens" |
| Checkpoint | `checkpoint` | "4 files changed +120 −31", opens the diff panel |
| Working | (no item) | "Working for 42 s" under the last row while a run is active and nothing else is live |
| Turn fold | a finished run | See below |

### Folding

T3's rule, kept: when a turn finishes, everything between the user message and
the final answer folds under one line, **"Worked for 3 m 12 s"** (or "You
stopped after 40 s"). What never folds: the final assistant message, errors,
pending approvals and questions, todo lists, notices. A steer splits a turn
into separately foldable parts.

A setting chooses how much work detail shows while a turn runs: all, only
failures, or none. Approvals, questions and errors always show.

### History

- The first snapshot of a thread holds the last 10 user turns (at most about
  75 rows or 1 MB). Older turns load with a "Load earlier turns" button, in
  pages, not on scroll.
- Large bodies are not in the snapshot. A finished command's output, a
  thinking block and a large tool result arrive as a stub (`bodyOmitted:
  true`) and load when the row is opened (`GET /api/items/<id>`).

### Scrolling

A two-state machine, as in T3: **following** (pinned to the bottom while text
streams) and **released** (the person scrolled up; a "jump to latest" button
appears). Sending a message places that message near the top of the view and
returns to following.

## 4.3 From agent to screen

One assistant text token, hop by hop. T3's numbers are in brackets; Papaya
uses the same unless said.

1. **Agent.** Claude writes a `stream_event` line with a `text_delta`.
2. **Runner.** Appends the line to the log with a sequence number and sends
   it to the attached hub.
3. **Adapter.** Appends the delta to the full text of item
   `claude:<message id>:text:<n>` in memory. A timer per item fires every
   **50 ms** and emits the item with its whole text so far, `streaming: true`.
4. **Paragraph filter.** Holds text back to a safe Markdown boundary, so the
   browser never receives half a table or an unclosed code fence. Rules from
   T3's `assistantStreaming.ts`:
   - release only whole lines;
   - nothing from inside an open code fence until it closes, except that a
     long fence is released line by line as code;
   - hold a heading or a bold title until content follows it;
   - at most one release every **400 ms**;
   - if nothing was released for **800 ms**, flush everything held.
   This is on by default. Off means token-by-token delivery.
5. **Store.** The item row is written at most every 250 ms while streaming and
   once at the end (see [Data model 3.6](03-data-model.md)).
6. **Fan-out.** Per browser subscriber, a **50 ms** window keeps only the
   newest version of each streaming item. Anything that is not a streaming
   update flushes the window first, so order is preserved.
7. **Socket.** One JSON text frame,
   `{"type":"thread.stream","threadId":…,"itemId":…,"itemType":"assistant_message","rev":7,"text":"…all text so far…"}`
   while the block is streaming, then one committed
   `{"type":"thread.event","threadId":…,"seq":N,"event":{"kind":"item","payload":{…the finished item…}}}`,
   with per-message compression on, as the terminal socket has today.
8. **Browser store.** Drops frames with `seq` at or below the last seen.
   Replaces the item in an immutable list; other items keep their identity.
9. **Rows.** Rows are recomputed from the items; a row whose inputs did not
   change keeps its previous object, so its component does not re-render.
10. **Markdown.** Only the last block of the message is parsed again (4.4).

Per-subscriber budget: 1,000 frames or 8 MB waiting. Past that the hub drops
the subscriber, and the browser reconnects with its last sequence: a replay if
at most 128 events and 1 MB are missing, otherwise a new snapshot. There is no
acknowledgement protocol; this is simpler and is how T3 does it.

A hidden browser tab keeps receiving. It does not render until shown.

### A command, hop by hop

1. The `assistant` line arrives with a complete `tool_use` block for `Bash`.
   Tool input is not shown while it streams (T3 does not either): the row
   appears when the input is complete, as "Running `npm test`".
2. If permission is needed, a `can_use_tool` request arrives and the row waits
   (4.7).
3. **Live output** does not come through the JSON stream. T3 reads it by
   tailing the file Claude Code writes for a running command, every 250 ms, up
   to 256 KB per read, and sends it on a separate channel that is never
   stored. Subscribers get frames at most every **100 ms**; the server keeps a
   tail of 64k characters; a subscriber that falls more than 16k characters
   behind gets the whole tail again. Only an **open** row subscribes.
   Papaya: the same design, with the tailing done by the runner on the hub's
   request (`{"k":"tail","path":…}`), since the file is on the machine. Where
   that file is and how to find it from the stream is **unverified** and is a
   Phase 2 item (S6). Until then a running command shows elapsed time, and its
   output appears when it finishes.
4. The `user` line with the `tool_result` completes the row: output tail, exit
   code, duration. The stored output is capped (256 KB); the full text stays
   in the runner log.

Thinking text streams exactly like assistant text, with its own 50 ms timer,
and is shown as one line that opens.

## 4.4 Markdown

**What T3 uses:** a WebAssembly Markdown renderer (`@pierre/words`, a vendored
fork), its HTML parsed to a tree, sanitized with a GitHub-style allow list,
then rendered as components; a WebAssembly highlighter; KaTeX for math;
Mermaid diagrams rendered after the fence closes.

**What Papaya uses:** plain JavaScript libraries, because Papaya's content
security policy is `script-src 'self'` with no `eval` and should stay that
way: `markdown-it` (GFM tables, task lists, strikethrough, autolinks) and
`highlight.js` with languages loaded on demand. Math and Mermaid are later.

Rules:

- **Raw HTML from the model is never rendered.** `markdown-it` runs with
  `html: false`, so HTML in the text shows as text. The output still goes
  through a sanitizer allow list as a second layer. An agent reads untrusted
  repository content and web pages and can repeat it.
- **Links.** Only `http`, `https`, `mailto` and Papaya's own thread links are
  allowed. External links open in a new tab with `rel="noopener noreferrer"`.
- **Remote images** in Markdown are not loaded automatically: they show as a
  link with "load image". A remote image is a tracking and exfiltration
  channel when the text may come from an untrusted page. (T3 loads them.)
- **File paths.** Inline code or a link that looks like a path, optionally
  with `:line`, `:line:col`, `:line-line` or `#L10-L20`, becomes a chip that
  opens the file preview at that line. The check that the file exists runs on
  click, not on render.

### Streaming without re-parsing everything

`splitMarkdownBlocks`, as in T3: cut the text at blank lines where no block is
open (not inside a fence, not inside a list or its indented continuation).
Each block is its own memoized component keyed by index. While the message
streams, only the last block's text changes, so only it is parsed again.

The splitter gives up and renders the text as one piece when it contains
syntax that depends on the whole document: link reference definitions,
footnotes, setext headings, or raw HTML lines.

Because the hub's paragraph filter only releases safe boundaries, the browser
rarely sees half a construct. There is no typing cursor. A new block fades in
once (600 ms), and the fade does not replay when the row is re-created by
scrolling.

A cache keyed by block text keeps parsed output (bounded by size), so
switching threads and back does not re-parse.

### Code blocks

- Highlighting is lazy per language. Unknown languages render as plain text.
- While a fence is still open the code is highlighted line by line so that
  finished lines keep their DOM nodes and a text selection survives.
- A copy button and a wrap toggle on every block. The fence info string can
  carry a file name (`title=` or a name-like token), shown as the block title.
- No "run" button in v1.
- A fence marked `diff` is coloured as a diff.

### Tables and typography

- Tables scroll sideways inside their own container; the page never does.
- The content column is at most 46 rem wide. Body text is the size the rest of
  Papaya uses, with relaxed line height and `overflow-wrap: anywhere`.
- User messages are rendered as Markdown too, with single line breaks kept.

## 4.5 Images and files, from the person to the agent

### In the composer

Three ways in: paste, drag and drop, and a file picker.

- **Images** accepted: PNG, JPEG, WebP, GIF, HEIC/HEIF. Before upload the
  browser resizes so the longest edge is at most **2000 px** and re-encodes to
  WebP (JPEG as fallback), stepping quality 0.92 → 0.85 → 0.78 → 0.68 until
  it is under the limit. HEIC is decoded in the browser. A thumbnail shows
  immediately from a local object URL.
- **Files**: anything not empty.
- **A paste of 32 KB of text or more becomes a file** named `pasted-text.txt`
  instead of flooding the composer, with a toast and a way to paste inline.
- Limits (T3's, kept): 100 attachments per message; 10 MB per image; 80 MB of
  images per message; 50 MB per file.

**Upload starts when the file is attached, not when the message is sent.** Up
to 3 uploads at a time, with a progress ring per chip, a retry button on
failure, and Send waiting for uploads to finish.

**Drafts survive a reload.** Text, and for each attachment its server id and
metadata, are kept in the browser per thread. After a reload the browser asks
the hub whether each id still exists; a missing one shows "attach again".

### Transport

Papaya is simpler than T3 here because the tailnet already authenticates every
request, so no signed upload URLs or signed image URLs are needed.

- `POST /api/attachments?thread=<id>&name=<name>`: the raw file as the body,
  `Content-Type` set, one request. The hub writes to a `.part` file, checks
  the byte count, renames, and answers `{id, name, mime, size}`.
- Stored on the hub under `<state>/attachments/`. An upload not attached to a
  sent message is deleted after 24 hours; a `.part` after 1 hour.
- `GET /api/attachments/<id>`: scope-checked like the thread it belongs to.
  `Cache-Control: private, max-age=3600`, `X-Content-Type-Options: nosniff`,
  and for anything that is not an image a download disposition with a
  sandboxing content security policy, so an uploaded HTML or SVG file can
  never run as a Papaya page.

### Delivery to the agent

The agent runs on another machine, so the file has to get there. On send:

1. The hub copies each attachment over SFTP (the upload path Papaya already
   has) to `~/.local/state/papaya/attachments/<thread>/<id>-<name>` on the
   thread's machine, and records the remote path.
2. That directory is passed to the agent with `--add-dir`, so its Read tool
   may open it. Attachments are never copied into the project folder: that
   would dirty the repository and sidestep the agent's own permission rules.
3. The user message is built as content blocks, images first, text last:
   - **Every attachment** adds one line to the text:
     `[Attached image "shot.png" is saved at: /home/…/shot.png]`.
   - **Images** are also sent inline as a base64 `image` block, with the
     media type sniffed from the bytes, so the model sees them without a tool
     call.
   - **PDFs** are also sent as a base64 `document` block when under 20 MB and
     100 pages and the whole message stays under 28 MB encoded; otherwise the
     path only.
   - **Everything else** (text, archives, large files, pasted text) is the
     path only. Nothing is inlined into the prompt.
4. If the prompt text would pass 120,000 characters, optional context is
   dropped with a notice; the attachment lines are always kept.

Attachments on a **steer** go the same way. Attachments on an **answer to a
question** are added to the answer as path lines only.

Later: text extraction for office documents into a `.txt` beside the file.

### Display in the timeline

- A user message shows its images in a grid of up to four tiles (one image is
  capped at 12 rem high), more as "+3". Clicking opens a lightbox with zoom.
- Files show as chips with name and size; clicking opens the preview panel.
- The preview panel handles, in v1: images, text and source with
  highlighting, Markdown, and PDF through the browser's own viewer in a
  sandboxed frame. Anything else offers a download.

## 4.6 Images and files, from the agent to the person

- **Images the agent looks at.** When the agent reads an image file (a
  screenshot it took, a chart it made), T3 shows a "viewed images" row after
  that group of work. Papaya does the same: `file_read` items with
  `isImage: true` render as thumbnails.
- **Fetching them.** These files are on the machine, not the hub.
  `GET /api/threads/<id>/file?path=…` fetches over SFTP, with rules: the path
  must appear in an item of that thread (a file the agent actually touched),
  or be inside the thread's folder or attachments directory; a size cap of
  50 MB; the same safe headers as attachments; a short hub-side cache.
- **Images inside tool results.** A tool result can carry base64 images (MCP
  screenshots). The adapter cuts them out of the stored item, saves them as
  attachments of the thread, and leaves ordered markers, so a megabyte of
  base64 is never sent to the browser as text.
- **Files the agent writes** appear as `file_change` rows with their diff, and
  any path it mentions in its answer is a clickable chip (4.4).

## 4.7 Approvals, questions and plans

**Approval.** Shown twice: as a card in the timeline at the point it was
asked, and as a banner above the composer so it is reachable without
scrolling. The card shows what is asked in plain terms (the command, or the
file and its diff), the reason the agent gave, and:

- **Allow** (Enter)
- **Always allow this session** (when the agent offers a rule to remember)
- **Deny** (Esc)
- **Typing a message while an approval is pending denies it with that text as
  the reason.** This is the most natural way to say "no, do it this way".

A subagent's approval appears in the parent thread.

**Question.** One question at a time, with its header, text and options.
Keys 1 to 9 choose; a single-choice question advances after a short pause;
multi-select has a confirm. The composer becomes the "other answer" field.

**Plan.** In plan mode the agent's request to leave it arrives as an
approval. The card shows the plan with **Approve and build**, **Keep
planning** (denies with the composer text as feedback), and copy.

**Who may answer.** The thread's owner, and the admin for a teammate's
thread. The answer records who gave it. Agents never see approvals at all
([Agent to agent](05-agent-to-agent.md)).

A request the agent withdraws closes its card as "cancelled".

## 4.8 The composer

- **Send.** Enter sends, Shift+Enter is a new line. On a phone, Enter is a
  new line and the button sends.
- **While a run is active** the button becomes **Queue** (default) or
  **Steer**, switchable per client, with Ctrl/Cmd+Enter doing the other.
  Queued messages show stacked above the composer with Send now, Edit and
  Remove. Stop pauses the queue; a Resume button continues it.
- **Stop.** The button shows "Stopping…" with a timer. After 15 s without an
  end it offers **Force stop**.
- **Pickers** in the composer's lower edge: model, effort, permission mode
  (Supervised, Accept edits, Auto, Full access), Plan mode toggle. Changing
  one applies from the next turn; model and mode switch without restarting
  the agent when the agent supports it.
- **Triggers.** `/` lists the agent's slash commands and skills (from
  `system/init`); `@` completes file paths in the thread's folder (a listing
  fetched over SSH, cached); `#` later for agents by name.
- **Recall.** Arrow up in an empty composer brings back earlier prompts.
- **Drafts** are kept per thread and survive reloads.
- **Voice.** The existing voice input stays, writing into the composer
  instead of the terminal.
- **Cite.** Selecting text in an answer offers "quote in composer".
- **Compact.** When the context is large and the prompt cache has gone cold,
  the send button offers "Compact and send".

T3 uses a rich-text editor (Tiptap) for the composer. Papaya uses a plain
auto-growing text area with chips rendered above it: far less code, and paste
behaves predictably.

## 4.9 Status and the thread header

- **Starting**: the phase text from real signals ("Preparing machine",
  "Launching Claude", "Loading tools", "Connecting"), never a timer.
- **Working**: "Working for 1 m 12 s". The seconds are written straight into
  the element once a second; nothing else re-renders.
- **Header**: name, machine, folder and branch, model, permission mode,
  context use as a small bar ("62% of 200k"), and the account's limits ("5 h:
  40% · week: 71%") fed by `rate_limit_event`.
- **Limited**: a banner with the reset time and "resume at reset".
- **End of turn**: the fold line, the checkpoint row, and the unread dot in
  the sidebar if the thread is not open.

## 4.10 Starting a thread

"New" opens one screen:

1. **Machine** (with what is installed on it: Claude version, Codex).
2. **Folder**: recent folders on that machine, a path field with completion,
   or "no project" (a scratch folder).
3. **Workspace**: this folder, or a new worktree from a branch
   ([Git 7.4](07-git.md)).
4. **Agent and model**, defaulting to the last used. **Account** if the
   machine has more than one.
5. **Name** (optional): giving a name makes it an agent, addressable by
   others.
6. **Or continue a session**: recent Claude sessions on that machine
   ([Machines and sessions 6.4](06-machines-sessions.md)).

The first prompt is typed on the same screen.

## 4.11 Notifications

Events that notify: finished (when the thread is not in view), approval
needed, answer needed, limit reached, failed.

- Thread open and focused: nothing.
- Papaya focused on another thread: an in-app toast with "Open".
- Papaya not focused: a browser notification per thread (a newer one replaces
  the older), a sound, and a count on the installed app's icon.
- Phone with the screen off: needs Web Push from the hub to the installed app.
  That is a later step (S5); until then a notification arrives only while the
  page is alive.

Wakes from agents do not notify, except "needs a human".

## 4.12 What keeps it fast

In order of effect, all from T3:

1. Whole-item snapshots coalesced at 50 ms, instead of a frame per token.
2. Large bodies left out of snapshots and loaded when a row is opened.
3. Markdown split into blocks; only the last one re-parses.
4. Rows that did not change keep their identity and do not re-render.
5. Bounded history: 10 turns up front, the rest on request.
6. Live command output on its own channel, only for open rows.
7. Timers that write text directly instead of re-rendering.
8. A sidebar row subscribes to live updates only while near the viewport.
9. Thread data fetched on pointer-down, so the first frame after a click has
   content.
10. Animations paused when off screen or the tab is hidden.

T3 virtualizes the list (only visible rows exist in the page). Papaya starts
with bounded history plus `content-visibility: auto` on rows, which gives most
of the benefit with none of the scroll-position bugs, and adds real
virtualization only if a measured thread needs it. The test in the plan (a
2,000-row thread scrolls smoothly) decides.

## 4.13 Front-end structure

```
web/src/chat/
  socket.js        the /ws/chat client: subscribe, commands, sequences
  store.js         threads, items, requests; immutable updates
  rows.js          items -> rows, folding, stable identity
  markdown/        split.js, render.js, highlight.js, sanitize.js
  timeline/        one component per row type
  composer/        text area, attachments, pickers, queue, triggers
  requests/        approval, question, plan cards
  sidebar/         agents, tasks, status
  panel/           diff, file preview, command output, terminal host
  attachments.js   resize, upload queue, drafts
  fixtures/        recorded socket sessions (the contract)
```

Preact for these views only. The rest of Papaya (grid, tabs, setup, themes,
terminal) stays as plain modules; a chat thread mounts into a grid cell the
same way a terminal does. Themes and scenes keep drawing behind both.
