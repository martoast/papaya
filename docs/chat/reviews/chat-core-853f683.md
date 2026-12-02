# Contract-test review of `853f683`

**CHANGES REQUESTED.** Incremental static review against `8bb77b4`. The added tests cover representative command fields and request-kind combinations. The [B5 blockers](chat-core-8bb77b4.md) remain. This descendant is not an accepted integration candidate.

## BLOCKING

- **The authority test treats a login as proof of enrolment.** `internal/agent/wire_test.go:96–108` accepts the login-only caller and labels it enrolled. T1 requires denial on unknown and non-enrolled devices. Require a validated, unexpired person session for an enrolled stable node and cover worker, mixed-use, unknown, expired and valid person cases at the trusted caller boundary.
- **The fixture test does not prove the wire contract.** `internal/agent/wire_test.go:126–194` skips missing fixtures, supplies a client ID itself, uses permissive JSON decoding and mostly checks frame names plus item IDs. An empty fixture or malformed snapshot can pass. Use the strict production command decoder with unknown-field cases. Distinguish fixture-only expectations from actual commands, validate required frame payloads by type, and fail on absent/empty fixtures. Demonstrate a negative fixture per decode boundary.

## Evidence

Provide exact-SHA test results for the revised contract and fixture checks, including the negative cases. No local test execution for this review.
