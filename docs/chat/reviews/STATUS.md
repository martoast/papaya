# Chat review status

QA tracking starts at `7063cc1`. States track package review progress, including packages whose plan describes earlier exploratory work.

| Work package | State |
|---|---|
| P0.1 | not started |
| P0.2 | not started |
| P0.3 | not started |
| P0.4 | not started |
| B1 | accepted |
| B2 | accepted |
| Runner stop and List fix | accepted |
| Runner client | accepted |
| B3 | accepted |
| B4 | accepted |
| B5 | accepted |
| B6 | accepted |
| B7 | accepted |
| B8 | accepted |
| B9 | accepted |
| Pilot wiring and end-to-end | changes requested |
| U1 | accepted |
| U2 | accepted |
| U3 | accepted |
| U4 | accepted |
| U5 | accepted |
| U6 | accepted |
| U7 | accepted |
| UI follow-up and device settings | accepted |
| S1 | not started |
| S2 | not started |
| S3 | not started |
| S4 | not started |
| S5 | not started |
| S6 | not started |
| S7 | not started |
| S8 | not started |
| A1 | not started |
| A2 | not started |
| A3 | not started |
| A4 | not started |
| A5 | not started |
| M1 | not started |
| M2 | not started |
| M3 | not started |
| M4 | not started |
| G1 | not started |
| G2 | not started |
| G3 | not started |
| G4 | not started |
| R1 | not started |
| R2 | not started |

B1 was merged in `37cb459` with passing SSH, hub and architecture checks reported. B5 is accepted at adapter-only `19290aa`. The in-memory store remains separate B6 review work. B2 first slice `f3a2704` needs changes.

B5 merged in `f7f2ad0`. Build, vet, agent, SSH, hub and architecture checks passed according to integration evidence. The narrow runner Unix socket exemption is in `2cbed82`. B2 still needs its revised implementation candidate. B4 `c0bd079` needs changes and a store-only candidate.

B2 revision `009711e` still needs changes to dispatch fencing, process-group stop confirmation and log recovery. Only runner files were reviewed. A B2-only candidate is pending.

B4 store-only candidate `1c52008` needs changes to request-state transitions, sent-state evidence, and database path preflight.

B2 runner-only `983ea19` is isolated correctly. The runner code is identical to `009711e` and remains under changes requested.

B4 `31b4d95` remains under changes requested for private-path ancestor validation. B2 `4353d02` remains under changes requested for safe fallback Stop and conclusive group-drain verification.

B6 `c454efd` needs changes in full-access command gating, mode-change dispatch, Fatal sender fencing, reconnect-before-start and durable progress cursors.

UI `59914f0` (U1–U3) needs changes to production fixture gating, subscription lifecycle, touch targets and checklist evidence. The Markdown rendering approach is accepted.

B6 revision `50bf3d0` remains under changes requested. Direct full-access Send and quiet cursor persistence pass review. Remaining issues are timed-out mode handoff, unexpected mode persistence, Fatal fencing before storage commit, and replay before restarting a stopped runner.

B4 `e0dc1fc` is accepted. B2 `555f13c` remains under changes requested because mixed or changing process inspection can still authorize a group signal or confirm Stop.

B6 `368de05` remains under changes requested. One blocker remains: Fatal and mode timeout consult storage before installing the sender fence.

B4 merged in `53f965e`. Integration evidence reports passing build, vet, store, agent, SSH, hub and architecture checks. The database trusted root must come from deployment settings. B2 is pending a revised SHA. B6 `368de05` remains [changes requested](chat-core-b6-368de05.md).

B2 runner-only `a3821e4` is accepted. Linux runner checks and a Darwin arm64 cross-build passed as reported, with no Darwin runtime evidence. The B2/B6 live-runner gate remains open.

UI head `df28b53` (U1–U4) remains under changes requested. Remaining blockers are unknown-send reconciliation, closed-thread mutation controls, and composer promises for unavailable approval and plan behavior.

B2 merged in `f972bba` with runner files identical to accepted `a3821e4`. The integration report records passing build, Darwin arm64 cross-build, vet, and runner, store, agent, SSH, hub and architecture checks. B1, B5, B4 and B2 are merged. The real-runner wiring gate still requires causal frames and proof that a queued approval cannot dispatch after retirement. [B6 at `368de05`](chat-core-b6-368de05.md) and [U1–U4 at `df28b53`](chat-ui-df28b53.md) remain under changes requested.

B3 `47f75c9` needs changes to strict approval replay and hang-on-stop behavior when stdin closes.

Runner startup fix `f73ea3d` is accepted. B7 still needs a bounded startup deadline when wiring the real runner.

Runner startup fix merged in `670a583`. B3 [`7c031da`](chat-infra-b3-7c031da.md) remains under changes requested. Hang-on-stop passes review. Scripted replay can still emit recorded success for incorrect approval arguments or an invalid answer.

Runner client [`56cfee2`](chat-infra-runner-client-56cfee2.md) needs changes to send cancellation, detach under backpressure, startup evidence and deadlines, fresh account identity, and acknowledgement ownership.

B6 [`926e8d1`](chat-core-b6-926e8d1.md) is accepted for the thread manager and reference store. The pilot must refuse plan mode and real-runner wiring still requires its separate integration review.

B3 [`770429c`](chat-infra-b3-770429c.md) is accepted. Scripted approval, denial, and question replay now reject incorrect outcome fields before emitting a recorded result.

B6 merged in `1bfcc8a` at accepted SHA `926e8d1`. The integration report records passing build and vet, plus threads, agent, store, hub, runner and architecture checks under the race detector. Plan mode stays out of the pilot, and real-runner wiring requires its own candidate. B3 `770429c` was already accepted in QA commit `f438145`.

B7 [`5f9aa03`](chat-core-b7-5f9aa03.md) needs changes to revocation at commit and dequeue, first-device enrolment, worker resolution, and machine-account isolation.

Runner client [`693e734`](chat-infra-runner-client-693e734.md) remains under changes requested. Remaining blockers are same-ID late acknowledgement routing, log recovery through the readiness probe, and SSH work left outstanding after a startup timeout.

B3 merged in `ded6064` at accepted SHA `770429c`, followed by formatting commit `e1d058d`. Tests pass as reported. The [B7 pilot ruling](b7-scope-ruling.md) approves verified-target quarantine and single-person scope subject to the server-side gates in the ruling.

UI [`bd56c46`](chat-ui-bd56c46.md) needs changes before merging U1–U7 together. The remaining blockers are status errors presented as send refusals, delayed question dispatch after closure, and missing browser session activation for approvals. Actual 200% browser zoom remains a manual check.

B7 [`452bf5b`](chat-core-b7-452bf5b.md) remains under changes requested. Remaining blockers are authority snapshots spanning policy transitions, expiry at decision commit, the socket handoff gap, and binding execution to the verified endpoint.

UI [`655f69e`](chat-ui-655f69e.md) is accepted for U1–U7 against the wire contract at `f8b458b`. Real B7 session and status integration and the manual 200% browser zoom check remain pilot gates.

U1–U7 merged in `5505a1b` at accepted SHA `655f69e`, with an identical web tree. The merged Go build, fixture validation and architecture checks pass as reported. Merged-branch unit and browser results are pending. The real B7 session cookie, reconnect, approval and status-frame flows, and manual 200% browser zoom remain pilot checks. B7 and the runner client are under revision. B8 awaits submission after B7.

B7 [`974546e`](chat-core-b7-974546e.md) remains under changes requested. The outstanding issues are already-authorized decisions after a failed quarantine bump, stale identity refresh overwriting quarantine, and expiry after SQLite's early transaction check.

Runner stop and read-only List fix [`a30b8a1`](chat-infra-b2fix2-a30b8a1.md) is accepted. Runner client [`24c7502`](chat-infra-runner-client-24c7502.md) needs changes to response correlation, checked SSH acquisition, and missing-runner classification.

Runner stop and List fix merged in `5969512` at accepted SHA `a30b8a1`. Runner and architecture tests pass as reported. Runner client [`22d157f`](chat-infra-runner-client-22d157f.md) remains under changes requested because an unresolved stop ID can be reused by a write on the same attachment.

Runner client [`fa2620e`](chat-infra-runner-client-fa2620e.md) is accepted. Timed-out Stop IDs cannot be reused by a Write on the same attachment. Verified production acquisition and the separate end-to-end candidate remain pilot gates.

UI follow-up [`7c799eb`](chat-ui-2-7c799eb.md) needs changes to Settings confirmation and HTTPS handling, and to keyboard containment in the Devices modal. The earlier responder and transient confirmation retry follow-ups pass review.

The 200% browser zoom gate is closed by the Chromium evidence at [`7a6a7c0`](chat-ui-2-7a6a7c0.md). That SHA still needs the Settings confirmation and HTTPS fixes and Devices modal focus containment. The separate real B7 browser flow remains open.

Runner client merged in `77de0f7` at accepted SHA `fa2620e`. The integration report records passing runner-client, SSH, runner and architecture checks. B7 [`d3111be`](chat-core-b7-d3111be.md) needs changes for quarantine persistence across restart. End-to-end evidence at `fed4f13` reports eight passing cases and forced stop skipped pending B8. Formal review awaits the combined submission.

B7 [`a848e06`](chat-core-b7-a848e06.md) is accepted. Startup verification and independent quarantine markers close the restart finding. Verified runner wiring, the real browser flows and the B8 end-to-end candidate remain pilot gates.

B7 merged in `ed9b8bf` at accepted SHA `a848e06`. Build, vet, internal and command race suites, terminal tests and architecture checks pass as reported. B8 and end-to-end review await submission after the forced-stop failure is explained.

The [fake-agent follow-up](chat-infra-b3fix-807ca72.md) is accepted. Changes requested for the [List follow-up](chat-infra-b2fix3-1d1bc31.md), [pilot packaging](chat-infra-pack-2743edc.md), and [Git integration](chat-infra-gitx-24d463b.md).

Packaging [`c921c52`](chat-infra-pack-c921c52.md) remains under changes requested. Operator request timing and audit instructions are present. The runner build can still mask an earlier failure and the quarantine instructions still contradict the operator recovery path.

[B8 `3126e22`](chat-core-b8-3126e22.md) and [wiring `a727517`](chat-wire-a727517.md) need changes. B8 needs durable stop idempotency across restart. Wiring needs the runner dequeue authorization gate for an existing attachment. The retirement test's durable-notice assertion is accepted. [Packaging `c921c52`](chat-infra-pack-c921c52.md) remains under changes requested.

UI follow-up [`95b28fa`](chat-ui-2-95b28fa.md) is accepted. Settings waits for the new hello, blocks sensitive requests outside a secure context, and contains modal focus. The real browser flow against the wired hub remains a pilot gate.

[B9 `89d05f4`](chat-core-b9-89d05f4.md) and [UI follow-up `61da216`](chat-ui-2-61da216.md) are accepted. The session cap now has a distinct response code with matching Settings and chat behavior.

Integration head `b53d2e2` contains the accepted UI follow-up `95b28fa` and fake-agent fix `807ca72`. Go build, fixture validation, fake-agent tests and architecture checks pass as reported. The B9 session-cap change `89d05f4` and corresponding UI delta `61da216` were already accepted in QA commit `be0708f`. The hello listener cleanup remains a follow-up.

Packaging [`26c8069`](chat-infra-pack-26c8069.md) is accepted. The default and runner-enabled image builds are evidenced. Verified production wiring and real browser checks remain pilot prerequisites.

List follow-up [`be342d9`](chat-infra-b2fix3-be342d9.md) is accepted. Focused List race evidence covers the change. Run the full runner suite on the merge result.

Packaging merged in `2a1ca34` at accepted SHA `26c8069`. The packaging files checked match the accepted candidate. Build, vet, config, runner-binary lookup, both command packages and architecture checks pass as reported. B8 and production wiring are under revision.

Packaging assertion follow-up [`d748188`](chat-infra-pack2-d748188.md) is accepted. Git integration [`4a45e7f`](chat-infra-gitx-4a45e7f.md), outside the pilot, needs changes to bind revert to the approved workspace and classify disconnects that lose the mutation marker.

UI [`55a12cd`](chat-ui-2-55a12cd.md) is accepted and supersedes `61da216`. It retains the session-cap behavior and cleans up hello waiters during reconnect. B9 `89d05f4` remains accepted.

[B8 `78682a7`](chat-core-b8-78682a7.md) is accepted. [Wiring `e151221`](chat-wire-e151221.md) closes the live-attachment quarantine case but remains under changes requested for queued work from revoked principals or sessions on otherwise trusted machines.

Runner test synchronization [`d0b6758`](chat-infra-flake-d0b6758.md) is accepted. Both affected packages report 30 passing race runs each.

Integration head `cb59f96` includes the accepted B8 `78682a7`, B9 `89d05f4`, UI `55a12cd`, packaging follow-up `d748188`, and List fix `be342d9`. The first full race run reported one runner-client test failure. Three immediate reruns of that package passed. Build, vet, architecture and the other internal and command race suites passed as reported. The test synchronization fix `d0b6758` was already accepted in QA commit `b182762`. A clean full run remains pending after that fix is merged. The wiring revision still needs durable authorization context at dequeue, including after restart.

Git integration [`9ee7216`](chat-infra-gitx-9ee7216.md), outside the pilot, needs changes to bind the approved mutation scope and classify transport loss while exec acceptance is outstanding.

Integration head `4fc8892` includes runner test synchronization fix `d0b6758`. Two consecutive full internal and command race runs, formatting and architecture checks pass as reported. The clean-race-run check is closed. The client-side queue saturation barrier remains a follow-up.

Queue saturation follow-up [`77450dd`](chat-infra-flake2-77450dd.md) is accepted. The Close regression now waits for a client-side full-queue signal.

Stop UI [`a5d0fdf`](chat-ui-3-a5d0fdf.md) needs changes. Forced-stop outcomes follow thread events, but the plain-stop row still claims the run stopped when only the request has been recorded.

Pilot readiness at integration head `96cb4ab`. The accepted queue saturation test `77450dd` is merged. Chat pilot use remains blocked on the production wiring revision (revoked session authority must cancel queued writes, including after restart), the plain Stop UI wording revision, and actual browser enrolment, session reconnect, approval and command-status checks against the wired hub. Git integration is outside the pilot.

The owner wants to try the pilot today. Please send the revised wiring SHA first, with proof that a revoked session's queued approval cannot reach a live runner or dispatch after restart. Send the plain Stop UI revision for review as soon as it is ready. Line up the real HTTPS browser smoke test on the separate pilot instance once those revisions are accepted. The smoke test should cover enrolment, session mint and reconnect, approval, command-status recovery, and Stop requested through process exit. Keep Git integration off the pilot path.

Wiring [`618c51d`](chat-wire-618c51d.md) closes the live-attachment revocation case but remains under changes requested. A revoked queued run can still launch an agent before its input reaches the dispatch gate. Production runner Start needs the same authority fence.

[Cutover plan review](cutover-plan.md) requests staged rollout, a full multi-person security gate, and a rehearsed rollback. The first real agent turn proves part of the try-out. Production chat entry, machine readiness, failed-start retry, and wiring authorization at launch remain open. Stop and delivery UI [`6289078`](chat-ui-3-6289078.md) is accepted.

The [revised cutover plan](cutover-plan.md) at `3066f92` is accepted as the plan. Deployment gates still require evidence. Stop and delivery UI `6289078` is merged by integration head `59fd7f0`. The next wiring revision and production chat entry are still outstanding.

The one-tap chat and linked terminal direction is accepted in the [cutover review](cutover-plan.md). The [agent-terminal design](agent-terminal.md) recommends agent command-tool output alongside a human-only linked shell for the first version. Interactive agent operations require a separate reviewed scope.

The [agent-terminal design](agent-terminal.md#prompts-takeover-and-stop) now treats human-only password entry and resuming the original command as fixed. Supported prompts require a trusted private I/O path. Unsupported prompts fail closed.

Wiring [`d039b30`](chat-wire-d039b30.md) remains under changes requested. The stable-endpoint launch authority case and failed-start retry improvements pass inspection. The remaining blockers are a policy lock cycle when a Start dial detects an endpoint change, and inconsistent trusted executable checks between readiness and launch.

The [interface inventory and journey gate](interface-inventory.md) is ready. Production entry [`8912cbd`](chat-ui-5-8912cbd.md) needs changes to the shared navigation shell, creation lifecycle, machine names, and unready-machine recovery.

[Linked terminal `cb3eed8`](chat-infra-termcwd-cb3eed8.md) needs changes to enforce same-owner, same-verified-account access at terminal open and reconnect. [Process-group test synchronization `598bc58`](chat-infra-flake3-598bc58.md) is accepted.

The interface inventory uses the source-backed layout checklist at `f5b3fc8`. Machine labels go on desktop line 3 and phone line 2. The linked terminal is a desktop bottom drawer and a full-screen phone page.

The [sidebar status contract and desktop/phone journey](interface-inventory.md#sidebar-status-contract) are now part of the navigation review gate. Unopened rows need authoritative completion, delivery and readiness signals before showing those states.

[Main-instance switch review](switch-tonight.md) records the current holds on wiring `d039b30` and linked terminal `cb3eed8`, verification of effective single-person access, rollback, and the release-branch walkthrough.

[Linked terminal `5ccd769`](chat-infra-termcwd-5ccd769.md) remains under changes requested. Keep ordinary terminal fallback for the switch. The linked route still needs the original thread UID binding at first open and revocation of input on already-live linked PTYs.

[Wiring `3da36e0`](chat-wire-r5-3da36e0.md) is accepted for merge. Main enablement still requires the exact release walkthrough, rollback rehearsal and verified owner-only effective accounts on the selected machines. [B11 `921c8e5`](chat-core-b11-921c8e5.md) needs changes to deletion authority and recovery. Linked terminal `5ccd769` remains under changes requested.

[B12 attachments `e86967a`](chat-core-b12-e86967a.md) needs changes. Keep it out of the switch pending runner lease integration, a revocation boundary for the attachment bytes, and live HTTP authorization and cache fixes.

[Release `f868998`](release-0.4-f868998.md) needs changes for the main switch. Attachments, deletion and linked terminal remain held on the integrated tree. Browser walkthrough evidence was pending at review time.

[Release `5a7aa16`](release-0.4b-5a7aa16.md) closes deletion's owner and marker authorization findings. Keep deletion off for the main switch until a missing runner executable or uninspectable state cannot authorize removal of live runner state. B12 is excluded and linked terminal defaults off.

[Release `68f6988`](release-0.4b-68f6988.md) closes the missing-executable regression. Ship with `PAPAYA_CHAT_DELETE=0`. Unobserved launches and missing metadata can still be mistaken for a confirmed drain.

Main is live on the [reduced release](switch-tonight.md#main-switch-outcome) built from `68f6988`. Tailnet SSH policy and real owner approval remain open. The next feature reviews are deletion, linked terminals and attachments, in that order. Reproduce the intermittent reattach timeout in parallel since reconnect is already live.

[Hotfix `c1c761b`](hotfix-0.4.1-c1c761b.md) needs changes before publication. The narrower startup pause is accepted in principle. Keep unknown terminal workers from gaining approval authority, and preserve the failed-quarantine fence until durable resolution.

[Hotfix continuation `54fc9b6`](hotfix-0.4.1-54fc9b6.md) needs changes for 0.4.2. Hold persistent transcript cache and hidden-page auto-answer. The earlier policy gate findings remain open. Terminal mouse targeting and theme startup changes have no blocking finding by inspection.

[Inline attachments `5ebe9a9`](chat-attach-5ebe9a9.md) needs changes. Machine-side transfer and lease blockers are closed. Keep activation off pending bounded download handoff, rollback proof, and real agent/browser evidence.

[Runner hotfix slice through `9534efb`](hotfix-0.4.1-9534efb.md) needs changes for fail-closed descriptor sanitization. Startup retry `477e984` and both test changes pass inspection. The reattach diagnostic is in place and its intermittent timeout is still open.

[Hub authority fixes `60b520b`](hub-review-fixes-60b520b.md) need changes. Fresh approvals fail closed during worker identification, but earlier authority can still commit or dispatch after terminal worker eligibility changes. Deferred quarantine reconciliation must reject stale latch evidence.

[Attachment follow-up `0cc0889`](hub-attach-ci-0cc0889.md) closes the previous membership-revocation handoff and dormant migration findings. Keep deletion off wherever attachments are on until thread deletion invalidates an in-flight download at the handoff. The owner-enabled instance has a reported stopped backup, with restore rehearsal still open.

[Owner-only chat with a terminal team](owner-only-chat-team.md) is acceptable as a design pending implementation and a two-principal access walk. Existing messaging stays within terminal scope. Worker eligibility, machine and account isolation, and live revocation are release gates.
