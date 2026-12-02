# B7 review of `a848e06`

**ACCEPTED** for merge.

The restart blocker from `d3111be` is closed. Startup marks persisted targets unverified before serving. Session minting and caller-authorized commits remain paused while verification is outstanding, and target acquisition refuses records that lack verification in this run. The independent quarantine marker preserves a known mismatch even if saving settings failed and the endpoint later matches again. Recovery uses an explicit audited operator transition. [Startup and commit gate](../../../internal/httpapi/chat.go#L510-L602) · [Target acquisition](../../../internal/httpapi/chat_target.go#L122-L165) · [Marker and recovery](../../../internal/httpapi/chat_restart.go#L91-L207)

The regression covers failure of both persistent writes, restart on the same state, refusal before verification, and continued pause when verification cannot establish trust. Separate cases cover a durable marker with a matching endpoint, the final startup hello after all targets verify, and operator recovery. Review was by inspection. The progress note reports two passing race runs and 100 repetitions of the new tests. [Restart tests](../../../internal/httpapi/chat_review5_test.go#L125-L294) · [Evidence](../progress/henry-b7.md)

## SHOULD

- State the operator request delay in the try-out instructions. A request is applied at startup or during verification, which can take up to one verification interval on a running hub. Show how the operator confirms the audited outcome.

The verified production runner binding, real B7 browser enrolment and approval flow, real status outcomes, and B8 end-to-end run remain pilot gates.
