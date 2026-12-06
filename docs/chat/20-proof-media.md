# 20. Proof media: pictures and videos an agent shows in its chat

Alex: "send the proof here in papaya chat so that I can see it ... that is the
end of the flow: you show the user the image or video here in the chat so they
can review it."

Branch `proof-media` (off `integ2`). Review request for Sol: section 20.6.

## 20.1 Two sources

1. **Pictures a tool returned.** A browser tool's screenshot (Colibrí, any MCP
   tool) comes back as an image block in the tool result. The adapters cut
   these out (`agent.ToolImages`):
   - Claude: `tool_result` content `{type:image, source:{type:base64, media_type, data}}`.
   - Codex: MCP results `{content:[{type:text},{type:image, data, mimeType}]}`.
     Before this branch, Codex stored the whole result JSON, base64 included,
     as the tool's output. Now the output is the text only.

   Each picture is decoded, capped (10 MB each, 8 per result), and typed from
   its bytes (`http.DetectContentType`: PNG, JPEG, GIF, WebP; anything else is
   left out and counted in `Tool.ImagesOmitted`). Each gets a deterministic
   id: `med` + 32 hex = sha256(thread, item, n). The item names the picture in
   `Tool.Images`, and the bytes travel beside the item as `Update.Blobs`,
   never inside it. The batch stores the blobs (`Config.StoreMedia`) before
   it commits the item. A picture that cannot be stored is dropped from the
   item and counted as omitted, so an item never names bytes the hub lacks. A
   replay gives the same ids, and storing an id again does nothing.

2. **Files the agent shares**: `papaya-share <file> [caption]`. This is a
   script on the agent's PATH (`<thread dir>/bin/papaya-share`, written by the
   runner at launch) that runs `papaya-runner share`. That command:
   - checks the file locally (regular file, not empty, at most 50 MB, PNG,
     JPEG, GIF or MP4 by its bytes) so the refusal is quick and clear;
   - calls the hub's `share_file` MCP tool over runner.sock, with the same
     process token as `papaya-runner mcp`.

   `share_file` is also listed to agents as a Papaya tool. On the hub
   (`httpapi/chat_peers_share.go`), the hub:
   - fetches the file from the thread's machine, as the thread's account,
     with `papaya-runner fetch --max 50MB --root <dir> -- <name>`. The fetch
     opens a regular file only and follows no symlink: openat2
     RESOLVE_BENEATH on Linux; a new macOS implementation uses openat
     O_NOFOLLOW|O_NONBLOCK plus fstat, for a name directly in root;
   - types the file from its bytes (PNG, JPEG, GIF, MP4; nothing else);
   - stores it as media;
   - adds a hub-authored item of the new type `media`, `{file, caption}`, at
     `managerPos`, through `Manager.PostMedia`, which needs a live process;
   - allows at most two shares in flight on the hub, since each holds up to
     50 MB in memory.

   The caption is one line: control and format characters are dropped, and
   it is at most 500 runes long.

   The CLI prints `shared: <name> (shown in the chat)`. On a refusal it
   prints the reason and exits 1.

## 20.2 Storage

- A `media` table: id, thread (FK, ON DELETE CASCADE), owner, item, source
  (`tool` | `shared`), name, mime, size, sha256, path, created_at. It is
  created idempotently outside the numbered schema steps, so `user_version` is
  unchanged and a rollback is safe. It exists whether or not attachments are
  on (they are off on Alex's hub).
- Files are kept in `<state>/chat/media/`, a 0700 directory with 0600 files
  named by id (`attach.OpenDirOf` with `agent.ValidMediaID`), separate from
  attachments so the attachment sweeper never touches them.
- The sweeper (on the same ticker) removes media files that no row names,
  once they are older than the partial-upload TTL. A deleted thread's rows go
  by cascade, and its files go on the next sweep.

## 20.3 Serving

`GET /api/media/{id}` uses the attachment route's machinery:
- `attachAuthority`;
- visibility: whoever may see the thread, otherwise 404 exactly as for an
  unknown id;
- the generation re-check while serving (`serveCheck`, generalised from
  `downloadCheck`);
- `guardedWriter`;
- `http.ServeContent`, so ranges and conditional requests work and video
  seeks.

Headers:
- `nosniff`;
- `no-store`;
- `Content-Type` from the stored (sniffed, allowlisted) type only;
- `inline`;
- `Content-Security-Policy: default-src 'none'; frame-ancestors 'none'`.

A stored type outside the allowlist is never served. The route is on whether
or not attachments are.

## 20.4 Page

- A tool row with pictures shows the thumbnails under it, without opening
  the row. A tap opens full screen (the attachment viewer). A note appears
  when pictures were omitted.
- A tool with pictures and a `media` item never fold away with a finished
  turn.
- A shared video is `<video controls playsinline preload="metadata"
  src="/api/media/{id}">`. The session cookie authenticates it, and the
  page's CSP already has `media-src 'self'`. A shared picture is a thumbnail.
  The caption is shown under both.

## 20.5 Tests

- Adapters:
  - Claude: a tool result with a picture and an SVG-as-PNG gives one blob
    and one omitted, with no base64 in the item; a replay gives the same id.
  - Codex: an MCP result gives text output and a blob.
- Store: sqlite with attachments on and off, plus memstore. Insert-or-ignore,
  every field round-trips, rows cascade with their thread.
- Hub:
  - serving (headers, range, 404 for others and for hostile ids, with
    attachments off);
  - store idempotence and refusals;
  - the sweep;
  - end to end, a fake agent's screenshot goes through the real Claude
    adapter, is kept, and is fetched;
  - `share_file`: picture and video shared with a caption; HTML-as-PNG,
    over 50 MB, missing, relative and unclean paths refused; served only to
    the thread's people.
- Peers: share_file argument checks. Runner: the CLI against a fake
  runner.sock (call shape, output, the hub's refusal, local refusals), the
  PATH script (quoting), and fetch `--max`.
- Page: fold-rule unit test; fixture `17-proof-media.json`; Playwright
  `proof-media.spec.js` (desktop and phone).
- Real-CLI (`-tags realcli`): Claude with `CLAUDE_CODE_ENTRYPOINT=local-agent`
  still connects the Papaya tools.

## 20.6 For Sol

Please review the branch with these points in mind:

1. **The runner log keeps the agent's raw base64.** The runner log on the
   machine is the source of truth, so a tool result's picture stays there in
   base64 as the agent wrote it. The hub keeps it only as a media file. Henry
   accepts this for v1. Is it acceptable to you?
2. **Fetching by path on the machine.** The hub fetches any path the thread's
   account can read, not only files under the thread's folder. Colibrí
   records outside the folder. Only a regular file of an allowlisted type up
   to 50 MB is kept, and only the thread's own people see it. The agent could
   already read the file, so no new reach is given to the agent. Is
   containment to the account, rather than the folder, enough?
3. **The macOS fetch.** It accepts only a name directly in root, using openat
   with O_NOFOLLOW|O_NONBLOCK, fstat, and reads made blocking again. Is this
   good enough without O_PATH?
4. **MP4 is typed by Go's sniffer**, which needs an `mp4x` brand. Plain
   QuickTime `.mov` (brand `qt  `) is refused. Should it be?
5. **Media visibility is the thread's.** Unlike an unsent upload, there is
   no uploader-only stage. Is that right for agent-produced files?
