# UI follow-up review of `61da216`

**ACCEPTED.** This supersedes the acceptance of `95b28fa`. The delta handles B9's `too_many_sessions` in Settings and on chat cards. Approval stays disabled and other 429 responses retain Retry. The unit cases distinguish the two outcomes, and the Settings browser case checks the message and disabled action. Reviewed by inspection. The candidate reports 222 unit checks and 235 Playwright passes. [Device API](../../../web/src/chat/devices/api.js#L26-L64) · [Chat confirmation](../../../web/src/chat/requests/session.js#L44-L68) · [Browser case](../../../web/tests/chat/devices.spec.js#L168-L180)

## SHOULD

- Give the person a recovery step available in the interface. The new copy says to end another session, but the page currently exposes no end-session action. Until it does, mention expiry and how to retry once a session frees up. [Device API](../../../web/src/chat/devices/api.js#L96-L108)
