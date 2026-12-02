# UI follow-up review of `7c799eb`

**CHANGES REQUESTED**

The web tree at `cb39da8` matches the reviewed code. The two earlier follow-ups pass review. The responder refuses a different body while an answer is unknown, and the chat confirmation action permits retries for transient failures. Review was by inspection. The candidate reports 219 unit checks, fixture validation, 230 Playwright passes and a production build without test code.

## BLOCKING

1. **Settings reports approval authority before the new socket confirms it.** The panel enters its success state on the session POST alone and then requests a reconnect. A blocked Secure cookie, failed reconnect, or a new hello reporting paused or other_device can leave Settings saying that approvals are on while the cards remain disabled. Use the new connection's hello as the confirmation signal, or limit Settings to reporting that confirmation was requested until a socket verifies it. On plain HTTP, block submission of the one-time proof and confirmation request and give the person the HTTPS next step. Cover a successful POST followed by a non-authorizing hello, and verify that the HTTP page sends neither sensitive request. The current Settings test expects success on the POST result. [Confirmation](../../../web/src/chat/devices/DevicesPanel.jsx#L82-L114) · [HTTP notice and form](../../../web/src/chat/devices/DevicesPanel.jsx#L227-L272) · [Browser test](../../../web/tests/chat/devices.spec.js#L63-L92)

2. **The Devices modal leaves the underlying approval controls reachable by keyboard.** It moves focus to the heading and intercepts Escape, but has no Tab containment or inert background. A keyboard user can leave the modal and reach actionable chat controls while the modal is still up. Use the app's modal focus boundary or contain focus and disable interaction with background controls until dismissal. Test Tab and Shift+Tab at both ends with a pending approval underneath. Verify zero chat commands while the panel is open and focus restoration on dismissal. [Modal lifecycle](../../../web/src/chat/devices/index.js#L18-L44) · [Existing approval flow test](../../../web/tests/chat/devices.spec.js#L134-L167)

Actual 200% browser zoom remains open. The end-to-end browser enrolment test uses simulated B7 routes. Keep the real enrolment, session cookie and reconnect flow as a pilot gate.
