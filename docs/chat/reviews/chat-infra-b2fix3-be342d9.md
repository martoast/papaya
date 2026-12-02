# List follow-up review of `be342d9`

**ACCEPTED** for merge.

The List scan uses a bounded reader and requires a newline before counting any record. The wrapper preserves the existing reader behavior for other call sites. The earlier test checks an unterminated record with valid JSON, and the new test checks that an oversized record stops the scan before a later valid record and leaves the segment length unchanged. Review was by inspection. The focused List race run is sufficient for this diff. Run the full runner suite on the merge result because the helper is shared by the runner's other readers. [List scan](../../../cmd/papaya-runner/log.go#L489-L533) · [Reader](../../../cmd/papaya-runner/log.go#L748-L791) · [Tests](../../../cmd/papaya-runner/runner_test.go#L2239-L2289)

## NIT

- The last comment in the oversized-record test describes a direct test of an unterminated record. The assertion below it checks the segment size. Update the comment to match. [Assertion](../../../cmd/papaya-runner/runner_test.go#L2283-L2289)
