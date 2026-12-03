# B12: attachments, the hub side

Branch `chat-core-b12`, from `origin/chat-wire` at `d039b30`. Builds the hub
side of 04-chat-ui.md section 4.5 ("Images and files, from the person to the
agent") with the budget of 12 R5, under the dispatch-gate and stored-authority
rules of the wiring revision. The page (U4) is not part of this branch.

## Routes and shapes

### `POST /api/threads/{id}/attachments`

Multipart, one file part, optionally preceded by a field `kind` (`image` or
`file`; absent: decided from the bytes). Same origin only (the page's
`Origin`); the caller must be allowed to see the thread, and a thread it may
not see answers exactly as a missing one, before any of the body is read.

```
201 {"id":"att3f9c…(32 hex)","name":"shot.png","mime":"image/png","size":5121,"kind":"image"}
```

The answer is the `agent.AttachmentRef` a `message.send` then names. Every
refusal is `{"error": "<words>", "code": "<code>"}`:

| Status | Code | When |
|---|---|---|
| 403 | `forbidden` | no page Origin |
| 404 | `not_found` | thread missing or not visible |
| 400 | `bad_request` | not multipart, no file part, a second file part, an unknown field, a bad `kind` |
| 400 | `empty` | no bytes |
| 413 | `too_large` | over 50 MB (file) or 3.5 MB (image) |
| 415 | `not_an_image` | said to be an image (declared `image/*` or `kind=image`) and the bytes are not PNG, JPEG, WebP or GIF |
| 415 | `type_mismatch` | declared one image type, bytes are another |
| 415 | `bad_image` | starts like an image, does not decode as one |
| 415 | `svg_not_image` | SVG as an image (SVG is accepted only as a file) |
| 415 | `heic` | HEIC/HEIF (the page converts it first, 04 4.5) |
| 422 | `image_size` | an edge over 2048 px |
| 429 | `unavailable` | more than 8 uploads in flight on the hub |
| 507 | `quota` | over the thread's or the hub's total |
| 503 | `unavailable` | attachments off on this hub |

### `GET /api/attachments/{id}`

The stored bytes, to whoever may see the thread; an upload no message refers
to yet only to its uploader (another caller, an admin included, gets 404, as
for an id that does not exist). Headers: `X-Content-Type-Options: nosniff`,
`Cache-Control: private, max-age=3600`, `ETag` (the sha256), and

- an image: its sniffed type, `Content-Disposition: inline; filename=…`,
  `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`;
- anything else: `attachment; filename=…`,
  `Content-Security-Policy: sandbox; default-src 'none'; frame-ancestors 'none'`,
  and the sniffed type only when it is plain text, PDF, JSON, zip or gzip;
  HTML, XML, SVG and everything else go out as `application/octet-stream`.

Ranges and conditional requests are answered (`http.ServeContent`). No
thumbnails: the page sizes the original (its images are at most 2048 px).

### `message.send`

```json
{"type":"message.send","clientId":"c1","threadId":"t…","text":"what is this?","attachments":["att…","att…"]}
```

`Validate` now also refuses an empty or over-long id (64) and an id listed
twice. The user item stores the refs, images with `inline: true`:

```json
{"text":"what is this?","intent":"turn","sender":{"kind":"human","login":"…"},
 "attachments":[{"id":"att…","name":"shot.png","mime":"image/png","size":5121,"kind":"image","inline":true},
                {"id":"att…","name":"notes.txt","mime":"text/plain; charset=utf-8","size":31,"kind":"file"}]}
```

The line the agent gets (images first as Messages API image blocks, the text
last, as verified in 02 2.1b; no text block when the text is empty, which the
API would refuse):

```json
{"type":"user","uuid":"m…","parent_tool_use_id":null,"message":{"role":"user","content":[
  {"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw0…"}},
  {"type":"text","text":"what is this?\n[Attached file \"notes.txt\" is saved at: /home/u/.local/state/papaya/attachments/t…/att…-notes.txt]"}]}}
```

### Hello

`capabilities.attachments` is true when attachments are switched on
(`pilotAttachments` in `chat_attach.go`, read by `chatCapabilities` in chat_caps.go) and the hub has an
attachments directory; then `capabilities.limits` is sent too, so the page
never hard-codes them:

```json
"limits":{"maxAttachments":100,"maxImageBytes":3500000,"maxImageEdge":2048,"maxInlineBytes":20971520,
          "maxFileBytes":52428800,"maxMessageFiles":104857600,"maxThreadBytes":268435456,
          "unsentTtlSeconds":86400,"imageTypes":["image/png","image/jpeg","image/webp","image/gif"]}
```

## Limits chosen

| Limit | Value | Where enforced |
|---|---|---|
| per image | 3.5 MB (12 R5) | upload |
| image edge | 2048 px | upload (decode) |
| per file | 50 MB | upload (streamed, refused at byte 50 MB + 1) |
| attachments per message | 100 | `Validate` |
| inline images per message | 20 MB encoded, line included (12 R5) | send (estimate) and the adapter (exact) |
| files per message | 100 MB | send |
| per thread | 256 MB | upload |
| per hub | 2 GB | upload |
| uploads in flight | 8 | upload |
| unsent upload kept | 24 h | sweeper, every 10 min |
| partial upload kept | 1 h | sweeper |

## Where the bytes live

- **Hub**: `<state>/chat/attachments/<id>`, mode 0600, in a 0700 directory;
  partial uploads in `<state>/chat/attachments/.part/up-*` (0600), renamed
  when accepted. The name on disk is always the id the hub generated
  (`att` + 128 random bits); the original name is kept, sanitised (last path
  element, valid UTF-8, no control or format characters, 120 runes), for
  display only. The store row (schema v4) has the declared and the sniffed
  type, size, sha256, owner, thread, created, and the message and client id
  that claimed it.
- **Machine**: `<state>/attachments/<thread>/<id>-<ascii stem>` under
  Papaya's own state directory there (`$HOME/.local/state/papaya` by
  default), 0600 in a 0700 directory. Not inside the runner's thread
  directory: making it must never look like a runner state the runner did
  not make (an attach would find a directory and no runner). Written by
  `runner.SSHClient.PlaceAttachment` over the connection Chat.DialTarget
  checked, with the runner install's own preamble (`installChecks`: every
  ancestor a real directory no one else can write, the directory the
  account's own and 0700), `mktemp` under umask 077, the exact size checked
  with `wc -c`, `chmod 0600`, `mv -f`. The agent is launched with that
  directory as `--add-dir`, made at every launch (`provision`).
- Only files go to the machine. Images go inline only.

## What is sniffed and refused

The type is decided from the bytes (`net/http.DetectContentType` on the first
512 bytes, plus checks of our own), never from the browser's word: an image
must sniff as PNG, JPEG, WebP or GIF, agree with any image type it was
declared as, be within 3.5 MB and 2048 px, and decode as that type (PNG, JPEG
and GIF fully, one decode at a time hub-wide, after the header showed the
size; WebP, which the standard library cannot decode, by its RIFF container,
first chunk and dimensions). SVG is never an image (as a file it is served
as a sandboxed download), HEIC/HEIF is refused (the page converts it), and
anything declared as an image that is not one is refused rather than kept as
a file. Without a declared image type, a valid image becomes an image and
anything else a file.

## How images and files reach the agent

- **At send** (the actor, `decideSend`): every id must be an attachment of
  that thread owned by the caller (another's, another thread's or a missing
  one answers `not_found`), not claimed by another command (`conflict`). The
  batch that stores the message claims them (`store.Batch.Attachments`,
  checked inside the transaction: thread, owner, unclaimed or claimed by the
  same client id), so an upload is either swept or referred to, never both.
  A message with files needs the thread's directory path on the machine,
  which takes the network: `Manager.Do` resolves it on the caller's
  goroutine before the actor (`prepareSend`), so the actor never waits on
  the network.
- **The stored line holds no image bytes.** The adapter writes the
  placeholder `papaya-inline:<message id>:<attachment id>` where the base64
  goes and names that spot with a redact pointer
  (`/message/content/N/source/data`); the size budget counts the real
  encoded size. The sender (`dispatch`) replaces exactly one quoted
  occurrence with the stored bytes, checked against the size and sha256
  recorded at upload, just before `Conn.Write`; the runner logs the line
  with the pointer redacted. The message id is minted by the hub after the
  text was fixed, so the text cannot contain the placeholder.
- **Files are placed before the line is written**, and that is part of
  writing it: the sender asks the dispatch gate with the row's stored
  authority first (a refusal places nothing), copies without holding the
  gate (a copy can take long; a revocation must not wait for it), then asks
  again and holds it through the write as for any row. Refused, withheld or
  dropped after the copy: the files are removed again (`Unplace`). A copy
  that fails for the network is retried like a failed write; an unsafe
  directory, or stored bytes that no longer match their hash, records the
  message undeliverable with the reason.

## Lifecycle

- The sweeper (`Chat.SweepAttachments`, on a ticker, injectable) removes
  unclaimed uploads older than 24 h (record first, only while unclaimed;
  then the file), partial files older than 1 h, and stored files with no
  record.
- `Chat.RemoveThreadAttachments(ctx, threadID)` removes a thread's records
  and files on the hub. This branch has no route that deletes a thread (the
  only `DeleteThread` call is the manager undoing a creation whose
  announcement failed, before anything can be attached), so it is exported
  for the deletion route to call before the thread's rows go.
- On the machine, `runner.SSHClient.RemoveState` now removes the thread's
  attachments directory with its runner state.

## Deviations from the design

- The upload route is `POST /api/threads/{id}/attachments`, multipart, as
  this task asks, not 04's `POST /api/attachments?thread=&name=` with a raw
  body: the multipart part carries the name and type, and the thread is a
  path the visibility check resolves first.
- **Images are not copied to the machine** and get no "saved at" line: they
  reach the model inline only (04 3 says both). The verified run (02 2.1b)
  showed the path line makes the model try to `Read` the path; without the
  copy there is nothing to read. PDFs are files (no `document` block yet: 02
  lists PDF blocks as unverified).
- An image over the inline budget is refused at send, not sent as a path
  (12 R5's "sent as file"), since images are not placed on the machine.
- Per-image limit 3.5 MB (12 R5), not 04's 10 MB; no "80 MB of images per
  message" (the 20 MB inline budget is the bound).
- WebP is checked by its header only (no WebP decoder in the standard
  library); PNG, JPEG and GIF are decoded.
- Steering with attachments is refused (steering is off in the pilot).
- There is no recording of an image line in `internal/agent/claude/testdata`;
  the shape asserted is the one 02 2.1b describes as verified.

## Files changed in accepted packages

- `internal/agent`: `types.go` (Attachment: declared type, sha256, claim;
  kind constants), `adapter.go` (SentAttachment.Placeholder,
  InlinePlaceholder), `wire.go` (limits, ImageTypes, AttachmentLimits,
  hello `limits`, id checks in `Validate`).
- `internal/agent/claude/commands.go`: placeholders, redact pointers, no
  silent drop of an inline-only image, no empty text block.
- `internal/store`: schema v4, `Batch.Attachments` (claims in the
  transaction), `ListAttachments`, `DeleteAttachment`, `AttachmentBytes`;
  same in `internal/threads/memstore`.
- `internal/runner`: `attachments.go` (AttachmentDir, PlaceAttachment,
  RemoveAttachment, streamed exec), `RemoveState` removes the directory.
- `internal/threads`: `attachments.go`; `Config.Attachments`; `Do`
  (prepareSend), `decideSend`, `startRun`, `pump`, `dispatch`, `provision`;
  `refuseDispatch`'s notice for an attachment reason.
- `internal/httpapi`: `chat_attach.go`; `chat.go` (options, routes,
  sweeper), `chat_caps.go`, `chat_ws.go` (capabilities per Chat).
- `internal/chatwire`: the hub's directory and the manager's Attachments.
- New `internal/attach`. `test/fakeagent`: the synthetic turn reports the
  image blocks it received (type, size, sha256).

## Tests

- `internal/attach`: `TestDirIsPrivateAndNamesAreIDs` (0700/0600, only ids
  open, a symlink refused), `TestReceiveLimits` (empty, one byte over, no
  partial file left), `TestInspect` (PNG, JPEG alias, GIF, WebP, a PNG sent
  as octets, text, PNG forced to a file, SVG as a file; refused: SVG as an
  image, SVG declared PNG, HTML declared PNG, an executable as an image,
  JPEG declared PNG, a truncated PNG, too wide, HEIC, BMP, a broken WebP, a
  too-wide WebP, an oversized image), `TestNames` (traversal, Windows
  paths, control and bidi characters, shell metacharacters, length),
  `TestSweepParts`.
- `internal/store`: `TestAttachmentClaimsAndSweepRules`, the same rules on
  SQLite and the memory store (claim only in this thread, by this owner,
  unclaimed or same client id; a refused claim refuses the whole batch;
  the sweeper never removes a claimed one).
- `internal/agent/claude`: `TestAttachmentLineWithPlaceholders` (the exact
  line, the redact pointer, no empty text block, an inline-only image over
  the budget refused with nothing written); `TestInlineBudget` unchanged.
- `internal/httpapi` (real handlers, memory store, fake runner whose log
  redacts as papaya-runner does, a fake machine): `TestUploadImageAndFile`,
  `TestUploadHostileNames`, `TestUploadRefusals` (too large, empty, wrong
  type, a file claiming to be an image, SVG as image, HEIC, no Origin,
  invisible thread, missing thread, two files, bad kind),
  `TestUploadThreadTotal`, `TestServeAttachment` (headers, HTML and SVG as
  sandboxed downloads, a range, another caller gets 404),
  `TestUnsentUploadIsTheUploadersAlone`, `TestSendWithAttachments` (refs on
  the item, the agent's line with the image block and the file note, the
  file on the machine, no base64 in the stored row or the log, claimed,
  another message refused, resend answered from the receipt),
  `TestSendRefusesForeignAttachments`, `TestSweeperRemovesUnsentUploads`
  (with `RemoveThreadAttachments`), `TestSweeperRunsOnItsTicker`,
  `TestSendRefusedAfterPlacementRemovesFiles` (gate passes before the copy,
  refuses before the write: the file is removed again).
- `test/chatflow` (real runner, fake agent, real SSH exec):
  `TestHubMessageWithAttachments` (the fake reports the image block with
  the uploaded size and sha256; the file at the named path, 0600 in a 0700
  directory, alone; `--add-dir` is that directory; the run completes; no
  base64 in the outbox or the runner's log), `TestHubWithdrawnMessagePlacesNoFile`
  (the session ends while the message waits at the gate: undeliverable with
  the withdrawn reason, run cancelled, no file, nothing in the runner's
  log).

### Commands and results

The prescribed command (`flock … docker run … golang:1.26 …`), after the
load check, twice:

```
gofmt:[]
ok  internal/agent  internal/agent/claude  internal/attach  internal/chatwire
ok  internal/config  internal/httpapi  internal/hub  internal/runner  internal/runnerbin
ok  internal/setup  internal/sshx  internal/store  internal/themes  internal/threads
ok  internal/threads/memstore  internal/tlsx  internal/transcribe  internal/tsnode
ok  cmd/papaya  cmd/papaya-runner  test/chatflow (54 s)  test/arch
exit 0   (run 1 and run 2 alike; build and vet clean, -race)
```

## Not done

- HEIC/HEIF conversion (the page's job; the hub refuses them), thumbnails,
  PDF `document` blocks (unverified with the agent), text extraction for
  office files.
- Attachments on a steer, and on an answer to a question.
- Folders (a drag of a folder is the page's to refuse or flatten).
- Images the agent reads or tool results carry (04 4.6) and
  `GET /api/threads/{id}/file`.
- A route that deletes a thread: `RemoveThreadAttachments` waits for it.
- A process launched before this build has no `--add-dir`; the agent may
  ask before reading a file until its next launch.
- Files placed for a message that was written stay on the machine until the
  thread's runner state is removed; there is no per-file expiry there.
