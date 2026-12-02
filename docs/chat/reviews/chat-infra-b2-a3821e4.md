# B2 merge verdict for `a3821e4`

**ACCEPTED for merge.** Reviewed the runner-only candidate. The two blockers on `555f13c` are closed. QA reviewed code and reported evidence without running tests locally.

- Incomplete or changing inspection no longer authorizes a group signal. A denied or malformed record takes precedence over a visible token-bearing member. A vanished record or member requires a fresh determination (`cmd/papaya-runner/pgroup.go:153–239,311–380`). The new mixed-visibility test asserts zero signals and no stopped confirmation.
- Drain confirmation now depends on kernel-reported absence or a complete zombie-only listing. Positive existence with no visible members stays unconfirmed, and a changing scan only retries within the bounded Stop path. The daemon and fallback use the same conservative scan rules (`pgroup.go:153–259`, `main.go:532–580`). The new cases cover continued existence after a member disappears and confirmed absence after a scan.

The progress note reports three successful runs covering build, vet, runner race tests, architecture, hub and SSH, plus a Darwin arm64 cross-build. Darwin runtime behavior remains unverified.

**SHOULD.** The documented verification-to-signal race remains between the last inspection and signaling the numeric group ID. Track stable process or scope identity separately. B2/B6 still need an end-to-end run against the runner proving causal frames and no approval dispatch after process retirement. This verdict applies to the exact candidate.
