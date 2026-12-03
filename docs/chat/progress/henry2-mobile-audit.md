# Phone audit: what on a phone still comes from the old Papaya (chat on)

Henry2, 2026-12-03, on `chat-ui-8` from `chat-ui-7` (34438ec). Step 1 of the phone work: an inventory before building to [18-mobile.md](../18-mobile.md).

## How this was captured

- `web/tests/chat/mobile-audit.spec.js` drives the page at **390×844** and **360×780**, touch and mobile, device pixel ratio 2, against the stand-in hub (`live-hub.js`). The configuration is the owner's shipping one: chat on, `linkedTerminal` off, `deleteThread` off.
- On each screen it records which elements of the old page are on screen (`#tabbar`, `#ambient`, `#toasts`, `#empty-state`, `#resumable`, `#dock`, `#keypad`, `#mic`, `[data-modal]`, …) with their boxes.
- Screenshots are in [mobile-audit/](mobile-audit/), at 1× (390 px wide; a few at 360 px).
- Every name, host and address in them is stand-in data.

**Limits:**
- Chromium cannot emulate iOS safe areas (`env(safe-area-inset-*)` is 0 here), the on-screen keyboard, or a home-screen launch. Those items are judged from the code and named as such.
- "Keyboard up" is approximated by shrinking the layout viewport by 300 px, which is what `interactive-widget=resizes-content` does on Android. iOS ignores that, and `keypad.js` does the same job there from `visualViewport`.
- Under emulation with DPR 2 the terminal renders blank (the headless WebGL issue seen in the walk). The terminal screenshots show the chrome around it, not its text.

Each item has the screen, what it is, where it comes from, and a proposal: **remove**, **replace** (with T3's equivalent, citing 18-mobile), or **keep** (with the reason). The 33 items are numbered for reference in the build.

---

## A. Every screen

**A1. The old page flashes at every launch (about 0.7 s).** *Screens:* [00-load-150ms](mobile-audit/00-load-150ms-390.png), [00-load-350ms](mobile-audit/00-load-350ms-390.png), [00-load-700ms](mobile-audit/00-load-700ms-390.png), [01-home-360](mobile-audit/01-home-360.png).
- *What:* before the list appears, the whole old Papaya shows: the glass top bar (attach, +, ⋯), "Open a terminal" with the big orange +, and the bottom keys dock with the round mic. Then the list slides in under the still-visible top bar. Then a "Loading…" layer fades.
- *Where:* the static markup in `web/index.html` (`#tabbar`, `#empty-state`, `#dock`) is visible until `initChat()` in `main.js` has fetched `/api/capabilities`, dynamically imported `chat/live.js`, and set `body[data-nav=side]` (`live.js` line ~260).
- *Proposal:* **remove.** Decide chat mode before the first paint: an inline boot script reads a flag kept from the last load (`papaya.chat.on` in localStorage, corrected when capabilities arrive) and sets `data-nav`. The old chrome is hidden by CSS from frame one. Until the list has loaded, show T3's launch state, the brand title plus "Loading threads" (18.2 empty states), not the terminal empty state.

**A2. The page is an inset glass card on a warm glow.** *Screens:* all; see the rounded corners and dark margin in [01-home](mobile-audit/01-home-390.png) and [05-chat-approval](mobile-audit/05-chat-approval-390.png).
- *What:* `#ambient` paints an orange glow behind everything. The list and the chat sit in a rounded `lg-surface` card with 8 px gutters.
- *Where:* `glass.css` (`#ambient`, `.lg-surface`, `--lg-gutter`), `index.html`.
- *Proposal:* **remove on a phone in chat mode.** T3's phone screens are full-bleed on the screen colour, with a glass header and the glass tab bar floating over the content (18.1, 18.2). No glow, no inset card.

**A3. Theme "living scenes".** *Screen:* [14-themes](mobile-audit/14-themes-390.png).
- *What:* animated backdrops (Koi Pond, Honu Lagoon, Night Reef) drawn behind the glass when chosen (`html[data-backdrop='on']`).
- *Where:* `themes.js`, `themepicker.js`, `glass.css` (lines ~424, ~613).
- *Proposal:* **replace in chat mode.** T3 has Settings → Appearance (light/dark/system) only. Colour themes stay as our tokens, and scenes are not drawn behind the chat list or a chat. A scene behind a terminal can stay, since terminals are where they came from. This is the owner's call, flagged in the last section.

**A4. The old toasts float over everything.** *Screens:* [05](mobile-audit/05-chat-approval-390.png), [06](mobile-audit/06-composer-draft-390.png), [07](mobile-audit/07-composer-keyboard-up-390.png), [04](mobile-audit/04-home-with-terminal-390.png), [16](mobile-audit/16-offline-in-chat-390.png), [17](mobile-audit/17-offline-home-390.png).
- *What:*
  - "Reconnect" (a terminal session went stale) sits bottom-centre over the composer's model control and over the list's footer. In the audit it covered Team and Themes so they could not be tapped: the spec had to open them before it opened a terminal.
  - "Can't reach Papaya — check that Tailscale is connected on this device", a large red pill.
  - The status-text notices.
  - The clipboard "Copy" toast.
  - The upload progress bar.
- *Where:* `index.html` `#toasts` (`#offline-banner`, `#status-text`, `#reconnect`, `#clipboard-pending`, `#upload-progress`), driven by `main.js` (`notice()`, `reconnectBtn` ~786) and `connectivity.js`.
- *Proposal:* **remove the toast layer on a phone in chat mode, and give each message its T3 place:**
  - offline → the home title becomes "wifi-slash Offline" (18.2), and the chat subtitle becomes "Reconnecting…" (18.4);
  - a stale terminal → its row in Terminals and the terminal page itself;
  - action results → one bottom toast with Undo (18.2, `ThreadUndoNotice`);
  - clipboard and upload → the terminal page only.

**A5. Three or four offline messages at once in a chat.** *Screen:* [16-offline-in-chat](mobile-audit/16-offline-in-chat-390.png).
- *What:* the header says "· not live". Under it, "Papaya is not reachable. Showing what arrived before." Above the composer, "Not connected. Sending works again once it is." Then the red toast, and "Reconnect".
- *Where:* `ChatHeader.jsx` (stale), `ChatThread`/`Timeline` stale line, `Composer.jsx` banners, plus A4.
- *Proposal:* **replace with one place:** the header subtitle reads "Reconnecting…" or "Offline", and Send is disabled with the same words as its tooltip (18.4). The list's rows read Offline (they already do). The red toast and Reconnect go (A4).

**A6. Status bar and safe areas (code reading).**
- *What:*
  - `apple-mobile-web-app-status-bar-style=black`: the status bar is a black strip, and our content starts below it.
  - The chat header, the list header and the sheets use no `env(safe-area-inset-top|left|right)`. Only the composer (bottom), the old glass bars and the setup wizard do.
- *Where:* `index.html` meta; `chat.css`, `composer.css`, `glass.css`.
- *Proposal:* **replace:**
  - use `black-translucent`;
  - give every page header `padding-top: env(safe-area-inset-top)` (T3's glass header runs under the status bar, 18.1);
  - give full-bleed rows left and right insets for landscape;
  - give the list bottom clearance = tab bar + safe area (18.9).

  *Needs a real iPhone check* (this cannot be emulated here).

**A7. Tab title "(1) Papaya".**
- *What:* the count of chats needing the person, in `document.title`.
- *Where:* `PageSidebar.jsx` ~353, `tabs.js` ~332.
- *Proposal:* **keep.** It is invisible in a home-screen app and harmless. It is useful on desktop and could later become the app badge.

**A8. Zoom, pull-to-refresh, double-tap.**
- *What:*
  - The viewport is `width=device-width, initial-scale=1, viewport-fit=cover, interactive-widget=resizes-content` (the same as T3 web). There is no `maximum-scale`, so pinch zoom works, as it does in T3 web.
  - `body` is `overflow-hidden`, and the lists use `overscroll-behavior: contain`, so there is no page bounce and no pull-to-refresh. T3 has none on its thread list either (18.2).
- *Proposal:* **keep.** Add `touch-action: manipulation` on buttons, to drop double-tap-zoom on fast repeated taps (send, swipe buttons).

## B. Home: the chat list

**B1. The header "Papaya" with the sidebar toggle.** *Screen:* [01-home](mobile-audit/01-home-390.png).
- *What:* the desktop sidebar's header, whose square icon collapses the sidebar (Ctrl+B). That means nothing on a phone, and tapping it hides the only navigation.
- *Where:* `PageSidebar.jsx` (`nav-head`, `onToggle`), `frame.js`.
- *Proposal:* **replace** with T3's home header: the title (our brand), which becomes the connection state when connecting or offline, and a trailing **search** button that expands into the field (18.2). No toggle.

**B2. The search row with the pen (new chat) at its right.**
- *Where:* `PageSidebar.jsx` (`nav-search-row`).
- *Proposal:* **replace:** search moves into the header (B1), and **Compose** becomes the round button beside the bottom tab bar (18.2, Henry's point 1).

**B3. Three-line desktop cards with an always-visible ⋯.** *Screens:* [01](mobile-audit/01-home-390.png), [10](mobile-audit/10-home-working-shelf-390.png).
- *What:*
  - line 1 is the project badge and name, plus time or status;
  - line 2 is the title (one line, ellipsised);
  - line 3 is the machine and the green ✳ agent glyph;
  - a ⋯ button on every row (my chat-ui-7 gave it 44 px of its own).
- *Where:* `PageSidebar.jsx` (`ChatRow`), `RowActions.jsx`, `navModel.js`, `chat.css` (`.nav-card`).
- *Proposal:* **replace** with T3's phone row (18.2):
  - full-bleed, padding 17.5 × 8.75, a hairline divider inset 17.5;
  - line 1: a 20 px project badge, then the title at 16/23 medium **wrapping to 2 lines**, then time or status at 13;
  - line 2: indented 28, the machine icon and name at 13, then the provider glyph at the right;
  - the project name hidden, its badge only;
  - working rows recede to 0.55 with a regular-weight title.

  **Remove the ⋯.** Long-press opens the menu and swipe does the rest (B6, B7).

**B4. The desktop shelves, with Terminals inside the chat list.** *Screens:* [04](mobile-audit/04-home-with-terminal-390.png), [10](mobile-audit/10-home-working-shelf-390.png).
- *What:* "Terminals 1 ⌄ / New terminal", "Working 1 ›", "Settled 1 ›" as desktop sidebar shelves, with a count at the right.
- *Proposal:*
  - **replace** Working and Settled with T3's shelf headers: a 13 pt muted label, a 1 px rule, and a 10 pt chevron; "Settled (n)"; 10 shown, then "Show more" (18.2);
  - **move** Terminals to its own **Terminals tab** (Henry's tab set: Chats, Terminals, Settings + Compose), with "New terminal" there.

**B5. The footer links "Machines Devices Team Themes".** *Screens:* [01](mobile-audit/01-home-390.png), [18](mobile-audit/18-empty-390.png).
- *What:* the old top bar's More menu moved into the sidebar foot.
- *Where:* `main.js` `sideMenu()`, `PageSidebar.jsx` (`nav-foot`).
- *Proposal:* **replace** with the **Settings tab** (gear). Its list holds Machines, Devices, Team, Appearance (themes) and Add to Home Screen as rows, and each row **pushes a page** (18.1, 18.8). See F1–F4.

**B6. The row menu is a desktop popover at the ⋯.** *Screen:* [09-row-menu](mobile-audit/09-row-menu-390.png).
- *What:* Rename, Settle, Mark unread (Terminal and Delete are off in this release), in a small dark box under the ⋯.
- *Where:* `RowActions.jsx`.
- *Proposal:* **replace** with **long-press** (500 ms, already supported) opening an iOS-style context menu: the row lifted over a blurred backdrop, with the menu under it (18.2, 18.8). Same items, ordered as T3: Settle, then More ▸ (Rename, Mark unread). The ⋯ trigger goes (B3).

**B7. The swipe shows one narrow "Settle" button over the row's text.** *Screen:* the re-walk's `rw-p-05-swipe` (real hub); the same with the stand-in.
- *What:* a plain button laid over the right of the row, with no full-swipe commit and no haptic. The result is a one-line notice above the footer ("Settled “…”. Undo").
- *Where:* `RowActions.jsx` (`nav-swipe`), `PageSidebar.jsx` (`nav-notice`).
- *Proposal:* **replace** with T3's trailing actions (18.2):
  - a 58 px slot with a 36 px circle and an 11 pt label: Settle (Un-settle in Settled);
  - no Snooze (we have none; Henry's point 3);
  - reveal at 42 %;
  - full swipe past max(actions + 44, 58 % of the row) commits, with `navigator.vibrate` where it exists (not on iOS);
  - the row slides out in 220 ms and collapses in 180 ms;
  - a **bottom Undo toast for 5 s**;
  - one row open at a time, closed on scroll.

**B8. The empty state is our own sentence, with the old empty state behind it.** *Screen:* [18-empty](mobile-audit/18-empty-390.png).
- *What:*
  - "No chats yet. Start one with the pen above.", with "Terminals 0 / New terminal" and the footer under it.
  - Behind the list, the old `#empty-state` is still laid out: "Start a chat · Pick a machine and go…" with the **"Still running · Resume all"** panel listing detached tmux workspaces (B9). The inventory reports both at 8,0 374×836, and the load flash shows them.
- *Proposal:* **replace** with T3's centred empty state (max 430 wide, padding 32): "No chats yet" plus a short line, with the Compose button doing the rest (18.2). **Remove** `#empty-state` in chat mode on a phone.

**B9. "Still running · Resume all" (the tmux restore panel).**
- *What:* old Papaya's list of tmux workspaces that outlived the page (from `/api/resumable`), with Resume buttons.
- *Where:* `index.html` `#resumable`, `main.js` ~187.
- *Proposal:* **move, don't lose it.** It is real function, since the owner has many workspaces. It becomes a "Detached" section at the top of the **Terminals tab**, with one row per workspace and a Resume action. "Resume all" becomes a header button there.

**B10. The fading "Loading…" layer.** *Screen:* [01-home-360](mobile-audit/01-home-360.png).
- *What:* a "Loading…" paragraph and a crossfade while the shell arrives.
- *Proposal:* **replace** with T3's loading state: "Loading threads" with a spinner (18.2). No crossfade.

## C. Starting things

**C1. A new chat titled "New chat · 10:00 PM".** *Screen:* [15-new-chat](mobile-audit/15-new-chat-390.png).
- *What:* with one usable machine, + starts a chat at once. The header reads "New chat · 10:00 PM" with "~" as its subtitle, and the empty chat asks "What should we work on?" with "~" under it.
- *Proposal:* **replace** with T3's draft page (18.3):
  - header "New thread"-style ("New chat"), no subtitle;
  - a centred hero at 26 pt: "What should we build in **‹folder›**?";
  - the folder tappable, and the machine control (Connected/Offline) under it;
  - below 380 px of free height, those two become chips above the composer.

  The hub's titles-from-first-message already replace the time once the first message is sent.

**C2. The several-machines picker.**
- *What:* our "Chat on which machine?" overlay (`NewThread.jsx`, `data-modal="new-chat"`). Not reached in this run, because one machine was usable.
- *Proposal:* **replace** with T3's "Choose project" pattern as a pushed page "Choose machine": search, one row per machine with its state, the not-usable machines last with their reason and "Open terminal" (18.3).

**C3. "New session": the old terminal dialog.** *Screen:* [02-new-terminal-dialog](mobile-audit/02-new-terminal-dialog-390.png).
- *What:* the centred glass modal "New session · Host [select] · connects as dev · Name (optional) · Cancel / Connect" over a blurred page.
- *Where:* `modal.js` (`data-modal="new-session"`), `main.js` `newTerminal()`.
- *Proposal:* **replace** with a **sheet** (0.55, grabber): one row per machine (name, state, account), where tapping a row opens the terminal page at once. Naming moves to the terminal's Rename. T3 opens terminals from a menu and pushes the terminal page (18.7, 18.8).

## D. A chat

**D1. The header.** *Screen:* [05-chat-approval](mobile-audit/05-chat-approval-390.png).
- *What:* a plain bar with a back chevron, the title, the subtitle "devbox · ~/projects/harbor-api", and a coloured status dot at the right.
- *Proposal:* **replace** with T3's (18.4, Henry's point 4):
  - a glass header under the status bar;
  - Back in its own glass circle;
  - title bold, one line;
  - subtitle **"‹folder› · ‹machine›"** (ours is machine first today);
  - transient states replace the subtitle ("Reconnecting…", "Loading messages…");
  - right: one glass capsule holding the terminal icon only when `linkedTerminal`, else nothing.

  **Remove the status dot.** Status lives in the subtitle and the list.

**D2. The composer is a two-row card with native selects.** *Screens:* [05](mobile-audit/05-chat-approval-390.png), [06](mobile-audit/06-composer-draft-390.png), [06 at 360](mobile-audit/06-composer-draft-360.png).
- *What:*
  - a rounded rectangle; the field always on its own row; a second row with +, "✳ Default ⌄" (or "Opus 5.5"), "Auto ⌄"/"Supervised ⌄" (native `<select>`s that open iOS's wheel picker), mic, and a 44 px send;
  - at 360 px the model reads "D..";
  - with an approval pending, the send button turns into a white **"Decline"** text button beside the red stop.
- *Where:* `composer/Composer.jsx`, `composer.css` (my chat-ui-5 two-row phone layout).
- *Proposal:* **replace** with T3's pill (18.5, Henry's point 5):
  - radius 27;
  - **one row** when short: +, field, provider glyph icon-only with a chevron, mic, a **30 px** send (Stop red when empty and running);
  - expanding past ~1.5 lines into the full-width field plus a **52 px** control row where the model shows its name; 4 lines max;
  - Enter on the on-screen keyboard always inserts a newline;
  - after a send, blur to drop the keyboard.

  The **mode leaves the composer**: it lives in the model/settings **sheet** as "Runtime", with the "needs Confirm / enrolled" marking (18.10). This undoes my chat-ui-5 fix C (the mode on the phone composer) in favour of T3's place. The pending-approval state keeps the arrow, with the placeholder "Send a message to decline and redirect the agent". No "Decline" text button.

**D3. Keyboard up: the card and the draft fill the screen.** *Screens:* [07-composer-keyboard-up](mobile-audit/07-composer-keyboard-up-390.png), [at 360](mobile-audit/07-composer-keyboard-up-360.png).
- *What:* with 300 px taken by the keyboard, the header, the pinned approval card and the four-line draft leave no feed visible. The old "Reconnect" toast sits on the controls.
- *Proposal:* **replace** (18.5):
  - the composer rides the keyboard from `visualViewport` (iOS);
  - the feed's bottom inset is the measured overlay height;
  - pinned cards cap their height so they never cross the header (`derivePendingUserInputMaxHeight`), scrolling inside;
  - tapping the feed collapses the composer.

  *Needs a real iPhone check.*

**D4. The approval card and its timeline line.** *Screens:* [05](mobile-audit/05-chat-approval-390.png), the re-walk's `rw-p-02-approval`.
- *What:*
  - pinned above the composer: "Run a command / php artisan migrate", then Allow and Deny as rounded rectangles (the hub's two options);
  - no "APPROVAL NEEDED" eyebrow on the pinned card;
  - in the feed, my one-line "Waiting for approval · Run a command" jump row.
- *Proposal:* **replace** with T3's card (18.6, Henry's point 6):
  - corners 20, a 1 px border, padding 14;
  - eyebrow "APPROVAL NEEDED" (12 bold, tracked);
  - kind at 18 bold;
  - detail at 14 (head and tail boxes when very long);
  - reason at 13 amber;
  - buttons **full width, stacked, fully round, ≥ 44 tall**: primary, secondary, danger, using the hub's options and labels.

  **Remove the jump row:** T3's feed shows only the work row that asked, which already says "needs approval".

**D5. Timeline details.** *Screens:* [05](mobile-audit/05-chat-approval-390.png), [06](mobile-audit/06-composer-draft-390.png).
- *What:* side padding 20; the user bubble at max 80 %; work rows; the assistant text. This is close to T3's already, since it was built to T3's desktop.
- *Proposal:* **adjust to the phone numbers** (18.4):
  - side padding 16;
  - bubble max 85 %, corners 20, with the time and a copy button under it;
  - Copy/Share under a finished reply;
  - the "jump to end" circle above the composer;
  - new messages fade in over 220 ms.

**D6. The old recording pill.**
- *What:* the page's voice-recording indicator (`#recording-pill`, waveform plus "release to send · Esc cancels").
- *Where:* `index.html`, `voice.js`.
- *Proposal:* **remove in chat mode.** The composer's mic shows its own state. Keep it only for the terminal page if the mic stays there (E2).

## E. A terminal

**E1. The keys dock is at the TOP of the screen.** *Screen:* [03-terminal](mobile-audit/03-terminal-390.png).
- *What:* "esc tab ← ↑ ↓ → 📋 ⌄" plus the round mic at y = 0, above the terminal, under where the status bar is.
- *Where:* this is a bug as much as old chrome:
  - `#app` is a 3-row grid (`auto 1fr auto`);
  - with chat on, `#tabbar` is `display:none` and `#surface` is pinned to row 2, so `#dock` auto-places into **row 1** (`index.html`, `chat.css` `body[data-nav='side'] #surface { grid-row: 2 }`).
- *Proposal:* **replace** with T3's accessory row (18.7, Henry's point 7): it sits **on the keyboard**, at 53 px, with horizontally scrolling keys (↑ ↓ ← → esc ctrl alt tab ~ | / -, min 44 wide) and fixed **Paste** and **Dismiss keyboard** buttons at the end. When the keyboard is down, a floating glass **Show keyboard** button sits bottom-right. Our dock is the right thing **only here**, restyled as that row and pinned to the bottom (`grid-row: 3` at least, today).

**E2. The round mic in the dock.**
- *Proposal:* **ask the owner.** T3's terminal has no mic. The owner said "remove the mic"; in a terminal, iOS dictation on the keyboard does the job. Default: **remove**, unless he wants voice in terminals.

**E3. "‹ Chats" as a floating pill over the terminal.** *Screen:* [03-terminal](mobile-audit/03-terminal-390.png).
- *Where:* `live.js` (`side-back`), `chat.css` (my chat-ui-5 fix moved the terminal below it).
- *Proposal:* **replace** with T3's **solid** terminal header (18.7): Back, title "Terminal", subtitle "‹folder› · ‹machine›", and a Terminal options menu (text size A−/A+, the sessions, "Open new terminal", Rename, Close).

**E4. The terminal renders blank under emulation.**
- *What:* blank in headless Chromium with DPR 2 (WebGL). It draws without mobile emulation (walk, 2026-12-03).
- *Proposal:* **keep, verify on the owner's iPhone.** If it is blank there too, fall back to the DOM renderer on iOS.

## F. Settings and its pages

**F1. Machines is the old full-screen setup wizard.** *Screen:* [11-machines](mobile-audit/11-machines-390.png).
- *What:* the Papaya logo, step dots, "Your machines / Pick the ones you want to reach as …", machine rows with radio circles, and a big "Next" bar. It is the first-run onboarding, reused as the Machines screen.
- *Where:* `setup.js` (`su-*`), `glass.css` (`.su-*`).
- *Proposal:* **replace** with a pushed **Settings → Machines** page: a list of machines with their state, account and chat allowed/terminal-only, a row pushing its detail (account, Forget). That is T3's Settings → Environments (18.1, `SettingsEnvironmentsRouteScreen`). Keep the wizard for first run only.

**F2. Devices is an old centred dialog.** *Screen:* [12-devices](mobile-audit/12-devices-390.png).
- *What:* a glass modal with a "Close" pill, "Confirm it is you", and the enrolled devices with Rename and Remove pills.
- *Where:* `chat/devices/*`.
- *Proposal:* **replace** with a pushed **Settings → Devices** page with the same content, T3's settings-page style (grouped rows, 16 pt). "Confirm it is you" is the primary button. Rename and Remove go in a row's long-press menu or its detail page.

**F3. Team is an old centred dialog.** *Screen:* [13-team](mobile-audit/13-team-390.png).
- *What:* the explanation text, "No teammates yet.", an "Add a teammate" field with Add, and Cancel/Save.
- *Where:* `team.js`.
- *Proposal:* **replace** with a pushed **Settings → Team** page: rows of teammates, each pushing a page with machine checkboxes. The Cancel/Save pair goes; changes save as made, with an Undo toast, the way T3's settings pages behave.

**F4. Themes is a bottom sheet with a grabber and Done.** *Screen:* [14-themes](mobile-audit/14-themes-390.png).
- *What:* the closest thing we have to a T3 sheet (grabber, rounded top, Done), with "Living scenes" and "Colours".
- *Where:* `themepicker.js`, `glass.css` (`.tp-sheet`).
- *Proposal:* **replace** with a pushed **Settings → Appearance** page (Light / Dark / System plus our colour themes). See A3 for living scenes. Its sheet mechanics (grabber, drag) are the starting point for our **sheet component** (18.8).

**F5. "Add to Home Screen".**
- *Where:* `#install-app`, `install.js`.
- *Proposal:* **keep** as a Settings row, shown only when not installed.

## G. Menus, sheets, dialogs, other

**G1. Native `<select>`s.**
- *What:* the model, the mode, and the terminal dialog's host. They open iOS's bottom wheel picker.
- *Proposal:* **replace** with T3's model and settings **sheet**: full height, its own inner pages, with "Find a model", option rows (Runtime = our mode) and Done (18.8). The terminal host becomes C3's sheet rows.

**G2. No sheet component.**
- *What:* today each overlay is its own thing (`modal.js` dialogs, `data-modal` panels, the theme sheet, the new-chat overlay).
- *Proposal:* **replace** with one sheet (18.8 "web equivalent"):
  - 12–16 px top corners;
  - a 36×5 grabber;
  - snap points at T3's fractions plus full height;
  - drag with velocity to snap or dismiss;
  - a backdrop tap closes;
  - content scroll hands over to the drag at the top;
  - a spring, honouring reduced motion.

  Confirmations become a small bottom sheet (T3 uses the system alert).

**G3. The ⋯ buttons on rows.**
- *Proposal:* **remove on a phone** once long-press and swipe are in (B3, B6, B7).

**G4. A reload reopens the chat that was shown.**
- *What:* `reload-shows: main / chat`.
- *Proposal:* **keep.** T3 restores its state, and the owner's home-screen app is often killed by iOS. Home's scroll offset should also be kept (18.1).

**G5. The drop overlay ("Drop image to upload").**
- *Proposal:* **keep, harmless.** It never shows on a phone.

**G6. Type scale.**
- *What:* our list titles are 14–15 px and the metadata 12 px.
- *Proposal:* **replace** with T3's phone scale: body and title 16, metadata 13, buttons 16 medium, prompt 16 (18.9).

---

## Summary

| # | Item | Proposal |
|---|---|---|
| A1 | old page flashes at launch | remove (boot flag + T3 loading state) |
| A2 | glow + inset glass card | remove on phone |
| A3 | living scenes behind chats | replace (Appearance) — owner's call on scenes |
| A4 | old toasts (Reconnect, offline, notices) | remove; route each to its T3 place |
| A5 | 3–4 offline messages in a chat | replace with the header subtitle |
| A6 | status bar style, safe areas | replace (translucent + insets) — verify on iPhone |
| A7 | tab title count | keep |
| A8 | zoom / pull-to-refresh | keep (+ touch-action) |
| B1 | sidebar header + toggle | replace (title/connection + search) |
| B2 | search row + pen | replace (search in header, Compose by the tab bar) |
| B3 | 3-line cards + ⋯ | replace (2-line T3 row) |
| B4 | desktop shelves, Terminals in the list | replace shelves; Terminals tab |
| B5 | footer links | replace (Settings tab) |
| B6 | popover row menu | replace (long-press context menu) |
| B7 | plain swipe button + notice line | replace (T3 swipe + Undo toast) |
| B8 | our empty sentence + old empty state behind | replace / remove |
| B9 | "Still running · Resume all" | move to the Terminals tab |
| B10 | "Loading…" fade | replace (T3 loading state) |
| C1 | "New chat · time" draft | replace (T3 draft hero) |
| C2 | machine picker overlay | replace (pushed "Choose machine") |
| C3 | "New session" dialog | replace (machine sheet → terminal page) |
| D1 | chat header | replace (glass, subtitle folder · machine, no dot) |
| D2 | two-row composer with selects | replace (T3 pill; mode moves to the sheet) |
| D3 | keyboard-up layout | replace (visualViewport, capped cards) — verify on iPhone |
| D4 | approval card + jump row | replace (T3 card, no jump row) |
| D5 | timeline numbers | adjust to phone numbers |
| D6 | old recording pill | remove in chat mode |
| E1 | keys dock at the top | replace (accessory row on the keyboard) — also a placement bug |
| E2 | round mic in the dock | ask the owner (default remove) |
| E3 | "‹ Chats" pill | replace (solid terminal header) |
| E4 | terminal blank under emulation | keep; verify on iPhone |
| F1–F4 | Machines wizard, Devices, Team, Themes dialogs | replace with Settings pages |
| F5 | Add to Home Screen | keep as a Settings row |
| G1–G2 | native selects, no sheet component | replace (one sheet component) |
| G3 | row ⋯ | remove on phone |
| G4–G5 | reload restore, drop overlay | keep |
| G6 | type scale | replace (T3 phone scale) |

## Questions for Henry / the owner

1. **Living scenes (A3):** gone from chats on a phone, kept behind terminals? Or gone entirely in chat mode?
2. **The mic in the terminal (E2):** remove (T3 has none, and the keyboard's dictation works), or keep it in the terminal's accessory row?
3. **The Terminals tab (B4, B9):** it holds open sessions, "New terminal" and the detached tmux workspaces (today's "Still running"). Is that the right home for Resume?
4. **The mode in the composer (D2):** T3 keeps it in the settings sheet, not the composer, and I would follow T3, which undoes this morning's phone change C. Confirm.
