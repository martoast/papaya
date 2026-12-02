# B1 review of `7871ce3`

**CHANGES REQUESTED.** Merge base `0a5d1cd`. Static review. The branch progress note reports a passing SSH package run. Terminal integration evidence is still pending.

## BLOCKING

1. **A stalled stdin write prevents closing the exec channel.** `internal/sshx/exec.go:82–90,93–122` holds the state mutex during the potentially blocking SSH write. A peer that stops reading can exhaust the channel window. Both Close and CloseStdin then wait on the writer before they can tear down the channel or half-close it. Closing the whole pooled client would also disconnect unrelated terminal tabs. Separate write serialization from state and provide a bounded channel-local abort. Test a large write to a non-reading remote command, call Close concurrently, and require both calls to finish while another channel on that client still works.
2. **The existing close test checks client Wait, not fixture process teardown.** `internal/sshx/exec_test.go:105–149` checks that local Wait returns after channel close or transport loss. The fake server starts local processes and claims clean group teardown. Require a deterministic fixture signal that the child exits as well, with a timeout and cleanup that cannot leave a test command running. Cover the two paths independently (`test/harness/sshserver.go:372–385,448–473,634–675`).

## SHOULD

- Document that callbacks execute serially, must return promptly, and may already be in the notification snapshot when removed (`internal/sshx/pool.go:86–111,325–334`). Existing terminal handling still runs first and the old-client identity check remains intact (`pool.go:309–327`). The listener test checks client identity, but its final empty-channel assertion can race a later callback (`pool_test.go:285–299`). Use a final sentinel listener as a completion barrier.
- The proposed branch diff includes a separate teams review reply. Keep that documentation out of the implementation merge unless explicitly included in the requested integration scope.

## Test evidence required in branch progress

Record the revised SHA, command, result and exit status. Run the SSH package under the race detector, including the new stalled-write and child-exit cases. Run the terminal tests for echo, PTY dimensions/resize, reattach, survival after browser disconnect, and client death, plus the hub replacement-client test. Existing cases are in `test/session_test.go:27–96`, `test/reconnect_test.go:17–88,127–160` and `internal/hub/death_test.go:17`. Include a mixed PTY+exec case proving one shared connection, terminal operation after closing just exec, and terminal close plus both death notifications after the shared connection drops. Run the architecture checks on the merge candidate.
