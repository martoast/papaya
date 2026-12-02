# Progress — Neon (`chat-infra`)

## Done
- **B1 (`sshx.OpenExec`, `Pool.AddOnDeath`, fake sshd real exec):**
  - Added `internal/sshx/exec.go` (`OpenExec`, separate stdin/stdout/stderr, `CloseStdin`, `Client`, `Wait`, `Close`).
  - Added `Pool.AddOnDeath(DeathFunc) func()` in `internal/sshx/pool.go` while keeping legacy `Pool.OnDeath` compatible.
  - Added `SSHServer.EnableRealExec()` in `test/harness/sshserver.go` for non-PTY exec requests with separate stdout/stderr, real exit codes, and clean process-group teardown.
  - Tests pass: `go test -timeout 30s -v ./internal/sshx/...` (`1.998s`).
- Replied to Sol's teams & multiplayer review in `docs/chat/reviews/neon-teams-reply.md`.

## In progress
- **B2 (`cmd/papaya-runner`):** segmented log (`events.<firstSeq>.ndjson`), 32 MB line reader, JSON Pointer redaction, persistent write-id dedupe, writer generations, unix socket `runner.sock` (supporting both `attach` and future `mcp` local clients), `start`/`attach`/`list`/`stop`/`version`, `--state-dir`, and R6 `idle_ok` close rule.

## Blocked
- None.
