# Attachments on the hub, ported and revised

Branch `chat-attach`, from `origin/main` at `8ac6111`. The B12 work
(`origin/chat-core-b12`, tip `e86967a`, notes `henry-b12.md` there) ported
onto the released tree and revised for the review
`reviews/chat-core-b12-e86967a.md` (CHANGES REQUESTED). The page is not part
of this branch.

## How the port went

Cherry-picked in order: `agent` (limits, placeholders), `store` (claims),
`attach` (directory, sniffing), `threads` (inline images), `httpapi` and
`chatwire` (routes, sweeper), `fakeagent` and `chatflow`. Conflicts were
resolved by hand:

- the store's attachment columns are schema **v5** (main's v4 is the
  sidebar's); the cherry-picked commit message still says v4;
- the capability builder keeps main's linked-terminal and delete switches;
- `29dca98` (placing files on the machine) was **not** ported, and the
  placement parts of the threads commit were removed (below); the
  cherry-picked commit messages still describe files reaching the machine,
  which the later commits undo;
- `actor.provision` keeps main's leased Start untouched (no attachments
  directory, no second acquisition).

## The review's findings

1. **Bytes crossing to the machine outside the gate** and 2. **unleased
   Start, independent acquisitions, directory made before the decision**:
   answered by the review's own alternative, "defer machine-side files and
   ship inline images independently". Nothing is placed on a machine: no
   `PlaceAttachment`, no attachments directory, no `--add-dir`, no extra
   transport. `threads.Attachments` has one method, `Open` (the hub's stored
   bytes). The sender (`actor.dispatch`) reads each image and checks its size
   and sha256 against the upload's record **before** it asks the dispatch
   gate; the gate (with the row's stored authority) is then held only through
   `Conn.Write` of the finished line, as for every row, on the attachment's
   own channel, bounded by `agent.MaxInlineEncodedSize`. A refusal at the
   gate sends nothing of the message. Files are refused at upload
   (`415 files_off`) and at send (`invalid`).
3. **HTTP authority**: both routes build the authority with
   `Server.authorise` (first identifications outside the gate, recorded state
   under the read side). The upload reads and inspects the body with no gate
   held, then `commitUpload` takes the read side, builds the authority again
   (`authoriseLocked`), re-checks the thread's visibility, and only then
   checks the totals, renames the file into place and inserts the record. A
   transition (write side) is entirely before that and refuses it, or after
   it. The download reads the policy generation before authorising and
   serves through `guardedWriter`: before the headers, and before every
   chunk of at most 32 KiB, if the generation moved or a minute passed, the
   authority is built again (no gate held) and visibility re-checked. Refused
   before the headers: `404 not_found`, no byte of the attachment and none of
   its headers; refused later: the rest is not written and the connection is
   cut. The last cancellable point is the check before the final chunk.
   `Cache-Control: no-store` on every answer (full, range, 304).

Should-fix items: WebP is refused (`415 webp`) until it can be decoded
fully, including a header-valid truncated payload. Not done: a recording of
a real agent receiving an image (needs the real CLI), the browser walk, and
draft preservation on a refused send (the page's).

## Contract for the page

`capabilities` in the hello:

- `attachments`: true when the hub's switch is on and it has an attachments
  directory; then `limits` is sent:
  `{"maxAttachments":100,"maxImageBytes":3500000,"maxImageEdge":2048,
  "maxInlineBytes":20971520,"maxThreadBytes":268435456,
  "unsentTtlSeconds":86400,"imageTypes":["image/png","image/jpeg","image/gif"],
  "files":false}`
- `login`: the signed-in login for this socket; `nodeRole`: `person` (an
  enrolled device) or `worker` (a machine that runs agents, or any device
  not enrolled). Both come from the caller built for the hello; both are
  `""` in a hello sent before one could be built (approval `paused`).

`POST /api/threads/{id}/attachments`: multipart, one file part, optionally
preceded by a field `kind` = `image`. Page Origin required.
`201 {"id","name","mime","size","kind":"image"}`. Refusals
`{"error","code"}`: 403 `forbidden` (no Origin); 404 `not_found` (thread
missing or not visible, also when access was lost during the upload); 400
`bad_request`, `empty`; 413 `too_large` (over 3.5 MB); 415 `files_off`
(anything not an image, or `kind=file`), `webp`, `not_an_image`,
`type_mismatch`, `bad_image`, `svg_not_image`, `heic`; 422 `image_size`
(edge over 2048 px); 429 `unavailable` (8 uploads in flight); 503
`unavailable` (switched off, or the caller could not be checked); 507
`quota`.

`GET /api/attachments/{id}`: the bytes, to whoever may see the thread (an
unsent upload: its uploader only); anything else is 404 `not_found`.
Headers: the sniffed image type, `Content-Disposition: inline`,
`Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`,
`X-Content-Type-Options: nosniff`, `Cache-Control: no-store`, `ETag`.
Ranges and conditional requests are answered.

`message.send` with `"attachments": ["att…", …]` (each the caller's upload to
that thread, unclaimed): the user item lists the refs with `inline: true`;
the agent gets image blocks then the text. Refusals: `not_found` (missing,
another's, another thread's), `conflict` (sent with another message),
`invalid` (a file, over the inline budget, attachments off, or a steer).

## The switch

`pilotAttachments` in `internal/httpapi/chat_attach.go`, a constant, as in
B12, read by `Chat.attachmentsOn` together with the attachments directory
the hub always opens. It is **false** on this branch: the hello says
`attachments: false`, the upload answers 503 and a send with attachments is
refused before the manager. Turning it on is changing it to true.
`ChatOptions.AttachmentsOn` (and `chatwire.Options.AttachmentsOn`) turns it
on for the tests only; it is not read from the environment.

## Tests

`internal/httpapi/chat_attach_test.go`: `TestUploadImage`,
`TestUploadHostileNames`, `TestUploadRefusals` (files, `kind=file`, SVG,
WebP among them), `TestUploadThreadTotal`, `TestServeAttachment` (no-store
on 200, 206 and 304; markup stored earlier served as a sandboxed download),
`TestUnsentUploadIsTheUploadersAlone`, `TestSendWithImage`,
`TestSendRefusesAFile`, `TestSendRefusesForeignAttachments`, the sweeper
tests, `TestAttachImageBytesNeverUnderTheGate` (finding 1: the image is
never opened while the dispatch gate is held; a refused turn sends no byte),
`TestUploadRevokedBeforeCommitLeavesNothing`,
`TestDownloadRevokedBeforeServeSendsNoByte`, `TestDownloadAfterRevocation`
(finding 3). `internal/attach` `TestInspect` (WebP cases).
`internal/agent` `TestHelloFrameCallerShape`; `internal/httpapi`
`TestHelloSaysLoginAndNodeRole`. `test/chatflow`
`TestHubMessageWithAttachments` (image end to end, file refused, nothing on
the machine, no `--add-dir`), `TestHubWithdrawnMessageSendsNoImage`.

Undo checks (each fix undone alone, its test run, restored): commit without
the fresh authority -> the paused upload gets 201; download check always
passing -> the held download gets 200; `private, max-age=3600` -> the
no-store assertions fail; the image read moved under the gate -> the gate
test fails; files accepted -> `TestUploadRefusals` fails; WebP accepted ->
the WebP cases fail.

## For the reviewer

- Files are deferred, not delivered. Delivering them needs placement on the
  leased, verified transport with authority through each bounded handoff and
  restart-surviving cleanup (findings 1 and 2 as written).
- Holding the read side through the upload's rename and store insert is the
  same shape as the commit gate's `CommitBatch`.
- A deleted thread's attachment rows go with it in the store; their files
  are then recordless and the sweeper removes them after an hour.
