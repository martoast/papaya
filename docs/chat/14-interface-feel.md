# 14. How the interface should feel

The owner's instruction: the interface is key and has to work great; learn
what makes T3 Code feel good and do that. This document is the rulebook for
everyone who writes interface code, and the checklist the reviewer holds it
to. T3 findings were read by a sub-agent on 2026-12-01 and not re-checked;
file references are to the T3 Code repository.

What makes T3 feel good is not one thing. It is a few principles applied to a
hundred small decisions, each with a number attached.

## 14.1 The principles

1. **Nothing moves unless it means something.** No decoration in motion. What
   moves is short, and moves once.
2. **The screen never jumps.** Nothing that appears or disappears may push
   what the person is reading.
3. **Every press answers at once**, before the server does.
4. **Calm is the default.** Working looks quiet. Only "needs you" looks loud.
5. **Focus stays where the person is typing.**
6. **Failure is repaired where it happened**, not in a dialog elsewhere.
7. **Words say the state, then what you can do.**

## 14.2 Motion

T3's rule: "No continuously repainting animations; they peg the GPU on
high-refresh displays."

- **Loops are stepped.** A spinner, pulse or shimmer uses `steps()` so the
  compositor draws a few frames per cycle instead of one per screen refresh:
  skeleton `2.4s steps(4)`, status pulse `2s steps(6)`, shimmer `2.2s
  steps(30)` moving by `translateX` only.
- **Loops run only when seen.** Every looping animation is paused unless its
  element is on screen and the tab is visible; `will-change` is set only while
  it runs (T3: `web/lib/visibleAnimation.ts`).
- **Only opacity and transform animate.** Never height, width, top or margin.
- **One-shot durations:** small fades 150 ms; hover reveals 200 ms; dialogs
  and popovers 200 ms with scale 0.98 and opacity; a row arriving, 180 ms with
  a 4 px rise; a pressed button scales to 0.97. Easing for things that slide
  in: `cubic-bezier(0.32, 0.72, 0, 1)`.
- **Panels open instantly** by default (0 ms; adjustable up to 400 ms). For
  two frames after a navigation nothing animates, so the new page paints
  first.
- **Streamed text** fades in a block at a time: opacity only, 600 ms, once,
  never replayed when a row is re-created by scrolling.
- **Sidebar reordering** animates with a 150 ms move capped at 40 px of
  travel; removed rows fade.
- **Reduced motion** is honoured by every animation: none, or a static state.

Papaya has something T3 does not: living scenes behind the interface. They
are the one continuous animation allowed, they already run in their own
sandboxed frame, and they must follow the same visibility rule: paused when
the tab is hidden, and paused or slowed while a thread is streaming on a
machine that is struggling. On the night this was written, a Papaya window
left open on a small server with an animated scene used a third of a core.

## 14.3 No jumps

- **Transient status takes no height.** "Reconnecting", "Saving", "Syncing"
  sit in a zero-height container over the content.
- **Banners above the composer have a fixed order** (machine notices, then
  things that need you) and never trade places.
- **A status appears only after 400 ms and then stays at least 400 ms.**
  Anything quicker never shows, so nothing flickers (T3:
  `packages/client-runtime/src/delayedStatus.ts`).
- **A fold opens only when that at least doubles what is shown.** A user
  message collapses at 11 rem only if its content is 22 rem or more, with a
  fade and "Show full message".
- **The reading position survives a resize**: the visible line stays put.
- **Timers tick without re-rendering**: they write text directly on one
  shared one-second tick, in tabular numerals so digits do not shift.
- **Hover actions replace, never cover.** In a sidebar row they take the
  place of the timestamp; the title does not move.

## 14.4 Every press answers at once

- **Send**: the composer clears and the message appears as "sending" in the
  same frame. Uploads finish afterwards.
- **A failed send puts the draft back**, in front of anything typed since.
- **Stop** has visible stages: "Stopping…" (disabled), re-enabled after 10 s
  as Force stop. When the stop lands, the button that replaces it ignores
  clicks for 500 ms, so a double-click cannot start something.
- **Busy is not disabled.** Disabled is 64% opacity. Busy keeps full strength
  with a spinner and says what it is doing.
- **Uncertain outcomes are admitted**: "The previous request may have
  started. Open its thread to check before sending again."
- **Budgets** (from the review resolutions): under 150 ms from Send to visible
  feedback; under 500 ms from first text at the hub to paint.

## 14.5 Calm, and loud only when it matters

T3's sidebar recedes on purpose: a thread that is working, or idle and
already read, drops to 70% opacity with muted text. A thread that needs the
person stays at full strength.

- Status colour means one thing each: amber, needs approval (no pulse); a
  second colour, needs an answer; a third with a slow stepped pulse, working;
  muted, connecting or offline; red, failed.
- **Unread** means a result not yet seen, and clears only while the window is
  visible and focused on that thread.
- Dark mode uses a true black canvas with hairline borders (white at 8%)
  instead of grey fills. Shadows are soft and tight. One radius scale, shared
  by every control.
- Chat text is 14 px with relaxed line height in a column at most 46 rem
  wide. Headings in answers stay small (largest 1.25 rem). Metadata is 11 px.

Papaya keeps its own look (glass surfaces, scenes behind). The rules above
are about restraint, not about copying T3's colours.

## 14.6 Focus and keyboard

- **Typing anywhere lands in the composer.** A printable key pressed outside
  any input is inserted at the end of the composer; so is a paste.
- **Buttons near the composer do not take focus**: Stop, Scroll to end,
  Cancel prevent the default on pointer-down.
- **Closing a dialog or the palette returns focus** to the composer, or to
  what opened it.
- **Esc goes back one layer at a time**; a held Esc does not repeat.
- **Shortcuts are data**: one table of key, command and condition, editable,
  and every tooltip and palette row reads its label from that table (⌘⇧ on a
  Mac, Ctrl+Shift elsewhere).
- **Holding the jump modifier for 200 ms** shows 1 to 9 on the first nine
  sidebar rows.
- **Tooltips** open after 600 ms, and at once if another closed within
  400 ms.
- Page Up and Page Down from the composer scroll the timeline. Arrow up in an
  empty composer recalls the last prompt.
- **A command palette** (`Ctrl/Cmd+K`): every action, every thread, every
  agent by name; its footer names what Enter will do.

## 14.7 Scrolling and reading

- The timeline follows the end while the person is at the end. A new turn
  puts its message 24 px from the top.
- The jump button appears 150 ms after leaving the end, hides at once, and
  says what is below: "Scroll to end · 2 queued".
- Work groups are capped at the smaller of 18 rem and half the screen, with
  fades; table cells at 24 rem.
- Copy shows a check for one second on the button itself.
- Find highlights without changing the page text, so copying a selection
  stays clean.
- **Row actions are always in the page** for keyboard and screen readers, and
  shown on hover, on focus, and always on touch.

## 14.8 Repair in place

- A failed upload shows Retry on its own chip, with the reason.
- A row that failed to load says "Couldn't load. Click to retry." where the
  content would be.
- Toasts are only for things that happened somewhere the person is not
  looking.
- Sidebar actions that hide something (settle, archive) offer Undo for 5 s
  in the sidebar footer, and `Ctrl/Cmd+Z` works.

## 14.9 Words

Pattern: the state in a word or two, then what the person can do. An ellipsis
means in progress. No exclamation marks.

| Situation | Text |
|---|---|
| Empty new thread | "What should we work on?" |
| Composer, default | "Ask anything. @ files, / commands" |
| Composer, approval pending | "Send a message to decline and redirect the agent" |
| Composer, question pending | "Type your own answer, or leave this blank to use the selected option" |
| Steer sent, not yet taken | "Steer · waiting to be read" (tooltip: "It reads steers between steps, after a running command finishes.") |
| Images still compressing | "Sending once 2 images are ready · Edit or press Esc to cancel" |
| Offline | "Not connected: message not sent. Try again once it is connected." |
| Compaction | "Context compacted 180k → 40k tokens" |
| Large context | "Summarize 12k tokens of history, then send" |
| Stopped | "You stopped after 40 s" |
| After settle | "Settled · Undo" |

## 14.10 Touch

- Hit areas are at least 44 px, extended invisibly where the control is
  smaller.
- Inputs are at least 16 px so iOS does not zoom.
- Enter inserts a new line on an on-screen keyboard; the button sends.
- Long-press does what a modifier key does on a desktop (the other of queue
  and steer; quote).
- Sidebar rows swipe for their two main actions.
- Panels are sheets with a grabber.

## 14.11 For screen readers

- Status changes are announced in two alternating polite regions, only after
  focus has been still for 250 ms, and cleared after 7 s. A newer message of
  the same kind replaces a waiting one.
- Lines that need the person use `role="alert"`.
- The composer is labelled with the thread's name; each message has a hidden
  heading saying who wrote it.
- Focus rings are 2 px and always visible on keyboard focus.

## 14.12 How interface code is written here

- Components take ids and read from the store. No handler kept in a
  long-lived place may close over a thread's items (this is the leak T3
  fought; see [10](10-performance-memory.md)).
- A looping animation is added only through the one helper that applies the
  stepped, visible-only rules.
- A change to the interface comes with before and after pictures; a change to
  motion comes with a short recording.
- Every state has its reverse: anything that can be opened can be closed,
  anything hidden can be shown again. "A one-way door is a bug."
- Counted in tests: renders while streaming, long tasks, DOM nodes, and wire
  bytes ([10 section 10.7](10-performance-memory.md)).

## 14.13 The checklist

A reviewer can check each of these. Numbers are requirements.

**Motion**
1. A looping animation uses `steps()` with at most 30 steps per cycle and
   animates only transform or opacity.
2. A loop is paused unless its element is on screen and the tab is visible.
3. Every animation has a reduced-motion fallback.
4. A streamed block fades in once: opacity, 600 ms, never replayed.
5. Panels open in 0 ms by default; nothing animates for two frames after a
   navigation.
6. Small fades 150 ms, hover reveals 200 ms, dialogs 200 ms with scale 0.98.
7. A pressed button scales to 0.97; disabled is 64% opacity.

**Stability**
8. A status appears after 400 ms and stays at least 400 ms.
9. Transient status lines take zero layout height.
10. Banners have a fixed order and never swap.
11. A long user message folds at 11 rem only when it is at least 22 rem.
12. Timers write text on one shared tick and use tabular numerals.

**Response**
13. A sent message is on screen in the same frame the composer clears.
14. A failed send restores the draft.
15. After a stop lands, the replacing button ignores clicks for 500 ms.
16. An upload failure shows Retry on the chip.

**Focus and keys**
17. A printable key outside an input goes to the end of the composer.
18. Stop, Scroll to end and Cancel do not take focus.
19. Closing a dialog or the palette returns focus.
20. Esc goes back one layer; held Esc does not repeat.
21. Shortcut labels come from the binding table and appear in tooltips.
22. Tooltips open after 600 ms, at once within 400 ms of another.

**Reading and touch**
23. A new turn puts its message 24 px from the top; the jump button appears
    after 150 ms, hides at once, and names what is below.
24. Row actions are in the page always; visible on hover, focus, and always on
    touch; touch targets are at least 44 px.
25. Sidebar rows that are working or read recede to 70%; rows that need the
    person do not.
