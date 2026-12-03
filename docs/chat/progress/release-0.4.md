# Release 0.4: integration branch `release-0.4`

Plain merges only (no rebase, no history rewritten, nothing pushed). Each
merge was built and its affected packages run before the next.

## Merged, in order

| # | Branch | SHA merged | Merge commit |
|---|---|---|---|
| 0 | `origin/chat-wire-r5` (branch base) | `3da36e0` | — |
| 1 | `origin/chat` | `4b66b08` | `a079b39` (clean, before this note's work) |
| 2 | `origin/chat-core-b11` | `921c8e5` | `319ee04` |
| — | release test for b11 on r5 | — | `5d9f408` |
| 3 | `origin/chat-infra-termcwd` | `5ccd769` | `8d5a893` |
| 4 | `origin/chat-ui-5` | `6b4dda7` | `445bb63` |
| 5 | `origin/chat-ui-6` | `fe22f49` | `14e23a7` |
| 6 | `origin/chat-core-b12` | `e86967a` | `0a71827` |

`origin` was fetched immediately before each of merges 3 to 6. chat-ui-5
includes `6b4dda7` (the hub's `thread.attention`, `queuedCount` and
`machine.chat`). chat-ui-6 is not based on the head of chat-ui-5 (it lacks
`a2af296` and `6b4dda7`); it merged with it without any conflict, so it is
in (the task's condition).

Nothing was left out.

## Conflicts, file by file

chat-core-b11 (into r5 + chat):

- `cmd/papaya/main.go`: both options passed to `chatwire.Options`:
  `ChatMachines` (r5) and `IdleCloseAfter` (b11, with its 0 -> never rule).
- `internal/chatwire/chatwire.go`: `Options` has both `ChatMachines` and
  `IdleCloseAfter`; the manager is built with r5's gates and b11's machine
  lookup, idle close and `ReleaseThread` (that part merged cleanly).
- `internal/config/config.go`: `Config` has both `ChatMachines`
  (`PAPAYA_CHAT_MACHINES`) and `ChatIdleClose` (`PAPAYA_CHAT_IDLE_CLOSE`);
  the parsing of both had merged cleanly.
- `internal/httpapi/chat_fixture_test.go`: `fixOpts` keeps r5's
  `transcriber`, `chatDefault`, `chatCeiling`, `staticHosts` and b11's
  `machines`.

chat-infra-termcwd:

- `internal/store/store.go`: the `Store` interface keeps b11's
  `ReleaseMachineAccounts` and termcwd's `MachineAccountOwner`.
- `internal/httpapi/chat_target.go`: imports of both `hub` and `runner`.

chat-ui-5, chat-ui-6: no conflicts (web files and notes only).

chat-core-b12:

- `internal/store/sqlite.go`: both b11 and b12 called their migration
  "schema v4". b11's (merged first) stays v4; b12's is renamed `schemaV5`,
  `currentSchemaVersion` is 5, and `migrate` applies v4 then v5. Only v3
  exists in the field; a database at either branch's own v4 exists only
  in development builds and is not supported.
- `internal/threads/actor.go`: in `connect`, the spec keeps b11's
  `IdleCloseSec` and records b12's `launchThread`/`launchOpt`; in
  `dispatch`, the write keeps r5's `runner.WithGateHeld` mark and sends
  b12's line with the images put in.
- `internal/threads/commands.go`: both new functions (`decideSettle`,
  `withAttachments`).
- `internal/threads/manager.go`: `Config` keeps `IdleCloseAfter`,
  `Machine`, `ReleaseThread` (b11) and `Attachments` (b12).
- `internal/httpapi/chat_fixture_test.go`: both sides' options and wiring
  (b12's fake machine and test gate into the config r5/b11 build).

## Semantic adjustments (no textual conflict)

1. **b11 against r5's lock order.** Idle close sends its hint
   (`Conn.SetIdleOK`) on the live attachment; deletion attaches,
   stops and removes the runner state with no gate held; settle's commit
   holds the commit gate only around `CommitBatch`. None acquires under a
   gate, so no code change was needed. Added
   `internal/threads/idle_delete_gate_test.go`:
   `TestIdleCloseResumeIsAnOrdinaryGatedLaunch` (the launch after an idle
   close runs on a lease, asks the launch gate twice about the resumed
   turn with its stored authority; a refusing gate at the resume starts
   nothing and records the row undeliverable; no acquisition under the
   gate) and `TestDeleteMeetsAQuarantineOutsideTheGate` (a deletion whose
   machine now answers as another endpoint quarantines it outside any
   gate, completes with the runner recorded unresolved, and a policy
   transition then completes promptly).
2. **termcwd against r5.** The linked terminal reaches the machine only
   through `Server.dialTarget`, which already refuses a gate-marked
   context; it runs from HTTP handlers and hub session goroutines, never
   under a gate. The chat machine selection is not consulted for terminals
   (r5's rule); a new step in `TestTerminalSessionFromThreadAlone`
   de-lists the machine, shows a new thread there is refused (403) and the
   owner's linked terminal still opens in the thread's folder.
   `test/termcwd_test.go` also needed: `HomeDir` on its stub account
   resolver (the interface grew it on the chat line), and its two machines
   selected for chat (the single-person pilot allows none of several by
   default).
3. **A data race in termcwd's linked acquirer**, seen once in 15 runs under
   `-race` after the merge: a hub session releases its connection from its
   run loop and from `Close` concurrently (`Session.releasePool`), and
   `TargetConn.Close` is not safe for that. `acquireLinkedTarget` now
   returns a `sync.Once` release. 40 runs clean afterwards.
4. **b12's launch spec lost b11's idle grace.** `provision` rebuilds the
   spec with the attachments directory, which dropped `IdleCloseSec`
   (the runner would then have waited its own 600 s default after the
   hint). The rebuilt spec now keeps it.
5. **b12 against r5's lock order.** The file copy runs after launch
   question 1 of the row is released and before question 2 is taken, on a
   connection acquired with no gate held (the pattern of r5's provision);
   the write under the gate stays on the attachment channel, marked;
   `Unplace` after a refusal runs after the gate's release (defers run in
   reverse). `RemoteDir` in `provision` acquires its own checked transport
   between `EnsureBinary` and question 2, no gate held. Covered by r5's
   retarget tests, b12's `TestHubMessageWithAttachments` and
   `TestHubWithdrawnMessagePlacesNoFile`, and the new
   `TestSendToADelistedMachinePlacesNoFile` (the gate refusing the turn,
   with the machine-not-allowed reason or untrusted, places nothing).
6. **b12's attachments in b11's deletion.** `threads.Config` has
   `RemoveAttachments`, wired by chatwire to `Chat.RemoveThreadAttachments`.
   The deletion calls it after the agent is stopped and the runner state
   removed (b12's `RemoveState` removes the machine's attachments directory
   with it), before the claim release and the store deletion. A failure is
   audited (`thread.delete.runner`/`unresolved`) and does not stop the
   deletion: the store deletion removes the rows anyway and the sweeper
   removes stored files with no record. Test:
   `test/chatflow/hub_delete_attach_test.go`
   `TestHubDeleteThreadWithAnAttachment` (real runner, through
   `DELETE /api/threads/{id}`: no machine directory, no runner state, no
   attachment row, no hub file).
7. **Launch flag on the resume.** `TestEveryLaunchGetsTheAttachmentsDirAndTheIdleGrace`:
   the first launch and the launch after an idle close both carry
   `--add-dir <the thread's attachments directory>` and the idle grace;
   the directory is made twice, never under the gate.
8. **Schema chain.** `TestMigrationFromV3AppliesV4ThenV5`: a v3 database
   with a thread and an attachment opens at v5 with b11's thread fields
   and b12's attachment fields at their defaults and b12's indexes present;
   b11's `TestThreadSidebarMigrationFromV3` and b12's store tests pass on
   the chain.

Refusal styles: settle/unsettle are socket commands answered with the
usual coded `ack` (`conflict` when the thread has work). `DELETE
/api/threads/{id}` answers `404 {"error"}` and `403 {"error"}` without a
`code`, like the other thread routes (`GET /api/threads`, history);
r5's coded refusals are on the enrolment, session and chat-machine routes
and on creation's machine refusals. The page reads only `error` there. Not
changed.

## Tests

All in the prescribed container form, the load checked before each run.

- After each merge: build, vet and the affected packages, all ok.
- Pre-b12 tree (`14e23a7`): the full command, every package ok.
- New tests repeated: the two b11 gate tests 30 times under `-race`; the
  termcwd test 40 times under `-race`; the b12 integration tests 3 times.
- Web unit tests (`node --test "src/chat/**/*.test.js"`, `npm ci` run once
  since `web/node_modules` was absent): 262 of 262 pass, before and after
  the b12 merge. No browser tests were run.
- Final tree: see "Final runs" below.

## Final runs

On the final code (`0a71827`; this note is the only later change):

- Full command (gofmt, `go build ./...`, vet, `go test -race -count=1
  ./internal/... ./cmd/... ./test/chatflow/...`, `go test ./test/arch/...`,
  `go test -race -count=1 ./test/...`), run twice: both `gofmt:[]`, build
  and vet silent, 26 `ok` lines, no failure, exit 0 (chatflow 71 s / 76 s
  and 67 s / 74 s; test 33 s and 31 s; store 38 s; httpapi 15 s and 13 s).
- `go test -race -count=5 ./test/chatflow/`: ok (327 s), exit 0.

No test failed in any run of this integration other than the termcwd race
in adjustment 3 (fixed), so no rerun-20 triage was needed.

## Private data check

The release checklist's grep for private names (machine names, tailnet
names, home paths, client names) prints one line, present on `main` already and unrelated to this work:
`docs/teams.md` line 62, the name of an Arch-based Linux
distribution in setup instructions, not a machine. Left as it is.

## For a reviewer to look at first

- `prepareSend` (b12) makes the thread's attachments directory on the
  machine when a message with files is sent, before any dispatch gate
  question; for a machine that has been de-listed (but is still verified)
  that creates an empty directory there. No file is placed (the gate is
  asked before any copy). A quarantined machine is refused by
  `DialTarget`. Not changed.
- `RemoteDir` in `provision` uses its own connection rather than the
  launch lease: allowed by r5's rule (no gate held), but it is a second
  dial per launch, and a retarget met there quarantines the machine before
  question 2 (which then refuses).
- The attachment-removal failure during deletion is audited under the
  `thread.delete.runner` action, b11's action for unresolved steps.
- chat-ui-6 was merged on a clean textual merge with chat-ui-5 though it
  was not built on chat-ui-5's head; no web source was edited; only the
  web unit tests were run.
