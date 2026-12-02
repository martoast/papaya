# UI follow-up review of `55a12cd`

**ACCEPTED** for merge. This supersedes `61da216` and preserves the accepted session-cap behavior. B9 `89d05f4` remains accepted.

The refresh helper removes every listener on the first qualifying hello or cancellation. Settings invokes cancellation on timeout, retry, and dismissal once it has begun waiting for a hello. The unit tests verify cleanup across two sockets, 25 consecutive cancellations, and a late hello after cancellation. Review was by inspection. The candidate reports 225 unit checks, fixture validation, 235 Playwright passes and a production build without test code. [Settings lifecycle](../../../web/src/chat/devices/DevicesPanel.jsx#L103-L161) · [Refresh helper](../../../web/src/chat/sessionRefresh.js#L14-L45) · [Unit tests](../../../web/src/chat/sessionRefresh.test.js#L23-L60)

## SHOULD

- Cover dismissal while the session POST is still outstanding. Cleanup currently runs before the resumed request can install its hello listeners and timer. Skip the panel's waiter after dismissal while still refreshing the connections if the session was minted. [Async confirmation](../../../web/src/chat/devices/DevicesPanel.jsx#L103-L157)

The real browser flow against the wired hub remains a pilot gate.
