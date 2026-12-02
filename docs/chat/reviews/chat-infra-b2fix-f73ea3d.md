# Runner startup fix review of `f73ea3d`

**ACCEPTED for merge.** This candidate is isolated to runner startup, its regression test and the progress note. The serving process restores close-on-exec for the readiness descriptor before spawning the agent. The starter reads one size-capped readiness record without waiting for pipe EOF (`cmd/papaya-runner/main.go:190–207,227–235`).

The new test invokes the real runner binary, starts a long-lived agent, requires startup to return within five seconds, checks the agent's Linux descriptors against exactly stdin/stdout/stderr, and confirms Stop (`runner_test.go:2063–2132`). These assertions cover both prompt return and descriptor inheritance independently. The note reports passing vet, runner race tests and seven architecture checks at the code commit `59a978f`. The remaining commit adds evidence only. QA did not execute tests locally.

**SHOULD.** The readiness read has a byte limit, and the test imposes a wall-clock deadline externally. A serving process that never sends a record can still stall the command. Verify the client supplies a bounded startup deadline when wiring the real runner, and register test cleanup before assertions that can fail after spawning.
