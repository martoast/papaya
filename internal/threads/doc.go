// Package threads is the thread manager of Papaya chat: it owns every state
// transition of a thread and connects the store (internal/store), the agent
// adapter (internal/agent), the runner (internal/runner) and the browsers that
// subscribe to a thread.
//
// One goroutine per live thread (the actor) serialises everything for that
// thread: browser commands, lines from the runner, write results and
// subscriptions. Decisions are therefore atomic without locks around thread
// state, and the actor is the only writer of its thread, which is what makes
// the subscribe watermark exact (docs/chat/12-review-resolutions.md R2).
//
// Every change a browser can see is one store.Batch: the entities, the events
// that announce them, the outbox rows the change causes and the state changes
// of earlier ones, the runner sequence it consumed, the audit entry and the
// receipt of the browser command, in one transaction (03 section 3.6, 12 R1,
// T6). Everything a subscriber is shown about a thread, phase and offline
// included, is stored, so a hub restart shows the same thread.
//
// A process that breaks the approval protocol (the adapter's Update.Fatal) is
// retired: what was not yet handed to it is cancelled, it is stopped, and work
// continues in a new process. A person's forced stop (forcestop.go) retires
// the process the same way and ends its run interrupted.
//
// A run executes at an effective permission mode, capped by what its sender
// may run; only a person on an enrolled device may run full access, and the
// agent is held at a lower mode until it confirms one (mode.go).
//
// Not here yet (later slices): HTTP and WebSocket handlers, attachments, the
// policy gate and revocation barrier of 12 T7, idle hints to the runner (12
// R6), agent-to-agent messaging, git checkpoints, MCP tools, the model
// catalog, queue editing, the history paging endpoint, a way out
// of a thread whose runner log was replaced, and coalescing of streaming text
// on a timer (the Claude adapter's Flush is called after every line instead).
package threads
