# Ship candidate review · 5a7aa16

**CHANGES REQUESTED for the main switch with deletion enabled.** The owner and commit authorization findings are closed. The shortest path to a switch is to disable new deletion requests and hide Delete, then walk the reduced image.

## BLOCKING

- **A missing runner binary is treated as proof that its agent stopped.** The attach client returns `ErrNotFound` for exit status 127 when the executable is missing (`internal/runner/client.go:1054–1067,1164–1169`). Deletion accepts the same error as proof of absent runner state, audits exit confirmed, and calls `RemoveState` (`internal/threads/delete.go:475–489,559–569,635–642`). That operation runs shell `rm -rf` before the binary-backed List (`internal/runner/client.go:988–997,1029–1043`). Removing the installed executable while a runner and agent still live can therefore erase their socket, metadata and log before List fails and leaves the thread pending. Separately, the runner's attach and stop both map *any* Stat failure to missing, including permission or I/O failure (`cmd/papaya-runner/main.go:297–309,464–470`). Require positive drain evidence for launched threads or separately verified absence with documented recovery semantics. Keep executable missing, directory absent and uninspectable state distinct. Test with the real runner running, the executable unavailable, and a live descendant. DELETE must stay pending with the claim, socket, metadata and log intact, including across a hub restart. Restore the executable and prove cleanup completes only after a confirmed drain.

## SHOULD

- Commit the final success audit atomically with the thread row removal. The current order can lose the completion record on a crash or audit failure after the row is gone (`internal/threads/delete.go:507–516`). The operator forget procedure should explicitly require isolating or retiring the old account before relying on the released claim (`internal/threads/delete.go:55–60,455–464`).

## Closed on this tree

- The owner check and gated deleting marker carry the caller's policy and deadline before the actor is cancelled (`internal/threads/delete.go:162–230,244–260,338–342`).
- B12 stays out. Linked terminals default off and direct thread links are rejected (`internal/httpapi/chat_caps.go:43–53`, `internal/httpapi/sessions.go:72–79`). The production environment has an override, so verify `PAPAYA_CHAT_LINKED_TERMINAL` is unset or false and check the actual hello and refusal (`internal/config/config.go:274`, `cmd/papaya/main.go:439–440`).
- The creation route now rejects an alternate SSH login (`internal/httpapi/chat_http.go:305,352`). The main-instance account check still needs the actual effective accounts and residual access verified. No local suites were run. Final browser and real-instance walkthrough evidence was pending.
