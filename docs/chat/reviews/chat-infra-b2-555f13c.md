# B2 merge verdict for `555f13c`

**CHANGES REQUESTED.** The revision closes the straightforward boot-mismatch and reused-group cases. The branch reports three successful build, vet, runner race, architecture, hub and SSH runs. QA did not run tests locally. No Darwin build was reported.

## BLOCKING

- **Incomplete inspection still authorizes signals when one visible member is valid.** `cmd/papaya-runner/pgroup.go:161–191` records denied or malformed entries, then returns alive before checking incompleteness if it found any live member. `verifyAgentGroup` can then verify the token of that visible member and return owned, leading to a group signal (`pgroup.go:241–280`, `main.go:530–541`). That contradicts the requirement to prove every live member. Keep liveness and completeness distinct, or return unknown first. Add a case with a valid token-bearing visible member and an unreadable or malformed record, and assert zero signals and no stopped confirmation.
- **An existing group can still be reported gone after an empty or changing scan.** After a successful or EPERM existence probe, a process listing with no visible members yields empty even though there may be no usable group records at all (`pgroup.go:149–191`). Similarly, verification returns gone if all initially listed members disappear while inspecting their environments, without checking whether the group still exists (`pgroup.go:258–280`). An incomplete view or a changing membership cannot prove drain. Require conclusive absence or authoritative evidence that only zombies remain. Test a positive existence probe with no visible group members, and disappearance of the last observed member while a subsequent probe still finds the group. No stopped confirmation is allowed in either case.

## SHOULD

- Keep the documented residual check-to-signal race visible. A stable kernel-managed scope or verified process handles can remove it. Include supported-target build evidence before enabling this runner beyond the tested Linux setup.

Provide revised exact-SHA race and regression evidence for the two negative cases.
