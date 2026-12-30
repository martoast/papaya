# Performance review

[Back to the code map](CODEMAP.md) · The initial review used `ef037f1`. The first finding is fixed and measured. The rest are candidates to benchmark, ordered by likely reach, cost and risk.

| Start here | Evidence | What success looks like |
| --- | --- | --- |
| 1. Duplicate requests from retained chats | Fixed · 12 → 3 in mobile Chromium | One list request per interval per visible page |
| 2. Reading one history item | Large read visible in source | Work for one item stays bounded as history grows |
| 3. Waiting for a teammate's reply | Full run scan on a permission check | One scoped lookup, with the same refusals |
| 4. Home refresh bursts | Several independent refresh triggers | No redundant concurrent reads, no stale permissions |

## 1 · Resolved · One notice list across retained chats

**Observed** — With a 390 × 844 touch viewport, an empty mocked list and the document visible, one mounted chat made **3** requests in 12.5 seconds. Four mounted chats made **12** before the change and **3** after it. One chat still made **3**. This measures requests, not battery drain or user-visible latency.

[openThread](../web/src/chat/live.js) keeps up to four recent chat pages mounted. Each loaded [Timeline](../web/src/chat/timeline/Timeline.jsx) mounts [HumanChecks](../web/src/chat/humancheck/HumanCheck.jsx). The [socket store](../web/src/chat/index.js) now gives those views a single [notice list](../web/src/chat/humancheck/noticeList.js). The four-second interval starts after each response.

**Reproduce** — Use [liveHub](../web/tests/chat/live-hub.js) with four synthetic threads and `linkedTerminal: false`. Intercept `GET /api/chat/humancheck` with an empty JSON array. Open the first thread, allow its first poll to finish, reset the counter and sample for 12.5 seconds. Use Back and open the other three in sequence, then repeat. Count list requests only. No live sites or personal data are needed.

**Regression checks** — [Lifecycle tests](../web/src/chat/humancheck/noticeList.test.js) cover visibility, teardown, access loss and stale responses. [Routing tests](../web/src/chat/humancheck/humancheck.test.js) check who sees a notice. The [phone test](../web/tests/chat/notice-list.spec.js) holds a synthetic list request open while switching chats and checks that a new identity triggers one fresh read.

## 2 · Bound the work for a single history lookup

**Source finding** — [History](../internal/httpapi/chat_history.go) reads up to 20,000 items in pages of 1,000 and lists all runs before [HistoryQuery dispatch](../internal/threads/handoff/history.go). That includes a request for one exact item. `ChatState` separately reads up to 3,000 items and all runs to find the highest ordinal.

**Try** — Benchmark exact item, outline, message and search separately on 100, 3,000 and 20,000 synthetic items. Record bytes allocated, rows returned and wall time. Start with a scoped exact-item lookup only if it preserves how stored items become visible entries. For state, compare a maximum-ordinal query with the existing scan.

**Protect** — Reject foreign thread IDs, preserve missing-item behavior and the existing history window, and compare output byte for byte for partial pages, withheld data, tool results and Unicode offsets. Start with [history tests](../internal/threads/handoff/history_test.go) and add backend isolation tests. A raw database payload is never a substitute for the formatter.

## 3 · Avoid reading every run to authorize a wait

**Source finding** — For teammate waits, [wait → sentRun](../internal/httpapi/chat_peers.go) lists all target runs to check one ID. The wait loop already uses [GetRun](../internal/store/sqlite.go). On completion, `lastAnswer` also loads a 200-item snapshot, including run metadata. Measure those two costs separately from time spent waiting for an agent.

**Try** — Compare one matching run among 10 and 10,000 synthetic runs. For `sentRun`, look up the run by ID and require both the expected target thread and the original sender. Benchmark the answer path separately before changing it.

**Protect** — Fail closed on missing rows, wrong target, wrong sender and storage errors. Recheck access at delivery. Preserve the difference between a finished turn and ongoing background work. See [team messaging](../internal/httpapi/chat_team_test.go) and [wait and revocation tests](../internal/httpapi/chat_watch_test.go).

## 4 · Check overlapping Home refreshes

**Source finding** — [useHome](../web/src/chat/home/HomeView.jsx) reloads on a timer, visibility changes, waiting and activity events, dropped threads and identity changes. The request counter rejects stale answers. It does not cancel work already running.

**Measure first** — Delay the Home response in [the browser fixture](../web/tests/chat/live-hub.js), then fire several waiting and activity events. Count `hub.homeLoads`, peak simultaneous requests and time until the latest state appears. Compare a normal wake and a burst.

**Try only if reproduced** — Merge same-identity refreshes while a request is pending and schedule one final refresh for changes that arrived during it. A new identity must immediately clear old cards and start a separate request. Test access removal, late responses and hidden views in [home.spec.js](../web/tests/chat/home.spec.js).

## Baselines to preserve

- [Home](../internal/httpapi/chat_home.go) checks whether work resumed via `RunStartedAfter`. [SQLite](../internal/store/sqlite.go) uses a thread/start-time index. [Delivery reconciliation](../internal/threads/actor.go) uses `UnknownOutbox` for late acknowledgments. Avoid reintroducing full historical scans.
- Separate phone cold start, a fresh thread, an in-memory revisit and reconnect. Time through the first usable screen. HTTP response time alone misses JavaScript, layout and network recovery.
- Compare before and after on the same fixtures. Record the build, viewport, network delay, CPU setting and sample count. Keep private data, credentials and deployment details out of public traces.
