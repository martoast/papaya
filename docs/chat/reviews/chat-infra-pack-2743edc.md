# Pilot packaging review of `2743edc`

**CHANGES REQUESTED**

## BLOCKING

1. **A release image can silently omit an earlier runner build.** The shell loop neither exits on a failed build nor validates the output set. A failed first or second build followed by a successful final build can let the Docker stage succeed. Make every build failure fatal and verify that all three expected executable artifacts are present. Provide evidence from the image build with runners enabled and disabled. The opt-in Go cross-build checks individual binaries and does not exercise the Docker stage. [Docker build loop](../../../Dockerfile#L45-L56) · [Cross-build test](../../../internal/runnerbin/runnerbin_test.go#L89)
2. **The quarantine runbook directs the operator to a session the hub will refuse.** The guide prescribes accepting from an enrolled device with a live session while quarantine pauses approvals. Document the hub-host recovery command, when its requests are applied, and how to confirm the audited result. Mark the verified runner wiring and real browser checks as prerequisites to following the pilot instructions. [Operator guide](../pilot-try-out.md#L88-L98)

Reviewed by inspection. The candidate reports package, config, vet and architecture checks.
