# Chat wiring review of `618c51d`

**CHANGES REQUESTED**

The earlier live-attachment blocker is closed for queued writes. The sender uses stored authority and the hub holds the policy gate through Write. The startup epoch invalidates pre-restart authority. The real-runner tests cover session revocation, device removal, clock expiry, and a queued message from an ended session, with recovery through a fresh session. Review was by inspection. The candidate reports ten race runs of chatflow, two clean full runs and a third full run with a runner timing failure that passed on rerun. [Dispatch policy](../../../internal/httpapi/chat.go#L538-L607) · [Startup epoch](../../../internal/chatwire/chatwire.go#L256-L272) · [Integration tests](../../../test/chatflow/hub_revoke_test.go)

## BLOCKING

1. **A revoked queued run can still launch a full-access process before the write gate rejects its message.** The actor sees a pending turn, derives the launch mode from the stored run, then provisions and starts the process. That path does not check the run's current authority at Start. On a fresh or stopped runner, a revoked or expired full-access run can therefore cause an agent launch with bypass permissions, including startup behavior, even though the eventual input is withheld. Apply the same stored authority rule at the runner Start handoff, with revocation ordered against it. On refusal, settle the pending turn and cancel that run without launching. Keep read-only attach and replay available so existing delivery evidence is reconciled before deciding that a launch is needed. Test a stopped or absent runner with a full-access turn held before Start, revoke or restart, release, and verify zero Start calls for that run, no new process record, and successful fresh authorized work. [Launch mode and job selection](../../../internal/threads/actor.go#L612-L702) · [Provision and Start](../../../internal/threads/actor.go#L756-L792) · [Full-access launch flags](../../../internal/agent/claude/launch.go#L98-L121)

Actual browser enrolment, session reconnect, approval and send-status recovery against the wired hub remain pilot gates.
