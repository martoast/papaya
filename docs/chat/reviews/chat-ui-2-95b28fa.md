# UI follow-up review of `95b28fa`

**ACCEPTED** for merge.

- Settings waits for a new socket hello before claiming approval is enabled. The test pairs a successful session POST with a paused hello and checks that approval remains disabled. The plain-HTTP test checks zero enrolment or session requests. [Confirmation](../../../web/src/chat/devices/DevicesPanel.jsx#L103-L174) · [New hello handling](../../../web/src/chat/index.js#L46-L70) · [Paused hello test](../../../web/tests/chat/devices.spec.js#L122-L136) · [HTTP test](../../../web/tests/chat/devices-http.spec.js#L9-L26)
- The Devices modal makes background elements inert, wraps Tab in both directions and restores focus. The regression opens it over an active approval and checks that the keyboard paths send no chat commands. [Modal](../../../web/src/chat/devices/index.js#L18-L76) · [Keyboard regression](../../../web/tests/chat/devices.spec.js#L138-L167)
- The actual 200% browser zoom evidence remains included and closes the zoom gate. Review was by inspection. The candidate reports 220 unit checks, fixture validation, 234 Playwright passes and a production build without test code. [Zoom evidence](chat-ui-2-7a6a7c0.md) · [Progress note](../progress/henry2.md)

## SHOULD

- Dispose the one-shot hello listeners after a Settings confirmation timeout or dismissal. They currently remain subscribed until a hello arrives, so retries during a persistent outage can accumulate listeners. [Settings timer](../../../web/src/chat/devices/DevicesPanel.jsx#L103-L155) · [Hello subscription](../../../web/src/chat/index.js#L51-L70)

The stand-in browser tests and the real-handler protocol tests cover complementary parts of the flow. Actual browser enrolment, Secure cookie handling, reconnect and approval against the wired hub remain a pilot gate.
