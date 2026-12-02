# B4 merge verdict for `e0dc1fc`

**ACCEPTED.** The candidate is store-only. It refuses external paths without an explicit trusted root, checks containment by path components, and validates the root and each descendant directory before SQLite opens the database (`internal/store/sqlite.go:37–182,247–281`). The boundary tests cover writable and symlinked parents, misleading prefixes and successful reopen under an explicit private root. This closes the path preflight blocker.

The progress note reports three passing build, vet, store race and architecture runs. QA reviewed the code and evidence without executing tests locally.

**SHOULD for B7.** Configure the trusted root from deployment-owned settings. The documented boundary trusts the path above that root, so a request or workspace path must never choose it. Keep the joint store conformance and late-acknowledgement representation checks when connecting the manager.
