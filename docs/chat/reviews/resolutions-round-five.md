# Fifth-round resolution check

Reviewed Part 6 at `ef2e466`. Acceptance here closes design findings. Each implementation still needs exact-SHA evidence.

- **R1 — ACCEPTED.** Bounded stdin writes and a stop path outside the append lock settle the liveness design. In runner review require bounded pending output, a stalled-stdin case, and proof that stop interrupts the actual write promptly. Keep uncertain outcomes distinct from delivery. (`12-review-resolutions.md:732–750`)
- **R4 — ACCEPTED.** Classify a metadata-only descriptor, reopen the same verified object for reading, and refuse on unsupported platforms. Verify confinement beneath the pinned root and zero I/O opens of substituted special files. (`12-review-resolutions.md:752–766`)
- **T3 — ACCEPTED.** Durable closing denies execution to both claimants until confirmed drain and the retention decision. Test concurrent launches, restart during drain, and an unreachable machine whose reassignment remains blocked. (`12-review-resolutions.md:768–784`)
- **Phase 0b — ACCEPTED as an authorization design.** Exact installed registration, live process, allowlisted tool and policy at invocation address the remaining gate. Prove that the registration identity is trustworthy and that look-alike, stale and revoked calls cannot receive automatic permission. Human decisions remain at T1. (`12-review-resolutions.md:786–805`)
