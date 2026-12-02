# List follow-up review of `1d1bc31`

**CHANGES REQUESTED**

The new regression correctly requires List to ignore valid JSON without its terminating newline and preserve the exact bytes. One regression remains.

## BLOCKING

- The reader replaces the existing bounded line helper with ReadBytes and checks the length only after the complete line is allocated. An oversized or damaged segment can now make List allocate in proportion to its size. Keep the bounded helper, require a newline, and test an oversized record independently of the valid-but-unterminated case. [Scan](../../../cmd/papaya-runner/log.go#L489-L529) · [Regression](../../../cmd/papaya-runner/runner_test.go#L2239)
