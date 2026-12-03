# 17. Layout specification (from T3 Code's source)

What T3 Code's window looks like, where each part goes, how big it is, and how it behaves. Read from the source on 2026-12-02. Paths are relative to the T3 Code repository. Tailwind classes are given with their pixel value at the default 16px root. The phone app uses a **14px** root (`apps/mobile/metro.config.js`, `polyfills: { rem: 14 }`), so its classes are smaller. Build it with your own code, tokens and icons. Only the structure, sizes and behaviour carry over.

The reference screenshot (`.github/readme/hero.webp`) is a little older than the code. In two places they differ, and both are marked below: the icons in the search row, and line 3 of a row.

## 17.1 The frame (desktop)

```
┌──────────── sidebar ────────────┬──────────────── main column ─────────────────┬─ right panel ─┐
│ header 52px: [toggle] T3 Code   │ header 52px: project / title     [▤][▭][◨] │ (tabs, 540px) │
│ search row                      │ ┌ timeline lane, max 46rem ┐ [details card] │               │
│ list (scrolls)                  │ │                          │  280px, floats │               │
│ ...shelves at bottom            │ └ composer, max 46rem ─────┘                │               │
│ footer icons                    │ terminal drawer (bottom, 280px, optional)   │               │
└─────────────────────────────────┴─────────────────────────────────────────────┴───────────────┘
```

**Top bar height.** 52px (`--workspace-topbar-height`, `apps/web/src/index.css`). The sidebar header and the main header share it, so they line up as one bar. In the desktop shell with window-controls overlay it is `max(40px, titlebar-area-height)`.

**Sidebar** (`apps/web/src/components/threadSidebarWidth.ts`, `AppSidebarLayout.tsx`, `ui/sidebar.tsx`):
- Default width 256px (`16 * 16`). Minimum 208px (`13 * 16`), or the measured width of the brand text if that is wider. Maximum = window width − 640px, so the main column never gets narrower than 640px (`THREAD_MAIN_CONTENT_MIN_WIDTH = 40 * 16`).
- To resize, drag the rail on its right edge. The rail is a 16px-wide hit area (`w-4`) and shows a 2px line on hover (`after:w-[2px]`). Double-click the rail to reset to 256px. The width is saved under `chat_thread_sidebar_width` and the open/closed state under `chat_thread_sidebar_open`.
- Collapse: toggle with `mod+B` (`packages/shared/src/keybindings.ts`), or drag below 25% of the minimum (`SIDEBAR_COLLAPSE_DRAG_RATIO = 0.75`, `ui/sidebar.tsx`). It collapses fully off-canvas. No icon rail is left behind. Two things stay visible: the toggle button, fixed at the top-left 12px in (`--workspace-controls-left: 0.75rem`), and a restore handle on the left edge. The handle is fixed at `left-[8px]`, vertically centred, 16×64px (`w-[16px] h-16`). It appears when the pointer comes near, and you click or drag it to bring the sidebar back. Once the sidebar is collapsed, the main header pads its left side to clear the toggle (`workspaceTitlebar.ts`).
- Open/close animation: `--panel-animation-duration`. The default is **0ms**, meaning no animation; it is a user setting (`packages/contracts/src/settings.ts`, `DEFAULT_PANEL_ANIMATION_DURATION_MS = 0`).

**Main column.** The timeline lane and the composer share one maximum width, 46rem = 736px (`--chat-content-max-width`, `index.css`), centred. The lane's minimum width is 640px (`min-w-[40rem]`), and its inline padding is 12px, or 48px from 640px up (`ps-3 sm:ps-12`, the probe in `components/chat/ChatCanvas.tsx`). The header gutter is 12px, or 20px from 640px up (`--workspace-gutter`, `index.css`).

**Main header** (`components/chat/ChatHeader.tsx`, `WorkspaceBreadcrumb.tsx`, `chat/PanelLayoutControls.tsx`):
- Left side, a breadcrumb in `text-sm` (14px), font-medium, with an 8px gap (12px from 640px up): `[project favicon 14px][project name]  /  [parent thread title, sub-threads only]  /  [thread title ▾]`. The project part is muted. Clicking it starts a new thread in that project. The title is the current item. Clicking it opens the thread menu, and double-clicking renames it. A chevron (14px) fades in on hover. Long names truncate in the middle, and the parent title collapses first. The breadcrumb reserves 96px on the right (`pr-24`), or 40px while the right panel is open (`pr-10`).
- Right side, fixed top-right: three ghost toggles, size `sm`, 16px icons, 4px apart (`gap-1`):
  1. **Thread details** (square-menu icon, `mod+shift+B`): shows or hides the details card.
  2. **Terminal drawer** (panel-bottom icon, `mod+J`): shows or hides the bottom terminal.
  3. **Right panel** (panel-right icon, `mod+alt+B`): shows or hides the tabbed right panel. While the right panel is open, a **maximize** toggle (`mod+alt+E`) fades in beside them.

**Thread details card** (`--thread-details-panel-width: 17.5rem` = 280px, `index.css`; `chat/threadDetailsCardLayout.ts`). This is the floating card at the top right of the screenshot. It sits on the canvas, not in its own column: 12px from the top and right edges (`THREAD_DETAILS_CARD_GAP = 12`), at least 160px tall. Its rows, in order (`chat/threadDetailsItems.ts`): environment (machine) and worktree, Open in editor, project scripts, branch and PR, git actions, changes. Then servers, automations, lineage and side chats. Usage, context window and machine load are off by default. Rows are 32px tall, 13px text (`h-8 … text-[13px]`, `threadDetailsPanelStyles.ts`). The card stays inline only while `canvas width − 280 − 12 − 32 − lane padding ≥ 640`. When it no longer fits, it turns into a popover hanging from its toggle (`canvasStore.ts`, `detailsCardMode`).

**Right panel** (`components/chat/ChatRightPanel.tsx`, `hooks/usePreviewPanelInlineSize.ts`, `rightPanelStore.ts`):
- It holds tabs, each a kind of surface: browser preview, device, terminal, diff, files and file, pull request(s), issue, workflow run, and thread. Sub-agents, side chats and threads on linked machines open here as tabs by default (`docs/user/thread-sidebar.md`).
- Inline width: default 540px, minimum 360px. The maximum is the smaller of 70% of the window and (container − 360px). It is resizable and remembered.
- At ≤980px window width (`RIGHT_PANEL_INLINE_LAYOUT_MEDIA_QUERY`, `rightPanelLayout.ts`), unless maximized, it becomes a sheet from the right (`RightPanelSheet.tsx`): `w-[min(42vw,28rem)] min-w-80 max-w-[28rem]`, i.e. 320–448px. At ≤760px it becomes `w-[min(88vw,24rem)]`, at most 384px.

**What collapses at which width:**

| Window width | What changes | Source |
|---|---|---|
| < 768px (`max-width: 767px`) | The sidebar becomes a modal sheet from the left, `calc(100vw − 12px)` wide; its toggle moves into the sidebar header | `ui/sidebar.tsx` `SIDEBAR_MOBILE_QUERY`, `SIDEBAR_WIDTH_MOBILE` |
| < 640px (`max-sm`) | Title-bar buttons grow from 28px to 32px; gutters shrink 20px → 12px; lane padding 48px → 12px | `ui/sidebar.tsx`, `index.css` |
| ≤ 980px | The right panel becomes a sheet | `rightPanelLayout.ts` |
| measured, not a breakpoint | The details card turns into a popover (formula above); composer controls fold into an overflow menu when the footer is too narrow | `canvasStore.ts`, `chat/ComposerControlsBar.tsx` |
| height ≤ 28rem | The new-thread headline is hidden | `chat/DraftHeroProjectHeading.tsx` |

## 17.2 The sidebar, top to bottom

1. **Header** (52px, `sidebar/SidebarChrome.tsx`). It holds the brand mark in `text-sm` font-medium: "T3" in full colour and "Code" muted, 28px tall. In the desktop shell, back and forward arrow buttons follow (14px icons). The collapse toggle sits at the far left; on desktop it is the fixed button described in 17.1. An optional pill or backdrop names the environment the window is connected to.
2. **Search row** (fixed, does not scroll; group padding 8px; `sidebar/SidebarThreadHeader.tsx`):
   - A search field 32px tall (`h-8`) with rounded corners, padding `px-2`, a 16px search icon and the placeholder "Search" (14px, medium). It shows a background on hover and focus. A clear (×) button appears while you type. Results replace the list, Up/Down moves the highlight, Enter opens, Esc clears.
   - **Projects** button (28px, `size-7`). It shows a folder icon, or the favicon of the scoped project, or two overlapped favicons when several are scoped. It opens a 288px combobox (`w-[min(18rem,…)]`, `Sidebar.tsx`) with a search field, "Add project", "All projects", then one row per project. Each row has a favicon; a machine badge when projects span machines; and pin and settings buttons. Click scopes to that project; Shift-click adds or removes it.
   - **New thread** button (pen-on-square icon, 28px, `mod+N`). Shift-click starts in the current project.
   - *Screenshot differs:* it shows three icons (filter lines, folder-plus, pen). The current code has two: Projects (which holds "Add project") and New thread.
3. **List** (`Sidebar.tsx`). A scroll area with no visible scrollbar and a 12px fade at the edges (`ui/sidebar.tsx` `SidebarContent`, `--fade-size:0.75rem`). Group padding 8px. Top to bottom:
   - unsent **drafts** (warning-tinted rows);
   - **Pinned** cards;
   - **Active** cards;
   - **Working** shelf header (only with the Working section on);
   - **Snoozed** shelf header;
   - **Settled** shelf header.

   Pinned and Active have no visible headers. A thin labelled boundary ("Pinned", "Active") appears only while you drag. The three shelf headers have `mt-auto`, so when the list is short they stack at the bottom of the scroll area, as in the screenshot.
4. **Shelf header** (`ui/collapsible-section-header.tsx`): 32px (`h-8`), `text-xs` (12px) medium, muted. It shows the label, a muted count, and a 12px chevron that points right when collapsed and down when open. All three shelves start collapsed (`useLocalStorage(…, false)`). When opened, Settled lists 10 threads (`SETTLED_TAIL_INITIAL_COUNT`), and a "Show 25 more" row adds more (`SETTLED_TAIL_PAGE_COUNT`, a 36px row).
5. **Footer** (`SidebarChrome.tsx`; padding 8px sides and bottom, 4px top). It has a row of 32px icon buttons (`size-8`): **Settings**, **Pull requests** and **Issues** (each only if the environment supports it), and **Usage** (`mod+U`). Each opens a full page in the main area, and the footer then shows "← Back". To the right sit the 5-second Undo notice and an update pill. Warnings (machine load, provider or app updates) stack above the row.

**Sticky parts:** the header, the search row and the footer stay fixed; only the list scrolls.

## 17.3 A thread row, exactly

**Card row** (Pinned, Active and Working; `sidebar/SidebarThreadRow.tsx`). Each `li` has 2px padding above and below (`py-0.5`). The inner padding is 10px horizontal (`--sidebar-row-content-inset: 0.625rem`) and 8px vertical (`--sidebar-content-inset`). Corners are rounded (`rounded-md`), and the gap between items on a line is 6px (`gap-1.5`).

| Line | Height | Default contents (`packages/client-runtime/src/threadRowLayout.ts`) |
|---|---|---|
| 1 (top) | 20px (`h-5`) | project favicon 16px · project name `text-xs` 12px, muted · spacer · status slot (min 32px): relative time **or** status |
| 2 (middle) | 4px gap + 20px (`mt-1 h-5`) | title, `text-sm` 14px, font-medium, one line, truncated with an ellipsis |
| 3 (bottom) | 2px gap + min 16px (`mt-0.5 min-h-4`) | **environment**: machine icon 14px + machine label, `text-xs`, muted · spacer · running terminals · running subagents (bot icon + n) · PR badge · linked issues · provider (agent) logo |

- **Heights** (`sidebarCardHeightRem`): 16 + 20 + 24 + 18 = **78px**, so rows repeat every 82px. When line 3 has nothing to show it folds, giving 60px. A line that would hold only the provider logo and spacers folds away, and the logo moves to the title line.
- **Branch.** In the default layout the branch is *hidden* from the row (`hidden: ["branch:wide"]`); it shows in the hover card. *Screenshot differs:* it has the layout rearranged so line 3 shows a worktree icon and the branch. Users can rearrange the row: every item can go on any line or be hidden; the environment and branch items can be "wide" (icon + name) or "compact" (icon only, name in a tooltip); and the title can "truncate" or "wrap" to 2 lines (`line-clamp-2`).
- **Truncation.** Text items share a crowded line evenly (`min-w-0 basis-0 grow-[100]`, `sidebar/sidebarRowLayout.ts`). The title always keeps at least 48px (`min-w-12`). Branch names truncate in the middle. Line 1 is clipped, so the status slot can never be pushed out.
- **States** (`rowSurfaceClassName`):
  - *open thread*: `bg-sidebar-row-active`;
  - *multi-selected*: `bg-sidebar-row-selected`;
  - *hover*: `bg-sidebar-row-hover`;
  - *unsent draft*: warning tint at 4% (8% on hover) and a pen icon;
  - *keyboard focus*: 2px inset ring;
  - *file dragged over*: 1px primary ring.
- **Hover reveals** (in the status slot, which hides the time): a **Snooze** button (clock icon), a **Settle** button (check icon + "Settle"), and an × to discard a draft. After a short hover, a hover card shows the details: project, machine, branch, worktree path, model, terminals and warnings.
- **Status** replaces the time in the slot: a 16px icon + a label in font-medium (`SidebarThreadRow.tsx` lines ~896–969). In priority order:

| Status | Icon | Colour token | Extra |
|---|---|---|---|
| Connecting / Reconnecting / Offline | unplug | muted | overrides the rest |
| Approval (needs approval) | shield-question | warning | |
| Input (needs input) | message-circle-question | indigo-600 / dark indigo-300 | |
| Request (a guest is waiting) | user-round | guest | |
| Setting up / Working / Goal | circle-dashed | info | elapsed time after the label |
| Waiting (on a child thread) | circle-dot-dashed | muted | time waited |
| Limited (usage limit) | circle-alert | warning | |
| Failed | circle-alert | error | only until opened, then it reverts to the time |
| Woke (from snooze) | alarm-clock | warning | click to dismiss |
| Done (unread) | circle-check | success | |
| none | | | relative time, e.g. "24m", "2h", "1d" (tabular numbers) |

- **Unread rule** (`Sidebar.logic.ts` `hasUnseenCompletion`): the latest run completed after your last visit, and was not interrupted or cancelled. Unread shows as "Done".
- **Receding** (`shouldRecedeSidebarThread`). The open, selected, Input and Request rows never recede. Working, Setting up and Waiting rows recede, and so do Ready and Approval rows that are read and not woken.
  - A receded row: text in `sidebar-muted-foreground` at 75%; title in font-normal at 75% (`text-foreground/75`); full colour comes back on hover.
  - Receded Working and Setting up rows also drop to **opacity 70%** (`opacity-70`), back to 100% on hover or focus.
  - Slim rows: the project icon sits at **40% opacity, greyscale**, coloured on hover.
- **Slim row** (Snoozed and Settled shelves): one line, 36px (`h-9`), padding `px-2.5`, gap 10px. It holds the favicon, the title, then the time or status slot.
- **Jump numbers.** Hold the modifier key for 200ms (`THREAD_JUMP_HINT_SHOW_DELAY_MS`) and the first 9 rows show a key badge (`mod+1` … `mod+9`) in place of the status slot. Desktop only.
- **Keyboard** (`lib/sidebarTree.ts`):
  - Up/Down move focus without opening, and Home/End jump to the ends.
  - Right/Left expand or collapse a folder, or move to its parent.
  - Enter or Space opens the row. F2 renames. The context-menu key or Shift+F10 opens the menu.
  - `mod+shift+[` / `]` go to the previous or next thread. `mod+shift+S` settles, `mod+shift+P` pins.
- **Mouse.** Cmd/Ctrl-click toggles a row in the selection, and Shift-click selects a range. The menu for a selection offers Settle (n), Snooze (n), Mark unread (n) and Delete (n).
- **Context menu, one thread** (`threadActionMenu.logic.ts`), in this order:
  1. Find in thread
  2. New thread on ‹branch›
  3. Pin / Unpin
  4. Settle / Un-settle
  5. Snooze ▸ (presets, Custom…) / Wake
  6. Rename
  7. Regenerate title
  8. Mark unread
  9. Share with guest
  10. Continue on another machine…
  11. Show all projects
  12. Turn into project
  13. Auto-settle behavior ▸
  14. Copy ▸ (Path, Branch, Thread, Thread ID)
  15. Project settings
  16. Archive
  17. Delete
- **Drag.** Rows drag between Pinned, Active and Settled, or out of Snoozed to wake them.
  - The dragged row lifts (`shadow-lg`, active background).
  - Its status slot shows the destination as a badge (Pin, Unpin, Settle, Un-settle or Wake): 20px tall, `text-2xs` (11px), primary border.
  - Pressing on Settle and dragging up or down settles a whole range of rows.
  - Dropping files on a row opens that thread and attaches the files.
  - Swipe gestures are on the phone only (17.6).

## 17.4 Grouping and order

- **Flat by default.** One list mixes every project, and each row names its own project. The Projects button filters it to one or more projects.
- **Optional folders** (Labs → "Boring sidebar (group by project)"). Active threads go into collapsible project folders; Pinned stays above them, Snoozed and Settled below.
  - A folder header is 32px: favicon, name in `text-sm`, a count, and a status dot for hidden urgent threads (`SidebarProjectFolderHeader.tsx`).
  - A folder shows 6 threads (`FOLDER_PREVIEW_COUNT`), then "Show N more".
  - Folder rows are 36px slim rows indented 36px (`ps-9`).
  - In folder mode the Working section and drag-reordering are off.
- **Same project on several machines.** Projects group by repository by default (`"repository"`; other options: by repository path, or keep separate; `sidebarProjectGrouping.ts`). The same repo on two machines is one project group. When groups span machines, the project picker shows a machine badge ("On …" / "Also on …", `ProjectEnvironmentBadge.tsx`).
- **Order** (`packages/client-runtime/src/state/threadSort.ts`):
  - *Active* follows a manual order key. Threads nobody has arranged sort newest first by max(created, un-settled), ahead of arranged ones. With the Working section on, Active instead sorts by most recent return.
  - *Pinned* follows its own manual order.
  - *Settled* sorts newest first by settled time, falling back to last activity.
  - The row's time is the latest of: user message, run requested, run started, run completed.
- **Working section** (beta, on by default). Unpinned threads that are running fall into a collapsed "Working" shelf. They return to the top of Active when they finish, fail or need input.
- **Sub-threads do not nest.** Sub-agents and side chats are hidden from the sidebar (`filterSidebarV2VisibleThreads`). The parent row shows a running-subagent count, and the parent row stays highlighted while a child is open. Children open as right-panel tabs.
- **Adding projects.** Through "Add project" in the Projects combobox (it opens the command palette's add-project flow), or by dropping a folder on the sidebar (`SidebarFolderDrop.tsx`).
- **Settled** means "done for now". You settle a thread by hand, or the environment settles it automatically after 7 days of inactivity or when its linked PR merges or closes. Pending work or a pending question blocks automatic settling. A settled thread stays searchable, and any new message makes it active again (`docs/user/thread-sidebar.md`). Snoozed threads are hidden until a wake time, and wake early on approvals, questions, errors or new messages.

## 17.5 The main area

- **Header:** the 52px bar from 17.1.
- **Timeline:** the 736px lane, centred, scrolling under the composer. User messages are right-aligned bubbles, at most 80% of the lane wide, with `rounded-2xl` 16px corners (`chat/TimelineUserMessageRow.tsx`). Assistant text uses the full lane width.
- **Composer** (`chat/ChatComposer.tsx`, `chat/ComposerSurface.tsx`). It floats at the bottom of the canvas over the timeline, with the same 736px maximum width.
  - The card: `rounded-2xl` (16px), a glass surface (12px blur, 16px in dark mode), and a 1px outline.
  - The editor: at least 2 lines + 8px, at most 208px (`max-h-52`) before it scrolls, relaxed line height. Placeholder: "Ask anything. @ files, $ skills, / commands" (`composerPlaceholder.ts`).
  - The footer row (`px-2 pb-2`), left to right:
    1. **attach** (paperclip);
    2. flexible space;
    3. **model picker**: provider logo + model name + effort, e.g. "Opus 5.5 Medium". Model and effort share one trigger, and mode/permissions sit in the picker's footer;
    4. **access-mode** block, which folds into an overflow menu when space runs out;
    5. **mic** (dictation);
    6. **send**: a round button, 36px (32px from 640px up). While running it becomes **stop**: a round destructive-red button, 32px (`ComposerPrimaryActions.tsx`).
  - Under the card, a context strip shows environment, worktree and branch (`ComposerSurface.ContextStrip`).
  - When an approval is pending, the placeholder changes to "Send a message to decline and redirect the agent".
- **Empty new thread** (`chat/DraftHeroHeadline.tsx`, `DraftHeroProjectHeading.tsx`). A centred headline in `text-2xl` (24px), or `sm:text-3xl` (30px) from 640px up, font-normal: "What should we build in ‹project›?", where the project name is a picker. Without a project it reads "What should we work on?". With no projects yet, "Add a project to start". The composer sits under the headline, and after the first send it slides down to the bottom position (`useDraftHeroLayoutTransition.ts`).

## 17.6 Phone layout (`apps/mobile`)

- **Width classes** (`apps/mobile/src/lib/layout.ts`):

| Class | When | Layout |
|---|---|---|
| compact | width < 600 or height < 600 | the thread list is the root; pages push over it |
| medium | 600–719 | the sidebar floats over the content (Android only; iOS stays compact) |
| expanded | ≥ 720 | the sidebar sits beside the content |

In expanded, the sidebar column is 280–380px and the chat content is at most 960px. A files inspector pane (at least 260px) is offered only in split view at ≥ 820px width.
- **Home = the thread list.** It is the "Chats" tab of a bottom tab bar with Chats, PRs, Issues, Workflows and Usage (`features/layout/workspace/navigation-tabs.ts`).
  - Header items: a filter menu with **Environment** (All environments, or one machine) and **Project** (All projects, or one), plus Settings. On Android, a floating button starts a new thread.
  - Rows (`features/threads/thread-list-v2-items.tsx`, `thread-list-v2-row-appearance.ts`): padding `px-5 py-2.5`, with dividers between rows. Default row layout (`MOBILE_DEFAULT_STORED_LAYOUT`): line 1 has the project icon, the title (wraps) and the time; line 2 has the machine ("environment") · spacer · PR · provider.
  - Receded rows (working or waiting, not selected) draw at **opacity 0.55**.
  - Swipe left: the primary action is Settle (Un-settle in Settled, Wake when snoozed, Archive if settling is unsupported), and a full swipe triggers it. The secondary action is Snooze. A long press opens the menu.
- **Thread screen header** (`features/threads/ThreadHeader.tsx`, `ThreadRouteScreen.tsx`):
  - Back chevron, then the title in bold, truncated.
  - Subtitle: **"‹project› · ‹machine label›"**, with "Subagent of …" or "From …" appended when relevant. A connection or sync status label replaces the subtitle while it applies.
  - Action icons; the screenshot shows terminal, git, folder:
    - **Terminal** menu: project scripts, open terminal sessions, "Open new terminal".
    - **Git** menu: branch and status, a quick action (commit, push or PR), "Review changes", "Merge back to source", and "More…" (opens the git inspector).
    - **Files** (folder icon): opens or closes the files inspector.
  - In split view a compose (new thread) button is added.
- **Panels become pages or panes.** These open as pushed full-screen pages: the terminal (`…/terminal`, solid header), review/diff (`…/review`), and browser and devices (immersive, full screen) (`apps/mobile/src/Stack.tsx`). Files open in an inspector pane on wide screens, otherwise as a page. Linked threads open in the inspector where it exists, otherwise full screen.
- **Phone composer** (`features/threads/ThreadComposer.tsx`, screenshot): a pill holding [+ attach] [placeholder] [provider logo ▾ = model control] [send, or a red stop square]. The prompt font is at least 16px so iOS does not zoom (`--font-size-prompt-touch`, web `index.css`).
- **Approval card** (`features/threads/PendingApprovalCard.tsx`). It sits in the feed above the composer, with 20px corners, a border, an alt-card background and `p-4`.
  - "APPROVAL NEEDED": `text-2xs`, uppercase, 1.1px letter spacing.
  - The tool or request name in bold `text-lg`, then the command or detail.
  - Three full-width stacked buttons: **Allow once** (primary), **Allow session** (secondary), **Decline** (danger).

## 17.7 Terminal, diff and other panels

- **Opening a terminal (desktop):** use the header's terminal toggle or `mod+J`. A terminal can also be a right-panel tab (surface kind `terminal`).
- **Where it goes:** a **drawer at the bottom of the main column**, under the timeline and composer, so it does not reach under the sidebar or the right panel (`ChatView.tsx` renders `ChatTerminalDrawers` inside the main column, before `ChatRightPanel`).
- **Size** (`ThreadTerminalDrawer.tsx`, `types.ts`): 280px by default (`DEFAULT_THREAD_TERMINAL_HEIGHT`), at least 180px, at most 75% of the window height.
- **Resizing:** drag the top edge, a 6px handle (`h-1.5`, 16px on touch). The height is saved per thread in a persisted store (`terminalUiStateStore.ts`, `terminalHeight`).
- **Several terminals:** split side by side (`mod+D` while the terminal has focus) or stacked (`mod+shift+D`); new is `mod+N` and close is `mod+W`, both while focused. With one terminal, a small floating toolbar sits at the top right (split, split vertical, new, delete). With more than one, a 144px list column appears on the right (`w-36`) with a 22px toolbar.
- **Diff:** `mod+D` (when the terminal is not focused) opens the diff, a right-panel tab. The details card's "Changes" row and the timeline's "Open diff" link open it too.
- **Phone:** the terminal is a full-screen pushed page (17.6), and so is review/diff.
- **Right-panel width:** it follows a drag every frame and is remembered (17.1). On narrow windows it is a sheet.

## 17.8 What is NOT in T3 that a multi-machine tool needs

Correction to the premise: **T3 already shows the machine.** Its row item "environment" is a machine-kind icon (server, cloud, linux, desktop, laptop, mac-mini, mac-studio; `EnvironmentMachineIcon.tsx`) plus the machine's label. In the default desktop layout it sits at the start of **line 3**, and it leads line 2 on the phone. The machine also appears as:
- the first row of the details card;
- the composer's context strip;
- the phone thread subtitle ("project · machine");
- the phone list filter (Environment);
- badges in the project picker.

Projects with the same repository on several machines merge into one group, and "Continue on another machine…" moves a thread between machines. What a multi-machine tool must still decide is **where the machine sits relative to the branch**, because T3 hides the branch by default to make room. Two placements that fit the row's three-line structure (not decided here):

- **A. Machine on line 3, branch in the hover card (T3's default).** Line 3 reads `[machine icon 14px] machine-label · spacer · PR · agent logo`. Line 1 keeps project + time. The branch shows only on hover, and optionally as a compact branch icon on line 3. The machine is always readable, at the cost of not seeing the branch at a glance.
- **B. Compact machine on line 1, branch on line 3 (the screenshot's look).** Line 1 reads `[project icon][project name][machine icon, label in tooltip] · spacer · time`. Line 3 reads `[worktree icon] branch · spacer · agent logo`. The branch is always visible, and the machine is an icon whose kind tells machines apart; the label appears on hover.

Either way: keep the machine in the details card's first row and in the phone header subtitle, and offer a machine filter beside the project filter.

## 17.9 Build checklist (each item checkable on a screenshot)

1. The top bar is 52px tall across both the sidebar and the main column, with no seam in height.
2. The sidebar is 256px wide by default, resizes between 208px and (window − 640px), and double-clicking its edge resets it.
3. A collapsed sidebar leaves no rail. Only a 28px toggle at the top-left and an edge handle (16×64px, near the left edge) remain.
4. Below 768px the sidebar opens as an overlay sheet `100vw − 12px` wide.
5. The sidebar header shows a toggle and the app name; the name's second word is muted.
6. The search row: a 32px search field, then a 28px Projects button, then a 28px New-thread button.
7. Only the list scrolls; the header, search row and footer stay put. There is no visible scrollbar, and the list edges fade over 12px.
8. Pinned and Active have no headers. Working, Snoozed and Settled shelf headers (32px, 12px text, count, chevron) sit at the bottom of the list when it is short, and start collapsed.
9. The footer is a row of 32px icon buttons: Settings, Pull requests, Issues, Usage.
10. A card row is three lines, 78px tall (82px pitch with 2px above and below): line 1 = favicon 16px + project name 12px + time or status at the right edge; line 2 = title 14px medium, one line, ellipsis; line 3 = machine icon + label 12px, then PR, terminals and the agent logo at the right.
11. A row with nothing for line 3 is 60px.
12. The status replaces the time: a 16px icon + a bold label, coloured warning (Approval), indigo (Input), info + elapsed time (Working), error (Failed), success (Done = unread), muted (Offline).
13. Read rows and working rows recede: text at 75%, title not bold, and working rows at 70% opacity. All of it returns to full on hover.
14. On hover the time disappears, and Snooze (clock) and "✓ Settle" appear in its place.
15. Holding the modifier for 200ms shows 1–9 key badges on the first nine rows.
16. The open thread's row has the active background. Selected rows have a second background; hover has a third.
17. Snoozed and Settled rows are single 36px lines with a 40% greyscale favicon.
18. The main header shows `favicon project / title ▾` in 14px on the left, and three 16px-icon toggles at the top right (details, terminal, right panel).
19. The timeline and composer share one centred column, at most 736px wide; user bubbles are right-aligned and at most 80% of it.
20. The composer is a 16px-radius card: at least 2 lines tall, growing to 208px before it scrolls. Its footer, left to right: attach … model-and-effort, mode, mic, round send. Send becomes a round red stop while running.
21. The details card is 280px wide, floats 12px from the top-right of the canvas, and turns into a popover when the lane would drop below 640px.
22. The right panel opens beside everything at 540px (360px minimum) and becomes a 320–448px sheet at ≤980px.
23. The terminal drawer opens at the bottom of the main column only, 280px tall (180px to 75% of the window), with a 6px drag edge; its height is remembered per thread.
24. A new empty thread shows a centred 24–30px headline "What should we build in ‹project›?" with the composer under it.
25. Phone: home is the thread list (a tab bar with Chats first); rows are two lines with the machine on line 2; working rows draw at 55% opacity; swiping left settles or snoozes.
26. Phone thread header: back, bold title, subtitle "project · machine", and terminal, git and files icons. Terminal and diff open as full-screen pages.
27. Phone approval card: 20px radius; "APPROVAL NEEDED" in small caps; three full-width buttons, Allow once (primary), Allow session, Decline (red).

**Not determined:**
- the exact pixel sizes of the phone composer and header icons (native components; not read);
- the hover-card delay (`ThreadHoverCardTrigger` not opened);
- the left-to-right order of the phone header icons (the screenshot order is used);
- which settings page holds the row-layout editor.
