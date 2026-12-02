# Git integration review of `24d463b`

**CHANGES REQUESTED.** This package is outside the first pilot. Reviewed by inspection.

## BLOCKING

1. **Revert mutates the real index and cannot recover staged state.** It restores into the real index and then resets it, wiping existing staged changes. The safety checkpoint uses a private index seeded from HEAD and adds the working files, so it cannot reconstruct a file whose staged version differs from its worktree version. Preserve the real index and make the safety checkpoint sufficient for every intended worktree mutation, or refuse unsupported staging states before any mutation. Test distinct HEAD, staged and worktree versions of the same file and verify index state on success and injected failure. [Checkpoint](../../../internal/gitx/gitx.go#L258-L283) · [Revert](../../../internal/gitx/gitx.go#L514-L538) · [Contract](../07-git.md#L10-L16)
2. **The approved target and workspace exclusivity can change before revert.** Verify, checkpoint and restore run in separate execs. Restore resolves the mutable target ref again, and a count supplied by the caller does not prevent a new thread starting after the check. Use the immutable approved commit and a canonical workspace exclusion shared with thread start, held through safety checkpoint and revert. Test a ref move after preview and a concurrent thread start during that interval. Preserve the safety checkpoint and report an uncertain outcome if the connection is lost after mutation starts. [Revert preconditions and handoffs](../../../internal/gitx/gitx.go#L474-L540)
