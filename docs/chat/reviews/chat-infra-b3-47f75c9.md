# B3 review of `47f75c9`

**CHANGES REQUESTED.** Verified the candidate is isolated to the fake agent, its tests and the progress note on `f972bba`. Only the note changes after `4f2156d`. It reports passing vet, four race-enabled suites and seven architecture checks. QA did not run these locally.

## BLOCKING

1. **Approval replay can pass on the wrong answer.** A scripted control response matches only the top-level frame type. A wrong native ID, incorrect allow/deny decision or malformed response body can release the expected success path. An unexpected user command can also produce a synthetic success while the fixture still expects an approval reply (`test/fakeagent/main.go:268–328`). This makes the fake unsuitable as an oracle for the real-runner retirement and approval gates. Match the pending request ID and relevant decision/answer shape. Fail on unexpected inputs while a scripted step is pending, with deliberate exceptions for supported out-of-band controls. Make synthetic mode explicit where it would otherwise hide a mismatch. The current approval test only submits the right allow and checks that a result follows (`fakeagent_test.go:73–114`). Add wrong-ID, wrong-decision and next-user-before-answer cases and assert no scripted success.
2. **Hang-on-stop still exits when the runner closes stdin.** The option ignores two signals, but EOF exits the scanner and returns success (`main.go:202–208,261–317`). The real runner's Stop also closes stdin. The test keeps stdin open until after escalation, so it never exercises that path (`fakeagent_test.go:148–185`). In hang mode, keep the process alive across EOF and both graceful signals. In a child-process test close stdin, send both signals, verify the process remains alive, then verify it exits due to the forced-stop signal.

## SHOULD

- Reject malformed fixture directions and incomplete expected input at EOF. A recording with missing steps should fail with a useful step number (`main.go:148–177,314–317`).
- Synthetic replies reuse one assistant message ID and emit init on every turn (`main.go:435–460`). Use realistic lifecycle and distinct correlated IDs for multiple turns, with a test that verifies both turns survive replay independently. For each synthetic control used as evidence, return its actual outcome shape. A generic success with no effective permission mode cannot prove a confirmed mode change (`main.go:370–404`).
- The crash test pins the line count and exit code. Also assert the user turn has started and that no result was emitted before the crash (`fakeagent_test.go:117–130`).

Provide exact-SHA race, vet and architecture results with the negative cases. The real runner plus manager remains a separate integration gate.
