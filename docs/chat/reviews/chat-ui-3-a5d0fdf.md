# Stop interface review of `a5d0fdf`

**CHANGES REQUESTED**

The forced-stop row distinguishes running, stale and completed. The composer recovers from the stale transition and keeps the unconfirmed stage after the second request is refused. The reported browser test covers all three sequences. Review was by inspection. The candidate reports 226 unit checks, fixture validation, 236 Playwright passes and a production build without fixture code. [Composer](../../../web/src/chat/composer/Composer.jsx#L185-L205) · [Browser test](../../../web/tests/chat/force-stop.spec.js#L42-L98)

## BLOCKING

1. **A plain Stop still reads as a completed interruption before the run ends.** The helper's own comment correctly says the hub writes a completed plain interrupt item when the stop is asked for, while the run's end records the outcome. The row then maps that item to “Stopped” or “You stopped” without checking the run. In a slow or ignored stop this can show a completed interruption next to an agent that is still running. Use “Stop requested” for the plain request item and let the run's own terminal event state the outcome, or derive the final wording from the run's terminal state. Add a browser assertion after the hub emits the completed plain interrupt item and before exit or force escalation. It must show the request and the still-active run without claiming that it stopped. [Row wording](../../../web/src/chat/rowText.js#L103-L125) · [Timeline row](../../../web/src/chat/timeline/items.jsx#L369-L374)
