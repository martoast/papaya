# Runner client review of `fa2620e`

**ACCEPTED** for merge.

The remaining blocker from `22d157f) is closed. Stop removes its waiter and reserves its wire ID under the same lock when a send fails after handoff or the acknowledgement times out. A later Write cannot register that ID on the attachment. The new regression withholds a stale-stop response, observes the timeout, retries with the exact wire ID before releasing the response, and checks that another write succeeds. Review was by inspection. The candidate reports clean vet, 12 suites under the race detector and seven architecture checks. [Stop cleanup](../../../internal/runner/client.go#L1344-L1366) · [Pending-ID guard](../../../internal/runner/client.go#L1044-L1054) · [Regression](../../../internal/runner/client_test.go#L1300-L1382)

Before enabling live chat, B7 must supply its verified acquirer and the separate end-to-end candidate must establish causal writes, approval retirement and process-qualified stop against the merged runner and client.
