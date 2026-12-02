# B5 re-review of `e8275f6`

**B5 adapter slice accepted. The combined SHA is not accepted for merge.** Split the in-memory store into a separate candidate for B6. The reported formatting, vet and 28 race-enabled tests cover the agent packages. They do not cover the additional store and its tests.

## B5

The remaining adapter blocker is closed. A conflicting live native request ID retires the process, withdraws all open requests, rejects the conflicting request, and emits a process-qualified Fatal update. Respond refuses further answers while that process remains active. The tests cover the fatal signal, all open requests, zero further writes, fresh-process recovery and deterministic replay (`internal/agent/claude/session.go:839–871`, `commands.go:158–173`, `order_test.go:311–443`).

Keep the B6/B2 live-wiring blocker explicit. The manager must consume Fatal before further dispatch, cancel undelivered answers for that process, and stop it. Test a queued response at the violation, including restart or reattach, and verify zero dispatch after the violation is observed. An earlier handoff can have an uncertain outcome (`internal/agent/adapter.go:145–156`). Before merge, provide the adapter-only SHA and architecture/contract evidence on that integration candidate. QA did not run tests on this machine.

## BLOCKING for the combined candidate

- Split the test store from the adapter candidate so the adapter can merge independently. Include its exact-SHA test evidence with the separate review request. The new store tests were outside `./internal/agent/...` and the store's review remains pending.
- For the separate store review, show how a request decision is compared and committed atomically with the audit and outbox. The standalone ResolveRequest only updates the request, and CommitBatch upserts requests without comparing the expected pending state (`internal/threads/memstore/memstore.go:304–314,367–387,631–649`). A fake that permits the manager to use two separate calls could let B6 tests pass while violating T6. Also cover replay after pruning. The current event read cannot distinguish a pruned cursor from a valid empty replay (`memstore.go:671–698`). These are initial findings on the store, whose complete review belongs to its separate candidate.
