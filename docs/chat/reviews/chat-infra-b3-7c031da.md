# B3 review of `7c031da`

**CHANGES REQUESTED**

Reviewed the isolated B3 changes against `670a583`. The candidate reports vet, five race-test suites with nine cases, and seven architecture checks passing. Review was by inspection.

## BLOCKING

1. Scripted replay can release a successful result for incorrect approved input or an invalid answer. The matcher now verifies the pending request ID, subtype and decision, but accepts any nonempty object as `updatedInput`. The command approval and question recordings expect different payloads, and a nonempty unrelated object passes either step. This lets the live-runner integration test pass even if the adapter loses the actual approval arguments or the answer. Validate the fields the recorded outcome depends on, including the approved command and the answer keyed to the recorded question. Document which optional metadata can differ. Add a positive replay and a wrong-content negative for each fixture, with the correct request ID and decision in every case. Each negative must fail at the answer step and emit no subsequent recorded result. [Matcher](../../../test/fakeagent/main.go#L248-L281) · [Current tests](../../../test/fakeagent/fakeagent_test.go#L124-L171) · [Approval fixture](../../../internal/agent/claude/testdata/02-approve.ndjson#L22) · [Question fixture](../../../internal/agent/claude/testdata/07-question.ndjson#L29)

The prior hang-on-stop blocker is closed. The subprocess test checks that the fake survives stdin closure and both graceful signals, then verifies that the forced signal terminates it. The revision also covers wrong request IDs and decisions, unexpected input during a scripted step, malformed or incomplete fixtures, synthetic turn correlation and mode outcomes. [Stop test](../../../test/fakeagent/fakeagent_test.go#L241-L296) · [Replay and synthetic tests](../../../test/fakeagent/fakeagent_test.go#L124-L240)
