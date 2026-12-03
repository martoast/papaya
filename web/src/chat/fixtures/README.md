# Chat fixtures

Recorded sessions of the browser socket (`/ws/chat`), used as the contract
between the hub and the chat UI (docs/chat/08-implementation-plan.md 8.2).

Each file is `{about, note, frames: [{at, frame}]}`. `at` is milliseconds from
the start; `frame` is exactly what the hub sends. A frame of type `_expect` is
not sent: it marks the point where the mock socket waits for the browser to
send that command before continuing. The command is written exactly as
the browser must send it, `clientId` included, and must pass the strict
decoder (`agent.DecodeCommand`).

Field names come from `internal/agent/types.go`. These files are hand-written
from the documented shapes and will be replaced by recordings of real sessions
once Phase 0 has run. Shapes will not change without notice; values will.
