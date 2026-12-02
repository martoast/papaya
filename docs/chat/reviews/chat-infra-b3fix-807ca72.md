# Fake-agent follow-up review of `807ca72`

**ACCEPTED.** The scripted approval matcher rejects extra top-level input keys outside its metadata allowlist. The new test keeps the correct request ID, decision and recorded command, then adds one unexpected key and checks that replay fails at the answer step without a result. Reviewed by inspection. Race, vet and architecture checks pass as reported. [Matcher](../../../test/fakeagent/main.go#L300-L323) · [Regression](../../../test/fakeagent/fakeagent_test.go#L238-L249)
