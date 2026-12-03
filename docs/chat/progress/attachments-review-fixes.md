# Attachments: answers to review chat-attach-5ebe9a9

Attachments stay off (`pilotAttachments = false`, `PAPAYA_CHAT_ATTACHMENTS`
unset). This note covers the two blocking findings and the should items that
are code; activation evidence (exact-SHA integration run, real-agent
recordings, desktop and phone walk) is still to be done.

## Blocking 1: download handoff ordered against revocation

`internal/httpapi/chat_attach.go`, `guardedWriter`. A download is now a
series of bounded writes: the headers (written and flushed on their own),
then chunks of at most 32 KiB. Each one:

1. reads its bytes from disk first (ServeContent fills the buffer before it
   calls Write), with no gate held;
2. takes the policy gate's READ side;
3. checks the authority under it from recorded state only
   (`downloadCheck`: same generation and younger than a minute is one atomic
   load; otherwise `authoriseLocked`, which marks the context as holding the
   gate so nothing can dial, then the attachment and thread from the store);
4. refused: releases the read side and writes nothing more of the
   attachment (before the headers: 404 with no byte of it; after: the
   response is cut, its length having been announced);
5. admitted: sets a write deadline (`SocketWriteTimeout`, 5 s by default),
   writes and flushes that one block, clears the deadline, releases.

The first body chunk is checked like any other. **Last cancellable point**:
admission to a bounded write (step 3). A revocation (write side) that
completes before it means that write and every later one never happen; one
that starts after it waits for that one write, which the deadline bounds.
The write side is never requested while the read side is held, and nothing
opens a connection under the gate.

Tests (`chat_attach_handoff_test.go`), each for plain, range and
conditional requests where the request has that write:

- `TestDownloadRevokedBeforeEachHandoff`: barrier before the header write,
  before the first chunk, before a later chunk; the revocation completes at
  the barrier; that write and all later ones are never admitted (404 / cut
  after exactly the earlier chunks).
- `TestDownloadRevocationWaitsForTheAdmittedWrite`: the barrier holds an
  admitted write; the revocation is seen waiting on the gate and does not
  complete until the write is released; exactly the admitted bytes arrive,
  nothing after.
- `TestDownloadStalledWriterIsBounded`: a real client that stops reading a
  24 MiB download; the revocation completes after the write deadline and no
  further write is admitted.

Undo checks: with the old behaviour (no gate, first chunk unchecked) the
first two fail; with the deadline removed the third fails.

## Blocking 2: the schema step and the directory are dormant while off

- `store.SQLiteOptions.Attachments`: only with it does `migrate` take the
  store to schema 5. Without it a new store is created at schema 4 and an
  existing schema-4 store stays at 4, with exactly the tables the previous
  release knows, so that release (which refuses a schema above 4) still
  opens it. Every attachment operation of such a store answers
  `store.ErrAttachmentsOff`. A store already at 5 opens either way and its
  attachments stay readable.
- `chatwire.Open` passes `httpapi.AttachmentsSwitchedOn(o.AttachmentsOn)`
  (the env switch or the pilot const) to the store, and creates the
  attachments directory, and gives the manager its attachment reader, only
  then.
- The operator commands in `cmd/papaya` (enrolment code, chat-thread
  forget) open the store without the option, so they never migrate it.

**The step to schema 5 is one way.** Once a hub has started with
attachments on, the previous release cannot open the store any more. Before
switching on, copy `<state>/chat/papaya.db` (with the hub stopped, or with
`sqlite3 .backup`); rolling back means restoring that copy, which loses
whatever chat state was written since.

Tests: `internal/store` `TestAttachmentSchemaDormantUntilSwitchedOn` (new
store off; schema-4 store off, then on, then off again at 5);
`internal/chatwire` `TestAttachmentsLeaveNoTraceWhileOff` (no directory and
no schema step off; private directory and attachments on). Undo checks:
both fail with the migration or the directory unconditional.

Not done: no rehearsal on a copy of a real deployment's state.

## Should items

- **GIF refused for now**, code `gif` (`attach.CodeGIF`), whatever it is
  declared or asked as. `agent.ImageTypes`, sent in the hello frame as
  `imageTypes`, is now `["image/png", "image/jpeg"]`. Test case: a valid
  first frame followed by a damaged frame is refused (it was accepted
  before: undo check). The page's own fallback list in
  `web/src/chat/composer/attachments.js` still names `image/gif` (another
  agent owns the page).
- **Retention.** Nothing is placed on a machine (images go inline in the
  input line). Thread deletion removes the attachment rows in the store's
  transaction (`store.DeleteThread`); the sweeper then removes files whose
  record is gone (older than `PartTTL`), which also reconciles a failed disk
  removal; abandoned uploads go after `UnsentTTL`, partial files after
  `PartTTL`. `RemoveThreadAttachments` has **no production caller** (a test
  only); it is left unwired until chat deletion is switched on. Stale
  comments about copies on the machine were replaced.
