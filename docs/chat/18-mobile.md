# 18. Phone specification (from T3 Code's source)

What T3 Code looks and feels like on a phone, read from its source on 2026-12-03, written so a web app used from an iPhone home-screen icon can rebuild it with its own code and tokens. It replaces 17.6 and does not repeat the desktop facts in 17.1–17.5.

**Two phone surfaces.** (1) The native app, `apps/mobile/src` (React Native; iOS is the reference, Android notes only where they matter). Abbreviated `m/` below. (2) The web app below its breakpoints, `apps/web/src`, abbreviated `w/`. Where they differ, both are given and marked **Native** / **Web**. "Web equivalent" lines are this team's build instructions, not T3 facts.

**Units.** iOS points = CSS px. Native type sizes are fixed by `apps/mobile/global.css`: `text-3xs` 11/14, `text-2xs` 12/16, `text-xs` 13/17, `text-sm` 14/19, `text-base` 16/23, `text-lg` 18/23, `text-xl` 21/28, `text-2xl` 26/32. Native **spacing** classes use a 14px rem (`apps/mobile/metro.config.js`), so one unit = 3.5px: `p-4` = 14, `px-5` = 17.5, `py-2.5` = 8.75, `h-11` = 38.5, `h-8` = 28. Bracketed values (`size-[44px]`, `rounded-[20px]`) are literal.

## 18.1 Navigation model

**Native: one stack over a tab root.** Every page lives in one root native stack (`m/Stack.tsx`; `docs/internals/12_mobile-navigation.md`). Each route declares a preset (`m/features/layout/route-options.ts`):

| Preset | Presentation | Dismissal |
|---|---|---|
| `pageRoute` | pushed full-screen page, glass header by default (content scrolls under it) | Back chevron + system full-screen swipe back |
| `sheetRoute` | iOS form sheet with grabber; `detent` = initial height fraction, max detent = full height on iOS (`m/native/sheet-surface.ts`) | drag down / close button; never "back" |
| `modalRoute` | full-screen modal, close (×) not back | close button |
| `immersiveRoute` | full-screen, no bar, **no dismiss gesture** (browser, device stream) | own control only |

A phone is the **compact** class: width < 600 or height < 600 (`m/lib/layout.ts`). In compact, the tab root is Home and everything else pushes over it.

**Screens and how you reach them (compact):**

| From → To | Trigger | Presentation | Source |
|---|---|---|---|
| Home (tab root) → Thread | tap a row | push (`Thread`, `pageRoute`, header minimizes on scroll up) | `m/Stack.tsx`, `m/features/home/HomeRouteScreen.tsx` |
| Home → new thread | Compose button beside the tab bar | push draft `Thread`, or `NewTaskProject` page "Choose project" if no project can be defaulted | `m/features/layout/AdaptiveWorkspaceLayout.tsx` `handleStartNewTask` |
| Home → Settings | gear tab in the bottom tab bar | Settings list replaces the tab's list in place; its pages push | `m/features/layout/workspace/WorkspaceNativeTabs.ios.tsx` |
| Home → PRs / Issues / Usage | tab bar | tab switch (no animation specified) | same |
| Thread → Terminal | header terminal menu → a session or "Open new terminal" | push, **solid** header | `ThreadTerminal` |
| Thread → Review changes (diff) | header git menu → "Review changes" | push | `ThreadReview` |
| Thread → Git inspector | git menu → "More" | sheet 0.55 | `GitOverview` |
| Thread → Files | header folder button | inspector **sheet**, detents 0.6 and full | `m/features/layout/workspace-inspector-sheet.tsx` |
| Thread → file | tap a file in the tree / a file chip | push | `ThreadFile` |
| Thread → model & settings | tap the model control in the composer | full-height sheet, own inner stack | `THREAD_SETTINGS_ROUTE` in `m/Stack.tsx` |
| Thread → queued messages / subagents | tap "n queued" / agents chip above the composer | sheet 0.65 / 0.5 | `ThreadQueue`, `ThreadAgents` |
| Thread → linked / child thread | tap a row or chip | sheet 0.9 | `LinkedThread` |
| Thread → browser / device preview | floating chip | immersive | `ThreadBrowserPreview`, `ThreadDevicePreview` |
| Thread → image | tap an image | native full-screen viewer | `docs/internals/12_mobile-navigation.md` |

**Select vs drill in.** Opening a thread from the list *selects* it (replaces the detail page); opening from inside a thread *pushes* so Back returns (`m/features/layout/workspace/workspace-detail-selection.ts`). A thread opened from another thread keeps a Back button even in split view (`m/components/ui/AppBar.tsx`).

**What is kept.** Home's scroll offset is recorded per tab and restored on return (`HomeScreen.tsx`, `recordScrollOffset`, `initialScrollOffset`). An active list search is **cleared** when a thread opens over it on a phone (`clearsSearchOnOpen`, `HomeRouteScreen.tsx`). Composer drafts are stored per thread and written to disk (`m/state/use-composer-drafts.ts`), so leaving and returning keeps the draft. A thread always opens scrolled to its end (`initialScrollAtEnd`, `ThreadFeed.tsx`); the in-thread scroll position across a pop is not restored (not found). A pending approval is server state, so it is still there on return. Terminal, diff and file pages are pushed over the thread, so the thread stays mounted under them and Back reveals it unchanged.

**Back gesture.** Native full-screen swipe-back on pushed pages; horizontal scrollers at their leading edge must yield to it (`docs/internals/12_mobile-navigation.md`). Sheets dismiss by dragging down. Immersive pages and the MCP app page disable the gesture (`gestureEnabled: false`).

**Web (narrow).** No stack and no tab bar. The root `/` is a new-thread draft (`w/routes/_chat.index.tsx`). The thread list is the sidebar, which below 768px becomes a modal sheet from the left, `calc(100vw − 12px)` wide (`w/components/ui/sidebar.tsx`). Choosing a row, Settings, PRs, Issues or Usage closes the sheet and navigates (`w/components/Sidebar.tsx`, `sidebar/SidebarChrome.tsx`). No swipe navigation: the history swipe exists only in the desktop shell (`w/components/AppSidebarLayout.tsx`, `HistorySwipeNavigation`).

*Web equivalent of the native model:* Home is a full-screen list page. A push is a full-screen page that slides in from the right over a dimmed, slightly shifted previous page, with a back chevron at top-left and an edge-or-full-width horizontal drag that follows the finger and commits past a threshold. Keep the previous page mounted (hidden) so its scroll and state survive. A sheet is a bottom panel with a grabber, snap points at the listed fractions, drag-to-dismiss and a tap-to-close backdrop.

## 18.2 Home: the thread list

**Native shell (iPhone, iOS 26 glass).**
- **Header** (native nav bar, glass, transparent): the title is the brand "T3 Code" (`CompactBrandTitle`, `m/features/layout/workspace/WorkspaceRootScreen.tsx`). While an environment connects or is offline, the title becomes a spinner or a 15pt wifi-slash icon plus the status text in bold 16pt muted; tapping it opens Settings → Environments (`m/features/home/WorkspaceConnectionTitle.tsx`). Trailing: a **search button** that expands into the search field (`placement: "integratedButton"`, `m/features/layout/workspace/WorkspaceToolbar.tsx`). Before iOS 26 the field is stacked under the title instead, and a compose (pen-on-square) button sits in the header.
- **Bottom tab bar**: a floating glass pill of icon-only tabs, from the left edge 8pt, with a separate round **Compose** ("New chat", pen-on-square) button at its trailing end; the pill keeps the compose slot's room even when compose is hidden (`WorkspaceTabDock.ios.tsx`, `useSystemWorkspaceTabBar.ts`). Tabs in order (`navigation-tab-order.ts`): **Chats** (text bubble, filled when selected), **PRs** *or* **Issues** (they share one slot; the one opened last holds it), **Usage** (bar chart), then **Settings** (gear). At most 4 tabs before Settings. Workflows exists but is not listed. Compose shows only on the Chats tab (`useWorkspaceCompose.ts`).
- **Filter chips** (first item of the list, scroll away with it; `m/features/home/ThreadListFilters.tsx`): a horizontal row, padding 20 left/right, 2 top, 10 bottom, gap 8. Chip 1 "All environments" ▾ (or the machine's name), chip 2 "All projects" ▾ (or the project). Each opens a native menu with a checkmark on the current choice. When either is set, an ⓧ reset button (28×28, 18pt icon) follows. Chips are glass, highlighted when active (`ListFilterMenu.tsx`).

**Search.** Placeholder "Search threads" (`WorkspaceToolbar.tsx`). It filters titles and also searches message text on connected environments; a row matched by message shows an excerpt under its title and opens the thread *at that message* (`HomeScreen.tsx`, `ThreadSearchMatchExcerpt`). Empty states while searching: "Searching thread messages…", "Search failed", "No results — No threads matching "…"." Dragging the list dismisses the keyboard (`keyboardDismissMode="on-drag"`).

**Row (card variant, compact list)** (`m/features/threads/thread-list-v2-items.tsx`, `thread-list-v2-row-appearance.ts`, default layout `MOBILE_DEFAULT_STORED_LAYOUT` in `packages/client-runtime/src/threadRowLayout.ts`):
- Full-bleed row, background = screen, padding 17.5 horizontal × 8.75 vertical (`px-5 py-2.5`), a hairline divider under it inset 17.5 from the left. No card corners on a phone (12pt corners only in the iPad sidebar).
- **Line 1:** project favicon **20pt** (body 16 × 1.25), gap 7, **title** 16/23 medium, wraps to **2 lines** (`title:wrap`), then the trailing slot: relative time in 13pt tabular, or the status. Queued-message icon, an 11pt pin icon (pinned) and a load warning can sit before the slot.
- **Line 2** (3.5 below, indented 28pt so it lines up with the title): machine icon 13pt + machine label 13pt (`environment:wide`) · spacer · PR badge (mono 13pt, tappable with a hit area grown 8.75 on every side) · provider logo. The project *name* is hidden on a phone; only its favicon shows. Branch, terminals, subagents and issues are hidden by default. Users can rearrange (Settings → Thread rows).
- A failed or limited run with an error shows the error text (13pt, red or amber, one line) on line 2.
- Estimated row height 72pt (`ESTIMATED_THREAD_LIST_V2_ROW_HEIGHT`).
- **Status** replaces the time: 13pt icon + 13pt label (`STATUS_LABEL_BY_STATUS`): Connecting/Reconnecting/Offline (wifi-slash, muted) · **Approval** (shield, warning) · **Input** (question bubble, indigo) · **Request** (person, fuchsia) · **Working** (dashed circle, sky, *no label*, a live bold tabular timer) · **Goal** (as Working, label "Goal") · **Waiting** (dashed inset circle, muted, timer) · **Failed** (red) · **Limited** (amber) · **Done** (check, emerald) for unread completions · **Woke** (tappable to dismiss).
- **Receding:** a working or waiting row that is not selected draws at **opacity 0.55** and its title drops to regular weight (`thread-row-emphasis.ts`).
- **Slim variant** (Snoozed and Settled shelves): one line, min 44pt: favicon at 40% opacity, title 16 muted (one line), optional provider name 13pt, time in mono 14 (or the wake time when snoozed).

**Grouping.** No visible headers for Pinned / Active. Shelf headers **Working**, **Snoozed**, **Settled**: 13pt medium muted label, then a 1px rule filling the row, then a 10pt chevron (rotates 180° when open); margin 14 above, 5 below, padding 17.5; collapsed label reads "Settled (n)". Settled shows 10, then a dashed-border "Show more (n settled hidden)" button (+25 each) (`threadListV2.ts`). Unsent drafts and pending tasks appear as rows with a Discard/Delete menu.

**Swipe (left only, trailing actions)** (`m/features/home/thread-swipe-actions.tsx`):
- Each action is a 58pt-wide slot with a 36pt circle (15pt icon) and an 11pt label under it; slim rows use 28pt circles, 13pt icons.
- Order from the right edge inward: **Snooze** (clock; secondary tone; tapping opens a "Snooze until" menu: in 1 h, in 3 h, today 18:00, tomorrow 09:00, Monday 09:00, Custom…), then **Settle** (checkmark, primary). In Settled rows the primary is **Un-settle**; snoozed rows show only **Wake**; without settle support, **Archive** (`resolveThreadListV2SwipeActions`).
- Reveal threshold: 42% of the actions width. **Full swipe** commits the primary at max(actions width + 44, 58% of row width); crossing it fires a **medium** haptic and the primary pill stretches over the other. Spring: damping 26, mass 0.7, stiffness 330, no overshoot. On commit the row slides out (220ms, cubic-out) then collapses (180ms).
- Only one row is open at a time; scrolling closes it.
- After Settle / Snooze / Unpin a bottom toast offers **Undo** for **5 s**, swipe to dismiss (`ThreadUndoNotice.tsx`, `thread-undo-notice.ts`).

**Long press** opens the native menu (`shouldOpenOnLongPress`). Card row, in order: New thread on branch · Copy thread · Copy thread ID · Share with guest · Continue on another machine · Settle · Snooze ▸ · Pin/Unpin · **More ▸** (Arrange ▸ [Arrange threads…, Move up, Move down], Rename, Regenerate title, Mark unread, Turn into project, Auto-settle behavior ▸, Archive, Delete) (`layoutThreadListV2RowMenuActions`, `threadListV2.ts`). iOS nests "More" so the menu never scrolls.

**Pull to refresh:** none on the thread list (no RefreshControl in `m/features/home`; PRs, Issues and Usage have one).

**Empty states** (centred, max 430 wide, padding 32): "Loading environments", "No environments connected" + **Add environment** button, "Environment unavailable", "Connecting to environment" / "Loading threads" (spinner), "No projects found", "No threads yet — Create a task to start a new coding runtime…" (`home-empty-state.ts`); filtered: "No threads in ‹project›" / "No threads in ‹machine›".

**Web (narrow).** The list is the desktop sidebar inside the left sheet: 3-line 78px rows (17.3), search row with Projects and New-thread buttons, shelves at the bottom, footer icons. No swipe actions and no long-press handler; the row menu is bound to `contextmenu` only (`w/components/sidebar/SidebarThreadRow.tsx`). On coarse pointers some hover-only buttons are always visible (`pointer-coarse:opacity-100`, e.g. `ProjectPinButton.tsx`).

## 18.3 Starting a thread on a phone

1. **Tap Compose** (beside the tab bar). T3 picks a project in this order: the project of the thread on screen, the project the list is filtered to, the last used project (unless the user turned that off) (`newTaskDestination`, `m/features/threads/new-task-project-selection.ts`).
2. **Project known** → a draft thread page pushes at once (header title "New thread", no subtitle; `DraftThreadHeader.tsx`). **Not known** → "Choose project" page with a "Search projects" field, an Add-project button, a **No project** row and one row per project; choosing one opens the draft (`NewTaskRouteScreen.tsx`).
3. The draft page shows a centred hero: "What should we build in **‹project›**?" in 26pt medium, the project name underlined and tappable (opens the picker), and an environment (machine) control under it showing Connected/Offline (`NewTaskDraftScreen.tsx`). Below 380pt of free height the hero is hidden and project + environment become chips above the composer.
4. Above the composer, a row of inline controls: **workspace mode** (tap toggles current checkout ↔ new worktree), repositories (multi-repo worktrees), and **branch** / base branch (opens the `NewTaskBranch` page).
5. The model control in the composer opens the settings sheet (18.8); it defaults to the project's last model.
6. Type and send. Placeholder "Ask anything".

Minimum taps with a remembered project: **Compose → tap field → type → Send**. Nothing has to be chosen. No auto-focus of the field on the draft was found (`ThreadDetailScreen.tsx` focuses only for queued edits). **Web:** the sidebar's New-thread button or the root page; the desktop draft hero applies (17.5).

## 18.4 The thread screen

**Header (native)** (`m/features/threads/ThreadHeader.tsx`, `ThreadRouteScreen.tsx`, `m/components/ui/AppBar.tsx`). A glass native nav bar; the feed scrolls under it and the bar minimizes when you scroll up (`duoMinimize: "onScrollUp"`).
- Left: Back chevron in its own glass circle.
- Title: thread title, bold, one line, truncated.
- **Subtitle**: `‹project› · ‹machine label›`, plus `Subagent of ‹title›` or `From ‹origin›` when relevant. Transient states replace it: "Reconnecting…", "Retrying connection…", "Awaiting device approval", "Syncing messages…", "Could not sync messages", "Loading messages…" (`floating-working-status.ts`, `threadContentPresentation.ts`).
- Right, one glass capsule, left to right: **Terminal** menu (project scripts with their commands, open sessions, "Open new terminal"), **Git** menu (branch + status, quick action Commit/Push/PR, "Review changes", "Merge back to source", "More"), **Files** (folder; selected while the files sheet is open) (`ThreadGitControls.tsx`). The hero screenshot shows exactly these three. The compose button joins them only in split view.

**Timeline** (`m/features/threads/ThreadFeed.tsx`):
- Side padding **16** on a phone (20 in split), top padding 12. No max width on an iPhone (960 in split).
- **User message**: right-aligned bubble, at most **85%** of the column, corners 20, padding 12.25 × ~8.75, user-bubble colour. Under it, right-aligned: time (e.g. "11:08 PM", or "Pending") and a copy button (28pt hit, 13pt icon). Long-pressing copy offers "Copy prompt link". A pending, unsent message also has a pencil (edit) button. Long user messages fold behind a 40pt-min row with a chevron.
- **Assistant text**: full width, 3.5pt side inset, 20pt below the last block of a reply. Under a finished reply: Copy, Share, Fork buttons (28pt). Text is **selectable**; the native selection menu adds **Cite**, which quotes the selection into the composer (`m/native/EnrichedMarkdownText.tsx`). There is no message-level long-press menu.
- **Work log** (tool rows) (`thread-work-log.tsx`, `work-log-layout.tsx`): rows min **28pt**, 1pt apart, 24pt icon slot, 13–14pt text, a chevron at the right; tap expands details (180ms layout transition, chevron rotates), long press copies. A run of grouped tool rows is capped at **256pt** high and scrolls inside with 12pt edge fades. Visibility is a setting: Show all / Hide successful / Hide all / Zen (`ToolCallsAppearanceSection.tsx`). While working, a shimmering "Thinking" row shows.
- **Code blocks**: 8pt corners, header with language name, **Wrap lines** toggle and **Copy code**; unwrapped code scrolls horizontally; long press copies code or fenced markdown (`HighlightedCodeBlock.tsx`, `CodeBlockFrame.tsx`). Code text 12pt, rows 22 (`m/lib/typography.ts` `MOBILE_CODE_SURFACE`).
- **Images** in messages: up to 320 wide, 20pt corners, a collage for several; tap opens the full-screen viewer. File cards 280 wide with a 48pt-tall icon tile.
- New assistant messages fade in (220ms).

**Floating controls above the composer** (`floating-working-control.tsx`): centred, 40.5pt above the composer top. A glass capsule (38.5 tall, fully round) for status only — Stopping… / Not responding to Stop + Force stop, Starting…, child-thread approval, goal with Resume/Clear, connection problems — plus chips for **agents** and **"n queued"**, and browser/device preview counts. Beside it, the **jump-to-end** button: a 38.5pt glass circle with a chevron-down, shown whenever the feed is not at the end; tap = selection haptic + animated scroll (instant with reduced motion) (`ThreadDetailScreen.tsx` `handleScrollToEnd`). Appear 180ms / disappear 120ms.

**Streaming haptic:** a selection tick when a reply starts streaming and at most every 320ms while it grows; silent if you open a thread mid-stream (`threadStreamHaptics.ts`).

**Web (narrow).** The desktop header (17.1) with a fixed 32px sidebar toggle at top-left (<640px), breadcrumb `project / title`, and the three panel toggles; the details card becomes a popover. Lane padding 12px under 640px. Approvals are inline timeline rows (18.6).

## 18.5 The composer on a phone

**Native** (`m/features/threads/ThreadComposer.tsx`, `m/components/ComposerSurface.tsx`, `m/components/ComposerToolbar.tsx`).
- **Placement:** pinned to the bottom, outer padding 12 left/right, 6 top, bottom = safe-area bottom (min 12) + 6. Behind it a gradient from transparent to 90% screen colour. On top of that, the **pill**: glass surface, **corner radius 27** (31 with large controls), vertical padding 2, shadow `0 6 28` at 15% (35% dark).
- **One row (empty or short text), left to right:** **+** attach (44×44 hit, 20pt plus) · text field (keeps at least 40% of the row; min height 36, row min 44) · attachment thumbnails (30pt, corners 8, then "+n") · **model control, icon only**: provider logo + chevron, 44 tall (`ComposerModelControl.tsx`) · **mic** · **Send** (30pt circle in a 44pt hit, 16pt semibold arrow, primary colour; greyed at 12% when disabled).
- **Send becomes Stop** when the field is empty and a turn is running: a 30pt **red** circle with a stop square. With text while running, Send stays and long-pressing it offers **Queue** ("Run after the current turn"), **Steer now** ("Interrupt what the agent is doing"), **Restart turn**. When a queue is paused and the field is empty, Send becomes **Resume** (play).
- **Growth:** the field grows with content up to **4 lines**, then scrolls. When the text wraps past 1.5 lines (or is wider than its slot) the composer **expands**: the text moves to a full-width area on top (14pt side insets) and the controls drop into a **52pt row** beneath, where the model control now shows its name. Animated over **220ms**; the controls fade in for the second 110ms (`useCompactComposerEditor`).
- **Enter on the on-screen keyboard always inserts a newline**; only a hardware Return sends (Shift/Cmd variants for the alternate action) (`m/native/T3ComposerEditor.types.ts`). After a send on iOS the keyboard closes and the feed scrolls to the new message (`ThreadDetailScreen.tsx`).
- **Keyboard up:** the whole composer stack (floating controls, panels, pill) rides the keyboard (`KeyboardStickyView`); its bottom inset is fixed while the keyboard moves so it never jumps. The feed's bottom inset is the measured overlay height, so the last message stays visible above the composer; cards above the composer cap their height so they never cross the header (`derivePendingUserInputMaxHeight`). Tapping the feed collapses the composer.
- **Attach:** tapping **+** opens a native menu: **Photo Library**, **Choose Files**. There is no camera item (`ComposerAttachmentButton.tsx`). Paste of images and large text is supported (large text becomes an attachment).
- **Panels stacked above the pill** (`ThreadDetailScreen.tsx` `ComposerPanels`, in order): queued-edit banner, handoff card, usage-limit recovery, child-thread approvals, guest share bar, side chats, feedback, notices, composer error, usage limits, creation failure, **approval / question card**. Each fades in from below (180–220ms) and out (120–140ms).
- **Placeholders:** "Ask anything"; with an approval pending: "Send a message to decline and redirect the agent", or "Send feedback to decline this request" when the provider supports feedback; while a new thread is being created, Send is blocked with "Starting the task…".
- **Drafts** persist per thread across restarts; a queued message being edited uses a memory-only draft.

**Web (narrow).** The desktop card (17.5) at full lane width: placeholder "Ask anything. @ files, $ skills, / commands"; footer attach · model + effort · access mode (folds into an overflow menu when tight) · mic · round send 36px under 640px. Prompt text is at least **16px on coarse pointers under 640px** so iOS does not zoom (`w/index.css` `--font-size-prompt-touch`, `ComposerPromptEditorTiptap.tsx`). On-screen-keyboard detection uses `visualViewport` (a >150px height drop) or the VirtualKeyboard API (`w/lib/softwareKeyboard.ts`); while it is open, **Enter inserts a newline** and a successful send **blurs** the field to drop the keyboard (`w/composer-logic.ts`, `ChatComposer.tsx`). The composer is not auto-focused on touch devices (`ChatView.tsx`). The page uses `viewport-fit=cover, interactive-widget=resizes-content` (`apps/web/index.html`) and a bottom spacer of safe-area + 16px (20px from 640px).

*Web equivalent of the native keyboard behaviour:* position the composer from `visualViewport` (height and offsetTop) so it sits on the keyboard in iOS Safari/standalone, where `interactive-widget` is not honoured; keep its bottom padding = `env(safe-area-inset-bottom)` only while the keyboard is closed; set the feed's bottom padding to the composer's measured height.

## 18.6 Approvals and questions on a phone

**Native: pinned above the composer, not inline.** The card lives in the composer's panel stack, padding 14 × 10.5 around it, and scrolls inside itself when tall (`ThreadDetailScreen.tsx`). The feed shows only the work row that asked (e.g. "pnpm db:migrate").
- Card (`m/features/threads/PendingApprovalCard.tsx`): corners **20**, 1px border, alt-card background, padding 14, gap 8.75.
  1. "APPROVAL NEEDED": 12pt bold uppercase, letter-spacing 1.1, secondary colour.
  2. Request kind or app name, **18pt bold** (the screenshot shows "command").
  3. Detail (the command) 14pt; named parts tinted warning. Very long text shows head and tail in boxes capped at 140 high, with a note of hidden characters.
  4. Optional reason / warning (13pt amber), full-access explanation toggle.
  5. **Buttons, full width, stacked, 7 apart, each min 44 tall, fully round, 16pt medium label:** **Allow once** (primary fill), **Allow session** (secondary), **Decline** (danger). Provider-supplied options replace the defaults with the same tones.
  6. If the provider process is gone: "The provider process for this request is no longer available…"; read-only connections: "This connection cannot respond to approvals."
- Composer meanwhile: placeholder as in 18.5; sending a message **declines and redirects**; the button is the red Stop when empty.
- **Questions** (`PendingUserInputCard.tsx`): same card shell, "USER INPUT NEEDED", option buttons min 48 tall with 16pt corners, a custom answer field, **Submit answers** and "Dismiss without answering"; it can collapse to a round pill (38.5pt high) summarising the count; on iOS it overlays the composer rather than sitting above it.
- **Elsewhere:** the list row shows the amber **Approval** / indigo **Input** status; push notifications and Live Activities come through the relay (Settings → Notifications, `SettingsNotificationsRouteScreen.tsx`).

**Web.** Approvals are an **inline timeline row** (shield icon, detail, reason) with inline text buttons **Decline · Approve · More** (More holds "Cancel" and "Always allow this session") (`w/components/chat/TimelinePendingApprovalRow.tsx`, `ComposerPendingApprovalActions.tsx`). No phone-specific variant was found.

## 18.7 Terminal, diff and files on a phone

**Terminal (native)** (`m/features/terminal/ThreadTerminalRouteScreen.tsx`): a pushed full-screen page with a **solid** header: Back ("Back to chat"), title "Terminal", subtitle = project name, and a **Terminal options** menu (Text size A−/A+, sessions with status · folder, "Open new terminal"). Body: the terminal surface in the terminal theme.
- **Keyboard accessory row** while the keyboard is up: 53pt (44 + 4 + 4 + 1px top border), horizontally scrolling keys with an edge fade: ↑ ↓ ← → esc ctrl alt (cmd ctrl on a Mac host) tab CLEAR ~ | / -; keys min 44 wide (56 for words); then fixed **Paste** and **Dismiss keyboard** buttons. Modifiers stay highlighted until the next key.
- Keyboard down: a floating glass **Show keyboard** button, 16 from the bottom-right, radius 28, and an "Attach visible output" link (sends the screen to the composer).
- Back pops to the thread; the session keeps running and is listed in the thread's terminal menu.

**Diff (native)** (`m/features/review/ReviewSheet.tsx`): pushed page, glass header: Back, title = selected section or "Review changes", subtitle `repo · +adds · −dels · n comments`, a git menu and a **Select diff** menu (Changes / Uncommitted / Latest turn / per Turn, Hide test files, Repository). Tapping lines starts an inline review comment (sheet 0.55). Changed-file list is an inspector pane (sheet on a phone).

**Files (native):** the folder button opens the **inspector sheet** (60% then full; grabber) with the file tree; tapping a file pushes the file page (`thread-file-navigator-pane.tsx`, `ThreadFilesRouteScreen.tsx`). Draft threads push a files page instead (`NewTaskFiles`).

**Web (narrow).** Terminal is the bottom drawer inside the main column: 280px default, 180px min, 75% max, drag handle 6px (16px on coarse pointers) (`w/components/ThreadTerminalDrawer.tsx`). Diff, files and other panels are right-panel tabs that, at ≤980px, open in a sheet from the right, at ≤760px `min(88vw, 384px)` wide (`w/components/RightPanelSheet.tsx`). No accessory key row.

## 18.8 Sheets, menus and dialogs

| Interaction | Native presentation (detents) |
|---|---|
| Row menu, filter chips, header menus, attach, send options, snooze presets, code copy | native context/pull-down **menu** (popover) |
| Model & thread settings | full-height sheet, no native bar, own stack (Cancel ×, title "Thread settings", filter menu, ✓ Done/Save) |
| Files inspector, PR files | sheet 0.6 → full |
| Git overview, branches, confirm, PR list, connections | sheet 0.55 (max 0.7 for confirm/connections) |
| Commit, review comment, PR review/edit, issue edit | sheet 0.8 / 0.55 / 0.75 |
| Queue 0.65 · Agents, background work, handoff, guest share 0.5 · Linked thread 0.9 · search pickers 0.75 | sheet |
| Terminal, diff, file, settings pages, new-task pickers | pushed page |
| Legal, MCP app, fullscreen inspector | full-screen modal |
| Confirmations (delete, force stop) | system alert (`Dialog.alert/confirm`) |

Sources: `m/Stack.tsx`, `m/features/layout/route-options.ts`. Every sheet: grabber visible, drag to dismiss, closes (never "goes back"), second detent = full height on iOS (`formSheetDetents`). Android: 28pt sheet corners, some sheets become cards or full screen. Backdrop and corner radius on iOS are the system's (not set in source).

**Model picker** (`m/features/threads/ThreadSettingsSheet.tsx`): opens from the composer's model control. Search "Find a model"; filter menu (Favorites only, Provider ▸, Show legacy models); option rows first (effort/reasoning selects, Runtime) that push a choice page inside the sheet; then models grouped by provider with favorites, star and hide controls; pull to refresh the catalog; ✓ confirms ("Save" when the model changed, else "Done"). Selection changes give a selection haptic.

**Web.** Sheets are side sheets (left for the sidebar, right for panels) with a backdrop `background/60` + small blur; their slide (32px + fade, 200ms ease-in-out) follows the panel-animation setting, which defaults to 0ms (instant) (`w/components/ui/sheet.tsx`, 17.1). No grabber, no drag. Dialogs below 640px **stick to the bottom**, full width, square corners, top border, rising 16px on open (`w/components/ui/dialog-styles.ts`, `DIALOG_MOBILE_SHEET_CLASS`; default on). Popovers (model picker) stay popovers; under 640px the docked picker stacks its effort column under the list (256px), and on touch a full-screen catcher eats the closing tap (`ProviderModelPicker.tsx`, `ui/popover.tsx` `touchBackdrop`); on touch the picker focuses itself, not its search, so the keyboard stays down.

*Web equivalent of a native sheet:* bottom panel, 12–16px top corners, 36×5 grabber, snap points at the table's fractions plus full height, drag with velocity to snap or dismiss, backdrop tap closes, content scroll hands over to the sheet drag at its top.

## 18.9 Touch, type and motion

- **Hit sizes:** composer controls 44×44 (`size-[44px]`); buttons min 44 tall (48 Android) (`m/components/ui/Button.tsx`); slim rows min 44; swipe actions 58 wide; PR badge grows its hit area by 8.75; header items are native (system size). **Web:** on coarse pointers every button, toggle and select gets an invisible ≥44×44 hit area (`pointer-coarse:after:min-h-11 min-w-11`, `w/components/ui/button.tsx`), button text is 16px and icons 18px below 640px.
- **Text sizes:** body/title 16, metadata 13, section labels 13, buttons 16 medium, prompt 16 (fixed 16 on web touch to avoid zoom). Font DM Sans (`global.css`), timers in the system font for tabular digits.
- **Haptics (native):** full-swipe armed = medium impact; list actions (settle, snooze, pin…) = light impact (`useThreadListActions.ts`); copy = selection (`m/lib/copyTextWithHaptic.ts`); jump to end = selection; expanding a folded message = selection; model settings changes = selection; streaming = selection, throttled 320ms. **Web:** none in source; `navigator.vibrate` does not work on iOS.
- **Motion:** composer expand/shrink 220ms; work-log disclosure 180ms; question collapse 220ms cubic-out; panels in 180–220ms / out 120–140ms; floating capsule 180/120, its geometry 240ms cubic-out; swipe dismiss 220 + 180ms. Pushes and sheets use the **system** animation (no duration set; `route-options.ts`). Every Reanimated animation passes `ReduceMotion.System`, and scroll-to-end is instant with reduced motion. **Web:** panel animations are off when `prefers-reduced-motion` (`w/components/ui/sidebar.tsx`).
- **Safe areas:** composer bottom = window safe-area bottom (min 12) − pill gutter logic; list bottom clearance = 64 + max(safe-area, keyboard) + 16 with the floating tab bar (`workspaceDockBottomClearance`). **Web:** `env(safe-area-inset-*)` on the header controls, gutters and a bottom spacer (`w/index.css`).

## 18.10 What a phone user never sees, and phone-only features

**Absent on the native phone** (present on desktop): resizable sidebar and the fixed restore handle; the floating details card (its items are spread over the header menus); the bottom terminal drawer and split terminals (terminal is a page, one session shown at a time); the right panel with tabs; hover cards, hover-revealed Snooze/Settle, jump-number badges, keyboard shortcuts (unless a hardware keyboard is attached), drag-to-reorder and drag-files-onto-row; multi-select; project names on rows; the composer context strip (machine/branch under the composer; the machine moves to the header subtitle); the access-mode block next to the model (it lives in the settings sheet as Runtime); the "@ files, $ skills, / commands" hint in the placeholder. Workflows tab is hidden.

**Phone-only** (not on desktop): bottom tab bar with Compose; filter chips (environment, project) at the top of the list; swipe actions with full-swipe commit and Undo toast; long-press row menu; Cite from a text selection; terminal accessory keys and Show-keyboard button; streaming and action haptics; Live Activities; sharing into the app from other apps ("Start a task", `NewTaskRouteScreen.tsx`); native image/video/document viewers.

**Native vs narrow web, biggest gaps:** the web phone has no tab bar, no swipe or long-press, a sidebar sheet instead of a list page, inline approvals instead of a pinned card, a terminal drawer instead of a page, side sheets instead of bottom sheets, and no haptics. It shares the 16px prompt rule, newline-on-Enter with a soft keyboard, and blur-after-send.

## 18.11 Build checklist (phone screenshot or short recording)

1. Home is a full-screen thread list with the title "T3 Code"; offline shows a wifi-slash + status in the title, and tapping it opens Environments.
2. A floating glass tab pill at the bottom: Chats, PRs (or Issues), Usage, Settings, icons only; a separate round Compose button at its right, only on Chats.
3. A search button in the header expands into a "Search threads" field; matching by message shows an excerpt under the title.
4. Two glass filter chips under the header ("All environments ▾", "All projects ▾"); a 28px ⓧ appears once one is set; they scroll away with the list.
5. Rows are full width, 17.5px side padding, a hairline divider inset 17.5px, no card corners.
6. Row line 1: 20px favicon, 16px medium title wrapping to 2 lines, 13px time at the far right.
7. Row line 2: machine icon + machine name (13px) aligned under the title, then PR badge and agent logo at the right; no project name anywhere.
8. Status replaces the time: Approval amber, Input indigo, Working sky with a live timer and no label, Done emerald, Failed red.
9. Working/waiting rows are visibly faded (55%).
10. Working, Snoozed, Settled shelf headers: label, a hairline to the edge, a small chevron; collapsed reads "Settled (n)".
11. Settled shows 10 rows and a dashed "Show more (n settled hidden)" button.
12. Swiping a row left reveals Snooze at the edge and Settle inside it: 36px circles with labels under them.
13. A long swipe past ~58% fires a haptic, stretches Settle across, and the row slides out and collapses.
14. Snooze opens a "Snooze until" menu: 1 h, 3 h, today 18:00, tomorrow 09:00, Monday 09:00, Custom….
15. After settling, a "Settled thread · Undo" toast shows for 5 s and can be swiped away.
16. Long press shows the menu with a nested "More"; it never scrolls.
17. No pull-to-refresh on the thread list.
18. Compose with a remembered project opens "New thread" directly; without one opens "Choose project" with search and "No project".
19. The draft shows "What should we build in ‹project›?" (26px) with the project tappable and a machine control below; on a short screen these become chips above the composer.
20. Above the draft composer: workspace-mode toggle and branch picker.
21. Opening a thread slides a full page in; swiping right anywhere on it goes back; Home is at the same scroll position.
22. Thread header: back chevron in a glass circle, bold truncated title, subtitle "project · machine".
23. One glass capsule at the right with terminal, git, folder, in that order.
24. While reconnecting, the subtitle reads "Reconnecting…" instead of project · machine.
25. The feed has 16px side padding; user bubbles are right-aligned, ≤85% wide, 20px corners, with time and a copy icon under them.
26. Assistant text is full width; selecting text offers "Cite"; finished replies show copy, share, fork icons.
27. Tool rows are ~28px tall with an icon, label and chevron; a big group stops at 256px and scrolls inside with faded edges.
28. Code blocks have a language label, wrap toggle and copy; unwrapped lines scroll sideways.
29. Scrolled up, a 38.5px glass chevron-down button appears above the composer and scrolls to the end with a tick.
30. The composer is a glass pill, radius 27, 12px from the screen sides: + · field · provider logo ▾ · mic · 30px send circle.
31. Typing past one line expands it: text on top, controls (model name now visible) in a 52px row below, in ~220ms; it stops growing at 4 lines.
32. Return on the on-screen keyboard adds a new line; only the send button sends; the keyboard closes after sending.
33. With the keyboard up, the composer sits on it and the last message stays visible above it.
34. + opens a menu: Photo Library, Choose Files (no camera).
35. Running with an empty field: a red stop circle. With text: send, and long press offers Queue / Steer now / Restart turn.
36. "n queued" chip above the composer opens a 65% sheet.
37. An approval card sits above the composer (not in the feed): "APPROVAL NEEDED", 18px bold kind, the command, then full-width Allow once (blue), Allow session, Decline (red), each ≥44px.
38. While it is pending the placeholder reads "Send a message to decline and redirect the agent".
39. The list row for that thread shows the amber "Approval" status.
40. Terminal opens as a page with a solid header "Terminal", project subtitle, options menu; back returns to the chat unchanged.
41. With the keyboard up, the terminal shows a 53px key row: arrows, esc, ctrl, alt, tab, CLEAR, ~ | / -, then Paste and hide-keyboard.
42. Keyboard down: a round glass Show-keyboard button 16px from the bottom-right.
43. "Review changes" opens a page titled with the diff section, subtitle "+adds · −dels", and a Select-diff menu.
44. The folder button opens a sheet at ~60% with a grabber; dragging up makes it full height, down closes it.
45. Tapping the model control opens a full-height sheet: × left, "Thread settings", filter menu, ✓; "Find a model"; options then models by provider.
46. Every sheet has a grabber and closes by dragging down; none shows a back button at its root.
47. Every control is at least 44×44px; the prompt text is 16px, and focusing it does not zoom the page.
48. With Reduce Motion on, composer and panel animations are instant and scroll-to-end jumps.

**Not determined** (looked at, unclear): the native nav-bar and header-button pixel sizes, and the tab pill's exact height (native UIKit / `T3NativeControls` views, `WorkspaceTabDock.ios.tsx`); push and sheet durations, curves, backdrop dim and sheet corner radius on iOS (system defaults, not set in `route-options.ts`); whether the home list or thread feed shows a scroll-edge blur under the glass header beyond `scrollEdgeEffects` (`HomeScreen.tsx`); the exact swipe-secondary colour token for Snooze (tone resolved inside `thread-swipe-actions.tsx`, not traced); whether iOS Safari ever opens the web row menu (it is bound to `contextmenu`, which iOS does not reliably fire; not tested); the in-thread scroll position after leaving and returning (only "open at end" was found).
