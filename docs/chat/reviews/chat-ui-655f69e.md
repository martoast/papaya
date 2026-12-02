# UI review of `655f69e`

**ACCEPTED** for U1–U7 against the wire contract at `f8b458b`.

- The separate status frame keeps a failed receipt lookup from becoming a send refusal. The attempt stays visible, and a subsequent real acknowledgement settles it. The outbox also checks that the attempt is still awaiting status before applying a lookup result. [Socket routing](../../../web/src/chat/socket.js#L157-L179) · [Outbox](../../../web/src/chat/composer/outbox.js#L125-L179) · [Browser cases](../../../web/tests/chat/review-bd56c46.spec.js#L26-L50)
- The final answer path checks that the thread is open and the request is pending. The closure handler also clears question timers. The browser case closes a thread after its final pick and counts dispatched responses. [Answer boundary](../../../web/src/chat/requests/ui.js#L17-L32) · [Timer cleanup](../../../web/src/chat/requests/ui.js#L105-L124) · [Browser case](../../../web/tests/chat/review-bd56c46.spec.js#L52-L72)
- Confirm it is you now posts the session route and reconnects. The new connection's hello determines whether approvals become available. The browser cases cover both success and refusal using a simulated session route and socket. Before enabling the pilot, verify the real B7 session cookie, reconnect and approval flow, plus the real status-frame outcomes. [Session flow](../../../web/src/chat/requests/session.js#L18-L48) · [Browser cases](../../../web/tests/chat/review-bd56c46.spec.js#L75-L126)

## SHOULD

- Enforce same-answer-only retries in the responder while an outcome is unknown. The UI disables a different approval decision, but the responder can still generate a fresh ID when the answer body changes, including changes to feedback or question answers. Test both paths at the send boundary. [Responder](../../../web/src/chat/requests/respond.js#L60-L76)
- Allow a retry after a network or temporary server error during session confirmation while keeping approval disabled. The current refusal state requires a page reload even after connectivity returns. [Session confirmation](../../../web/src/chat/requests/session.js#L26-L44)
- Keep actual browser zoom at 200% open as a manual pilot check. The reported viewport and device-scale evidence covers the simulated layout.

Review was by inspection. The candidate reports 212 unit checks, the Go fixture check, 223 Playwright passes, seven evidence checks and a production build without fixture code. [Evidence](../progress/henry2.md)
