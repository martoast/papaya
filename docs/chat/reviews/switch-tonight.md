# Main-instance switch review

**HOLD chat enablement on main with wiring `d039b30`. HOLD terminal-in-chat with `cb3eed8`.** The owner has authorized the release decision. These are the outstanding QA findings for the exact commits currently on the candidate branches.

## BLOCKING before switching

1. **Wiring `d039b30` can deadlock the hub's policy gate when the Start connection detects an endpoint change.** Start reacquires a checked transport while holding the read side. The mismatch path needs the write side to quarantine and cannot return. Acquire and verify the transport before taking the launch gate, then launch on that same transport without reacquisition. Prove a retarget between installation and launch returns boundedly, executes no Start, records quarantine and leaves policy operations usable. The second open wiring finding also applies to main: readiness and launch must agree on executable trust across explicit paths, PATH and fallback directories. Keep machines without verified readiness out of the chat rollout. [Exact-SHA wiring review](chat-wire-d039b30.md)
2. **Keep linked terminal disabled until it enforces the same verified account and owner.** The current route can turn admin read access to a member's thread into a shell under the member's SSH login, and ordinary terminal pooling can dial a different endpoint. The chat-linked route needs owner and claim checks, verified transport and effective UID checks at open and reconnect, and no caller override of the thread's target or folder. The release can retain ordinary human terminal fallback independently. [Exact-SHA terminal review](chat-infra-termcwd-cb3eed8.md)
3. **Removing teammates from settings does not establish single-person access by itself.** Verify the complete authorized principal set, including admins and tags. Check that removed users' live terminal and chat sockets are closed, their old tabs cannot be reopened, and their processes and other access to any account selected for chat are accounted for. Revoke legacy access or exclude that account from chat until it is known to be private to the owner. An old shell or agent can outlive its browser session. Do not assign the same effective account to another person during the pilot. [Account boundary](b7-scope-ruling.md) · [Cutover security gate](../16-cutover.md#165-the-security-gate-for-the-main-instance-stage-3)
4. **Verify rollback with the actual main state.** Record the previous image digest, make a consistent protected backup, and rehearse the old image opening the retained state or restoring that backup. An image toggle alone cannot undo settings, migrations, or changes to remote processes. Preserve the current instance and its terminal fallback until reconnection, host keys and roles have been checked. Before disabling chat during rollback, stop or account for affected runner processes while checked control is available. [Rollback procedure](../16-cutover.md#166-rollback-as-a-procedure)

## Release-branch walkthrough

Walk the exact built release on an isolated instance before the switch, using a real browser and agent. Record the SHA, image, actor and device matrix. Use a separately enrolled test device for approval. The owner's own enrolment waits for the owner.

1. Fresh browser, no remembered tabs. Use + to select a ready machine, reach the composer and send one message. See one readable stream and one stored answer. Reload and reopen via the sidebar.
2. Open a second chat on another machine. Verify readable labels, one navigation surface, visible statuses, and preservation of the first chat's draft and scroll position.
3. From a phone, find a pending approval, enrol using the real operator-code path, confirm over HTTPS, reconnect and answer exactly once. A worker and a browser without a current session are refused. Revoke a session with a response queued and inspect the real runner log for zero dispatch.
4. Stop a run. See Stop requested before exit, then the correct terminal outcome. Force-stop a stubborn run, confirm its process exited and send another message successfully.
5. Lose connectivity mid-stream and during a send. Show stale state, keep drafts and reconcile on return with no duplicate. Repeat across a hub restart and verify no revoked work launches.
6. Test an unready machine before creation, including the non-interactive executable path and install-folder refusal. Verify the page gives the reason, leaves no thread and allows a successful fresh attempt after repair.
7. If linked terminal is enabled on the release branch, walk the checked account and folder on desktop and phone, including reconnect and a denied alternate owner. Otherwise keep that action out of the release UI and test ordinary terminal fallback.
8. With chat off, open and reconnect an existing terminal. Walk backup restoration and rollback against the staged copy. Verify a removed teammate cannot reconnect or open a new shell on the release instance.

This walkthrough supplements the [interaction inventory and status gate](interface-inventory.md). New thread status, idle-close, settle/delete and attachment candidates still need their exact-SHA reviews. An unreviewed late change does not inherit an earlier verdict.

## Candidate update

Wiring `3da36e0` closes the two wiring findings above and is accepted for merge. Machine selection is enforced in the hub, but selected machines still need verified owner-only SSH account access under the actual release configuration. Linked terminal `5ccd769` and B11 deletion `921c8e5` remain held. [Wiring verdict](chat-wire-r5-3da36e0.md) · [Linked terminal verdict](chat-infra-termcwd-5ccd769.md) · [B11 verdict](chat-core-b11-921c8e5.md)

## Assembled release

[Release `f868998`](release-0.4-f868998.md) needs changes before the main switch. Its integrated runner launch uses the accepted lease. Keep attachments, destructive deletion and linked terminals disabled at the hub on the replacement SHA, and walk that exact image with ordinary terminal fallback.

[Release `5a7aa16`](release-0.4b-5a7aa16.md) excludes attachments and defaults linked terminals off. Hold deletion server-side and in the UI unless the runner-absence confirmation defect is fixed. Verify the linked-terminal override is off, and keep the exact-image walkthrough, effective account check and rollback rehearsal.

## Reduced release disposition

No additional objection to switching the single-person main instance to the image built from `68f6988` once the remaining gates are recorded. The isolated instance reportedly advertised deletion, linked terminals and attachments as off, refused direct DELETE with `delete_off`, retained the thread and had zero pending deletions. The deletion findings remain open for a later release.

Record the exact image digest, final suite and browser re-walk results, the selected machines' effective owner-only accounts, and the protected backup and rollback rehearsal. Confirm the main instance has `PAPAYA_CHAT_DELETE=0`, no linked-terminal override, no pending deletion and no residual access for removed principals. Verify the live capabilities and ordinary terminal fallback after the switch. The owner performs the real enrolment and person approval check before relying on approvals.

## Main switch outcome

The single-person main instance switched to the reduced image built from `68f6988`. The published source is `d3da7ee` (`v0.4.0`). The live hello reported deletion, linked terminals and attachments off. The operator reported a protected backup taken while stopped, a recorded previous image digest and an earlier rollback rehearsal on a copy of the real settings.

The team was emptied and no extra allowlist or tag principals were configured. The operator found no teammate key on the selected accounts and verified that excluded machines returned `not_allowed`. Tailnet SSH policy was outside that check and remains unverified. Keep the single-person scope until access through that policy is accounted for. The owner's device enrolment and real person approval also remain open.

On the exact source SHA, the reported results were 268 unit checks, 278 of 278 browser tests, a clean production build and a passing desktop and phone re-walk on the isolated shipping configuration. After the switch the operator reported that five existing terminal sessions were reattachable, agent messaging worked and a real turn completed. These are reported deployment observations.
