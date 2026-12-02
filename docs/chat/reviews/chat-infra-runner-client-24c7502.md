# Runner client review of `24c7502`

**CHANGES REQUESTED**

Reviewed the exact SHA after the runner fix. The live attach probe avoids opening the log for recovery. The reported race suites cover terminal survival during withheld SSH opens and exec replies, fresh identity lookup, and ordinary and stale stop responses. Review was by inspection.

## BLOCKING

1. **Response correlation still allows an acknowledgement to reach the wrong operation.** The reader removes the pending entry before the caller quarantines an unknown outcome, so another write with that ID can register in the gap. Stop also inserts its generated ID into the same map without checking for an existing caller-supplied write ID. The client ignores the process on a successful stop reply. Reserve distinct wire ID namespaces or reject collisions under the waiter lock, make unknown classification and quarantine atomic with waiter removal, and verify the stop reply against the requested process. Test a colliding write and stop, and hold the first caller after a malformed reply while a same-ID retry attempts to register. [Waiter removal and routing](../../../internal/runner/client.go#L996-L1051) · [Write](../../../internal/runner/client.go#L1144-L1201) · [Stop](../../../internal/runner/client.go#L1235-L1270)

2. **The supplied pool still performs unverified hostname acquisition.** The config accepts a concrete pool, and Attach, account resolution and one-shot commands call its ordinary Acquire with host and user. This revision has no injection point that forces those paths to use B7's verified connection. Wire acquisition through a narrow interface that accepts the verified target identity and provides the checked transport. Exercise all runner operations against that interface and show a verification failure reaches neither account lookup nor remote exec. [Configuration](../../../internal/runner/client.go#L74-L86) · [One-shot acquisition](../../../internal/runner/client.go#L416-L424) · [Attach acquisition](../../../internal/runner/client.go#L814-L824)

3. **Missing-runner detection can erase an ambiguous transport failure.** The classifier accepts generic stderr substrings even when it has no SSH exit status. Attach feeds it stderr after cancellation, connection loss, or a malformed hello. That can take the provisioning path when the connection supplied no reliable absence result. Require a completed, recognized missing-binary exit or a structured missing-thread refusal. Preserve context and transport failures, including when stderr contains incidental diagnostics. Test stderr containing a matching phrase with a dropped channel and with a non-missing exit. [Evidence classifier](../../../internal/runner/client.go#L792-L808) · [Attach EOF path](../../../internal/runner/client.go#L873-L910)

## SHOULD

- Generation zero makes the readiness probe non-disruptive to a positive-generation writer, but the runner can appoint it writer when generation is zero and no writer exists. Give the probe an explicit read-only mode or document and test how a concurrent first real attach takes precedence. [Probe](../../../internal/runner/client.go#L657-L665) · [Runner writer selection](../../../cmd/papaya-runner/daemon.go#L915-L921)
