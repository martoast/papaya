# B3 review of `770429c`

**ACCEPTED** for merge.

The remaining replay blocker from `7c031da` is closed. Scripted approval now requires the recorded command, scripted question replay requires the recorded question-to-choice mapping, and scripted denial requires a nonblank message when the recording has one. The tests pair successful replays with wrong-content replies that retain the correct request ID and decision. Each negative fails at the answer step and emits no recorded result. The candidate reports clean vet, five suites with 15 cases under the race detector, and seven architecture checks. Review was by inspection. [Matcher](../../../test/fakeagent/main.go#L249-L320) · [Replay tests](../../../test/fakeagent/fakeagent_test.go#L124-L237)

## SHOULD

- The matcher compares recorded fields but accepts extra top-level keys in `updatedInput`. Before using a recording to prove the complete approved input, reject unexpected keys outside the documented metadata allowlist and add a negative test that preserves all required fields while adding an unexpected one. [Field comparison](../../../test/fakeagent/main.go#L300-L317)
