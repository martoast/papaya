# Pilot packaging review of `c921c52`

**CHANGES REQUESTED**

The new operator section supplies the recovery commands, the expected delay, and the audit query. Two findings remain from the previous packaging review. Reviewed by inspection.

## BLOCKING

1. **The runner build loop still permits an incomplete release image.** The Dockerfile is unchanged from `2743edc`. An earlier cross-build can fail and a successful final build can still return success for the loop. Make every build failure fatal, assert the full executable output set, and provide image-build evidence for both runner-enabled and default builds. The reported Go cross-build evidence bypasses this loop. [Build loop](../../../Dockerfile#L45-L56) · [Reported evidence](../progress/neon.md)
2. **The first quarantine instruction still conflicts with the recovery steps that follow.** It sends the person to an enrolled browser with a live session, then correctly explains that HTTP acceptance is refused during the pause. Point that first instruction straight to the hub-host operator recovery. Also qualify the guide as a pilot procedure that requires verified production runner wiring and the real browser checks. [Quarantine and operator recovery](../pilot-try-out.md#L88-L127)
