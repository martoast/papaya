# A chat's copy in the browser: a redesign, for agreement before any code

Status: **design only**. The persistent cache is off (`threadCache.ENABLED =
false`); every load deletes the database earlier builds left. Nothing here is
built until the reviewer agrees this design. Answers the review of `54fc9b6`,
blocking 1 (access and retention) and 2 (the cached projection as a replay
base).

## What it is for, and what it is not

For: a cold launch or a chat not in memory shows its last settled text
during the hub's first round trip, on a device its one person uses. That's
about 200 ms on a phone network.

Not for: offline reading, a shared or multi-person device, anything the page
acts on. A copy never answers a request, never sends, never decides what to
subscribe from.

## 1. Paint is separate and read-only (blocking 2)

- A copy never enters the live store. It renders in its own read-only layer
  (`SpeculativeView`), a static rendering of the saved rows. It has no
  request cards, no composer, no buttons, no links that act, no "Send
  again". Its rows are marked `aria-hidden` and the region says "Showing the
  last saved copy".
- The live store subscribes exactly as without a copy: no `afterSeq` from
  the copy, ever. The copy's sequence is kept only to compare, never sent.
- The first authorised `thread.snapshot` replaces the layer in one paint.
  `thread.closed` (forbidden, not found, quarantined) or a refused subscribe
  removes the layer *and* deletes the copy before anything else renders.
- So a copy can't become a replay base, can't restore withheld content
  (the hub's snapshot decides what is shown), and can't drive actions.
- Test: the real subscription protocol with an unchanged cursor and a
  pending request. The copy shows no request. The subscribe carries no
  cursor. Withheld rows that the hub now withholds never appear, not even
  for one frame (checked frame by frame).

## 2. Who may read a copy (blocking 1)

- **Opt-in, per device.** A Settings switch, "Keep a copy of recent chats on
  this device", off by default. Shown only when the hello says
  `cacheAllowed: true`. That flag is new: the hub decides per install and per
  person, and false on any device not enrolled as `person`.
- **Bound to who wrote it.** Every record is keyed `(hubId, login, nodeId,
  threadId)`. A read must match the hello's current `hubId`, `login` and
  `nodeId`. The hello must be fresh: this socket, after its hello, never a
  stored one.
- **Checked before shown.** A copy is painted only after the current shell
  listing includes the thread with `cacheable: true`. That's a new per-thread
  field from the hub: false for withheld, quarantined, or another person's
  thread. Before the listing, nothing paints; the cold-launch benefit comes
  from a listing that arrives faster than a thread snapshot.
- **Purged on:** login change, logout, the hello's role leaving `person`,
  device revocation, a thread missing from or not `cacheable` in any listing
  (checked against the stored ids, not against the last in-memory list, so a
  change while the browser was closed is caught on the first listing),
  quarantine, deletion, `thread.closed`, and the Settings switch turned off.
- **Across tabs.** A `BroadcastChannel('papaya-cache')` announces purges and
  a generation number. Every read and write carries the generation it
  started under and is dropped if the generation moved before it completes.
  That covers in-flight reads and writes, including a delayed IndexedDB
  operation.
- **Limits stated, not promised.** Bytes already on a device that is
  disconnected can't be erased remotely; the Settings text says so. The
  design is for one person's device only; a multi-person design leaves
  offline transcript access out unless that retention is explicitly
  authorised.

## 3. Size and eviction

- Records hold the rendered text only (no tool output bodies, no
  attachments, no request payloads): an estimated byte size is computed with
  `TextEncoder` on save.
- Limits: 512 KB per chat, 4 MB in total, 20 chats.
- Save and eviction run in **one** `readwrite` transaction: put the record,
  read the index by `savedAt`, delete the oldest until both caps hold, then
  commit. A failure aborts it all; there are no separate transactions to
  leave it half done.

## 4. Tests (one browser profile throughout)

- Account change: copies written as A, the hello says B, then nothing
  paints and the store is empty after the first listing.
- Revoked device: the hello's role leaves `person`, then everything is
  purged.
- Quarantine or deletion while the browser is closed: the first listing
  after launch purges the copy before it can paint.
- A delayed IndexedDB read: a purge in another tab while a read is pending
  means the read's result is discarded.
- Unchanged cursor, pending request and withheld content, as in section 1.
- Eviction under the byte cap is atomic: a save is aborted mid-way and the
  store is checked.

## What the hub needs

`cacheAllowed` in the hello, `cacheable` per thread in the shell listing,
and `hubId` in the hello (if it isn't there already). Without them, the page
keeps the cache off.
