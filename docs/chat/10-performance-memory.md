# 10. Memory and speed

T3 Code's README says "Performance is a feature here. We measure it, and we
treat a dropped frame as a bug." What that means in their code is one habit
applied everywhere: **nothing grows without a limit, and every limit is a
number in a constant.** This document lists those limits, says which Papaya
takes, and sets the budgets Papaya's tests will enforce.

Papaya has a harder constraint than T3: the hub runs on a 2-core, 14 GB box
that also serves production sites, the agents run on small machines too, and
the main screen is often a phone.

Numbers marked (T3) were read in T3 Code by a sub-agent on 2026-12-01 and not
re-checked. Papaya's own numbers are starting values, to be tuned by
measurement.

## 10.1 Where memory goes

| Place | What could grow | The limit |
|---|---|---|
| Machine | Idle agent processes (a few hundred MB each) | Idle close; scope memory cap |
| Machine | Runner log on disk | Segments, size cap per thread, deleted with the thread |
| Hub | Text of items that are streaming | Only while streaming; flushed and dropped at the end |
| Hub | Per-browser send queues | Item and byte budget, then drop and resume |
| Hub | Event replay table | One day |
| Hub | Caches | Each with a fixed size |
| Browser | Every thread ever opened | Live subscription only while visible; short resume cache |
| Browser | One long thread | Bounded snapshot, paged history, bodies on demand |
| Browser | Parsed Markdown, highlighted code, images | Size-capped caches; object URLs revoked |

## 10.2 Agent processes

**Idle close.** T3 releases an idle Claude process after 2 minutes, 30 minutes
for agents that cannot resume natively, because "a released session comes back
as a summary of the thread, so it stays longer". Background work pins a
session for up to 4 hours of silence, and any progress report restarts that
clock: "only work that went silent ... is released" (T3,
`ProviderSessionManager.ts:94-97, 1882`).

Papaya:

- Idle close after **10 minutes** (configurable per machine; 2 minutes on
  machines marked small). Longer than T3 by default because a resume starts
  with a cold prompt cache, which costs the person time and money.
- Pending background work or a pending request pins the agent. A pin with no
  line from the agent for **4 hours** is released, with a notice in the thread.
- A released thread costs nothing on the machine: no process, only its log.

**No pressure-driven release in T3.** Under memory pressure T3 shows a notice
and leaves the killing to the operating system. Papaya goes one step further,
because its machines are smaller: when a machine's memory pressure is severe,
the hub closes idle agents on it at once, oldest first, before anything is
killed. Agents that are working are never closed automatically; the notice
offers Force stop on the heaviest three.

**A cap on live agents per machine.** T3 has none. Papaya sets one per machine
(default: one per GB of RAM above 4 GB, at least 2). A message that would
start an agent past the cap waits in "queued for a free slot" until an idle
one is closed, and says so.

**Buffers per agent, all capped:**

| Buffer | Cap | Source |
|---|---|---|
| stderr kept for an error message | last 2,048 characters | T3 |
| Runner log segment | 16 MB, then a new segment | Papaya |
| Runner log per thread | 512 MB, oldest segments dropped once the hub has applied them; the agent's own transcript remains the long-term record | Papaya |
| One log line | 32 MB | Papaya |
| Live command output tail | 64k characters | T3 |

## 10.3 The hub

**The database holds the timeline; memory holds almost nothing.** T3 keeps
projections in SQLite and only small caches in RAM. Papaya does the same:

- A thread nobody is viewing and whose agent is idle has no memory on the hub.
- A thread with a live agent holds its adapter state (open tool calls, text of
  items still streaming) and nothing of its history.
- A viewed thread adds only its subscribers' send queues.

**Send queues.** Per browser subscriber: **1,000 frames or 8 MB**, then the
subscriber is dropped and resumes from its sequence (T3, `LiveStreamBudget.ts`).
Frames are shared between subscribers, not copied per subscriber.

**Coalescing.** 50 ms window, at most 512 pending updates, newest version of
each streaming item wins (T3).

**Batched writes.** Many threads streaming at once would mean many small
transactions. T3 batches provider events into shared transactions: at most 64
events or 1 MB each, holding a transaction no more than 100 ms while another
write waits, and raising the priority of a thread starved for 30 s. Papaya
takes the same shape with one writer goroutine fed by a queue.

**Live command output never touches the database.** T3: "Never route output
deltas through `turn_item.updated`: a busy command would flood the event
store and stall every thread." It goes through a small hub of its own: frames
at most every 100 ms, the 64k tail to a subscriber that fell behind, at most
64 live commands kept, least recently written dropped. Only an open row
subscribes.

**Retention.** Replay events are kept one day; an older cursor gets a
snapshot. Pruning is paced so it never competes with live work: T3 deletes in
pages of 50 ("a 500-row batch of turn items took about 400 ms") at a 10% duty
cycle (work 25 ms, sleep nine times as long), and reclaims file space with
incremental vacuum, a few pages at a time. Papaya copies the pacing.

**SQLite settings** (T3, `persistence/Sqlite.ts`; Papaya the same):
`journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout=5000`,
`temp_store=MEMORY`, `journal_size_limit` 128 MB (the write-ahead file
otherwise stays at its peak size), `auto_vacuum=INCREMENTAL` set when the
database is created. One writer connection, a small pool of readers, so a slow
disk "delays writes instead of freezing every client".

**Sizes on the wire.** Caps before anything is sent (T3,
`WireProjection.ts`): detail strings 32 KB, tool input 16 KB, a body fetched on
demand 256 KB, a checkpoint's file list 200 entries.

**Never wait on an agent without a deadline.** "A provider starved of memory
can stop answering, so no caller may wait on it unbounded" (T3). Every call
from the hub to a runner or agent has a timeout: interrupt 15 s, close 30 s,
start 5 minutes.

**Logs.** Hub logs are written asynchronously in batches and rotated;
"synchronous appends stall the server event loop on slow disks" (T3). Token
deltas are never logged.

## 10.4 Many machines

T3 keeps one connection per saved machine from the client. Papaya's browser
has one connection, to the hub; the hub keeps SSH connections.

- **SSH connections are per machine and user, shared** (the pool does this
  today), opened when first needed and closed when nothing uses them.
- **A runner is attached only for a thread that is live or being viewed.** A
  thread that is idle and unwatched has no open channel.
- **The sidebar is partial.** The shell snapshot carries agents, active tasks
  and the newest 25 settled tasks; older ones load in pages of 25. As T3 notes,
  "a missing shell row never proves a thread is deleted": code that cleans up
  must ask the hub, not infer from the list.
- **Machine health is sampled only while someone is looking** at that machine,
  every 5 s, and kept for 60 minutes.
- **Search runs on the hub** with caps on hits and rows scanned, never by
  loading threads into the browser.

## 10.5 The browser

- **A thread is live only while it is on screen.** Closing or switching away
  ends its subscription at once. Its last snapshot and sequence stay in a
  resume cache for **5 minutes**, so switching back is instant and resumes by
  sequence (T3, `threadRetention.ts`).
- **Offline cache.** The sidebar and recently opened threads are saved to
  IndexedDB so the app paints before the socket connects. Rules from T3: write
  at most once every 10 s per thread; skip any thread over **4 MB** ("a thread
  followed live keeps every item it streams, so its projection can grow to
  hundreds of MB"); a cached sidebar older than 12 hours is not trusted;
  30-day age limit; 32 MB in total.
- **Thread size in memory** is bounded by the snapshot window (10 turns) plus
  whatever the person loaded by "load earlier", plus bodies they opened. A
  thread view that is not on screen is not kept mounted.
- **Caches with caps:** highlighted code 500 entries or 50 MB; parsed Markdown
  500k characters; composer highlighting skipped for blocks over 20k
  characters.
- **Images.** Resized to 2000 px before upload; object URLs for previews are
  revoked when the chip goes away; thumbnails are small data URLs; the lightbox
  loads the full image only when opened.
- **Terminal panel.** Scrollback in the browser stays as it is today.
- **Handlers.** T3 found that handlers created in one render share a scope, so
  one long-lived handler keeps that whole render, and its thread data, alive.
  Rule for the chat code: components receive ids and read from the store; no
  closure over a thread's item list is ever stored in a long-lived place.

## 10.6 What makes it feel instant

1. **Paint from the local cache first**, then apply the live stream (T3).
2. **Prefetch on intent.** Resting the pointer on a sidebar row for 150 ms, or
   pressing down on it, subscribes to that thread; the subscription is held 1
   s after the pointer leaves. "The click renders the timeline in its first
   frame" (T3). On touch, the press does it.
3. **Start does no scanning.** After a restart the hub finds unfinished work
   by index, not by decoding every thread.
4. **Heavy views load on demand**: the diff viewer, the PDF frame, the
   highlighter's languages.
5. **Startup phases are shown**, so a slow start reads as progress.

## 10.7 Budgets Papaya will test

A budget is a test that fails. These run against the fake agent and the
fixtures; the starting values are taken from T3's own gates where they exist.

**Wire size** (T3 gates these in CI as decoded bytes, "because phones parse
and keep decoded JSON"):

| Case | Budget |
|---|---|
| Sidebar snapshot, 27 rows | 55 KB |
| Thread snapshot, a finished 75-row turn | 110 KB |
| Thread snapshot while running, 75 rows | 310 KB |
| One short turn, total frames | 25 KB decoded, at most 8 frames after coalescing per second of streaming |
| Resume with nothing missed | under 200 bytes |

**Hub memory:**

| Case | Budget |
|---|---|
| Per idle, unwatched thread | 0 (asserted by counting live objects in a test with 1,000 threads) |
| Per live thread | under 1 MB plus streaming text |
| Soak: 500 turns on one thread | heap growth under 0.05 MB per turn |
| 20 browsers on 10 threads | no queue past its budget; none starved |

**Browser:**

| Case | Budget |
|---|---|
| Open a cached thread | content in the first frame after the click |
| Streaming answer | no long task over 50 ms; only the last Markdown block re-renders (counted) |
| 2,000-row thread | scroll without dropped frames on a mid-range phone; DOM nodes bounded |
| Soak: switch between two threads 200 times | heap growth under 0.05 MB per switch, DOM nodes and listeners flat |

**Method**, as T3 does it: compare two builds on the same machine in
alternating rounds (A B, B A); a metric regresses only when it clears both 10%
and an absolute floor measured from A against A noise; count renders as well
as time them, because "they catch what timing noise hides"; a soak run is the
only way to see a leak, and "a leak only shows in code the soak drives".

The hub also logs any stall of its main loops over 2 s, with what was running.

## 10.8 What changes in the plan

- B2 (runner): segment and total log caps; a release command the hub can send
  for pressure.
- B4 (store): the settings in 10.3, one writer, paced pruning and vacuum.
- B6 (thread manager): subscriber budgets, batched writes, per-machine agent
  cap, deadlines on every runner call, release on severe pressure.
- B7: wire caps and bodies on demand.
- U1 to U7: live only while visible, the 5-minute resume cache, IndexedDB
  cache, prefetch on intent, capped caches, the handler rule.
- New package **Q1** (owner Sol specifies, Henry and Henry2 build): the budget
  tests in 10.7, run on the test workstation, required before Milestone 2.
