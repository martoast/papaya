# Contract Draft (`internal/runner/protocol.go` & `internal/store/store.go`) + Notes on Updated `08` — Neon

Drafted against updated `01`, `02` §2.2, `03`, `05`, and `08` on branch `chat`. Dependency direction assumed: `internal/agent` has no internal imports; `internal/runner` has no internal imports; `internal/store` imports `internal/agent`; `internal/threads` imports `internal/agent`, `internal/runner`, `internal/store`.

---

## 1. Draft `internal/runner/protocol.go`

One small addition to `02-protocols.md` §2.2: an explicit `"ack"` frame from runner to hub (`{"k":"ack","id":"w1","seq":414,"deduped":false}`) so `Conn.Write` can synchronously return the assigned sequence number (as §2.2 L233–234 describes).

```go
package runner

import (
	"context"
	"encoding/json"
	"errors"
)

const (
	// MaxLineBytes is the maximum NDJSON line size read by both runner and hub.
	MaxLineBytes = 32 << 20

	// DefaultIdleCloseSec is the hub-hinted idle timeout when idle_ok is true.
	DefaultIdleCloseSec = 600

	// DefaultDetachedIdleSec is the runner's safety timeout when no hub is attached.
	DefaultDetachedIdleSec = 3600
)

var (
	// ErrReadOnly is returned by Conn.Write when a newer attach generation has
	// taken over writer ownership for this thread.
	ErrReadOnly = errors.New("runner: attach superseded by newer generation")

	// ErrStopped is returned when writing to a runner whose agent has exited.
	ErrStopped = errors.New("runner: agent is stopped")

	// ErrNotFound is returned when a thread directory does not exist on the machine.
	ErrNotFound = errors.New("runner: thread not found")
)

// State is the runner's view of the agent process.
type State string

const (
	StateRunning State = "running"
	StateIdle    State = "idle"
	StateStopped State = "stopped"
)

// LineSource identifies who produced a log line in events.<firstSeq>.ndjson.
type LineSource string

const (
	SrcAgent  LineSource = "agent"
	SrcHub    LineSource = "hub"
	SrcRunner LineSource = "runner"
)

// ScopeSpec configures optional Linux systemd user-scope resource limits.
type ScopeSpec struct {
	CPUWeight int    `json:"cpuWeight,omitempty"`
	MemoryMax string `json:"memoryMax,omitempty"` // "auto" or systemd size string
}

// Spec is passed as JSON on stdin to `papaya-runner start --thread <id> --spec -`.
type Spec struct {
	Thread          string            `json:"thread"`
	Agent           string            `json:"agent"` // "claude" | "codex"
	Argv            []string          `json:"argv"`
	Cwd             string            `json:"cwd"`
	Env             map[string]string `json:"env,omitempty"`
	UnsetEnv        []string          `json:"unsetEnv,omitempty"`
	IdleCloseSec    int               `json:"idleCloseSec,omitempty"`
	DetachedIdleSec int               `json:"detachedIdleSec,omitempty"`
	Scope           *ScopeSpec        `json:"scope,omitempty"`
}

// Line is one record in events.<firstSeq>.ndjson and in "line" frames.
type Line struct {
	Seq  int64           `json:"seq"`
	Time int64           `json:"t"` // unix milliseconds
	Src  LineSource      `json:"src"`
	Line json.RawMessage `json:"line"`
}

// RunnerFrame is a message sent from papaya-runner to the hub over attach stdout.
type RunnerFrame struct {
	Kind string `json:"k"` // "hello" | "line" | "synced" | "state" | "ack" | "err" | "pong"

	// hello
	Runner   string `json:"runner,omitempty"`
	Thread   string `json:"thread,omitempty"`
	State    State  `json:"state,omitempty"`
	LastSeq  int64  `json:"lastSeq,omitempty"`
	AgentPID int    `json:"agentPid,omitempty"`

	// line / synced / ack
	Seq  int64           `json:"seq,omitempty"`
	Time int64           `json:"t,omitempty"`
	Src  LineSource      `json:"src,omitempty"`
	Line json.RawMessage `json:"line,omitempty"`

	// ack
	ID      string `json:"id,omitempty"`
	Deduped bool   `json:"deduped,omitempty"`

	// state
	Reason string `json:"reason,omitempty"` // "idle" | "exit" | "killed" | "detached_idle"
	Code   int    `json:"code,omitempty"`

	// err
	Msg string `json:"msg,omitempty"`
}

// HubFrame is a message sent from the hub to papaya-runner over attach stdin.
type HubFrame struct {
	Kind string `json:"k"` // "attach" | "write" | "idle_ok" | "stop" | "ping"

	// attach
	Gen int64 `json:"gen,omitempty"`

	// write
	ID     string          `json:"id,omitempty"`
	Line   json.RawMessage `json:"line,omitempty"`
	Redact []string        `json:"redact,omitempty"` // JSON Pointer paths replaced with "[redacted]" in log

	// idle_ok
	V *bool `json:"v,omitempty"`

	// stop
	Force bool `json:"force,omitempty"`
}

// ThreadInfo is one entry returned by `papaya-runner list`.
type ThreadInfo struct {
	Thread    string `json:"thread"`
	State     State  `json:"state"`
	LastSeq   int64  `json:"lastSeq"`
	AgentPID  int    `json:"agentPid,omitempty"`
	RunnerPID int    `json:"runnerPid,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Cwd       string `json:"cwd,omitempty"`
	UpdatedAt int64  `json:"updatedAt,omitempty"` // unix milliseconds
}

// Conn is an attached stream to one thread's runner.
// Safe for concurrent Write/SetIdleOK/Stop with a single reader calling Next.
type Conn interface {
	// Hello returns the initial hello frame received when attach connected.
	Hello() RunnerFrame

	// Next blocks until the next runner frame arrives, ctx is cancelled, or the
	// stream closes (io.EOF on clean close).
	Next(ctx context.Context) (RunnerFrame, error)

	// Write sends a JSON line to the agent's stdin via the runner.
	// id is an idempotency key deduplicated by the runner.
	// redact lists JSON Pointer paths scrubbed before writing to events.*.ndjson.
	// Returns the sequence number assigned to the logged hub line.
	Write(ctx context.Context, id string, line json.RawMessage, redact []string) (int64, error)

	// SetIdleOK updates the hub's hint on whether idle-closing the agent is safe.
	SetIdleOK(ctx context.Context, ok bool) error

	// Stop asks the runner to stop the agent (graceful, or immediate kill if force).
	Stop(ctx context.Context, force bool) error

	// Close detaches from the runner without stopping the agent.
	Close() error
}

// Target identifies a machine and SSH account to run commands on.
type Target struct {
	Host string
	User string
}

// Client manages papaya-runner instances on remote machines over SSH.
// Threads codes against this interface so unit tests can substitute a fake.
type Client interface {
	EnsureBinary(ctx context.Context, t Target) (version string, err error)
	Start(ctx context.Context, t Target, spec Spec) error
	Attach(ctx context.Context, t Target, threadID string, afterSeq int64, gen int64) (Conn, error)
	List(ctx context.Context, t Target) ([]ThreadInfo, error)
	Stop(ctx context.Context, t Target, threadID string, force bool) error
	RemoveState(ctx context.Context, t Target, threadID string) error
}
```

---

## 2. Draft `internal/store/store.go`

Covers all tables in `03-data-model.md` §3.2, plus two small additions for Papaya's Teams / Multiplayer model (see §4 below):
- `thread_reads(thread_id, user, last_read_seq)` so an admin viewing a member's thread doesn't mark it read for the member.
- Atomic `ResolveRequest` (`WHERE id = ? AND status = 'pending'`) so concurrent approval clicks from two humans send only one `control_response`.

```go
package store

import (
	"context"
	"errors"

	"github.com/martoast/papaya/internal/agent"
)

var (
	ErrNotFound = errors.New("store: not found")
	ErrConflict = errors.New("store: conflict")
)

// ThreadFilter scopes ListThreads queries.
type ThreadFilter struct {
	// Owners limits results to these owners; empty returns all owners (admin).
	Owners          []string
	Machine         string
	IncludeArchived bool
	IncludeSettled  bool
}

// ThreadPatch updates mutable fields on a thread. Nil fields are left unchanged.
type ThreadPatch struct {
	Name             *string
	Title            *string
	Model            *string
	Effort           *string
	PermMode         *string
	NativeSessionID  *string
	NativeOpened     *bool
	Status           *string
	ActiveRunID      *string // pointer to "" clears the column
	PendingRequestID *string
	LastError        *string
	LastErrorClass   *string
	LimitResetAt     *int64
	ContextTokens    *int
	ContextWindow    *int
	PinnedAt         *int64
	SettledAt        *int64
	ArchivedAt       *int64
	UpdatedAt        int64
}

// Batch is applied atomically in a single SQLite transaction by CommitBatch.
// This encodes 03-data-model.md §3.6: items, requests, runs, thread metadata,
// events, and runner_seq advance together or not at all.
type Batch struct {
	Items            []agent.Item
	Requests         []agent.Request
	Runs             []agent.Run
	ThreadPatch      *ThreadPatch
	Events           []agent.Event // Seq is assigned on insert and returned
	AdvanceRunnerSeq *int64        // if non-nil, sets threads.runner_seq = max(runner_seq, *AdvanceRunnerSeq)
}

// QueueOp edits a queued run.
type QueueOp string

const (
	QueueCancel  QueueOp = "cancel"
	QueueEdit    QueueOp = "edit"
	QueueReorder QueueOp = "reorder"
	QueuePromote QueueOp = "promote"
)

// Store is the persistence contract used by internal/threads and internal/mcp.
// All methods are safe for concurrent use.
type Store interface {
	Close() error

	// --- Threads ---
	CreateThread(ctx context.Context, t agent.Thread) error
	GetThread(ctx context.Context, id string) (agent.Thread, error)
	// GetThreadByName resolves a named agent for an owner (case-insensitive).
	GetThreadByName(ctx context.Context, owner, name string) (agent.Thread, error)
	ListThreads(ctx context.Context, f ThreadFilter) ([]agent.Thread, error)
	UpdateThread(ctx context.Context, id string, p ThreadPatch) (agent.Thread, error)
	DeleteThread(ctx context.Context, id string) error

	// --- Per-user read state (multiplayer / teams) ---
	MarkRead(ctx context.Context, threadID, user string, seq int64) error
	GetReadSeqs(ctx context.Context, user string) (map[string]int64, error)

	// --- Atomic runner/adapter commit ---
	// CommitBatch persists all mutations in one transaction, assigns Event.Seq,
	// updates threads.last_seq, and advances runner_seq if requested.
	CommitBatch(ctx context.Context, threadID string, b Batch) ([]agent.Event, error)

	// --- Runs & Queue ---
	CreateRun(ctx context.Context, r agent.Run, userItem agent.Item) (agent.Event, error)
	GetRun(ctx context.Context, id string) (agent.Run, error)
	ListRuns(ctx context.Context, threadID string) ([]agent.Run, error)
	NextQueuedRun(ctx context.Context, threadID string) (agent.Run, bool, error)
	EditQueue(ctx context.Context, threadID, runID string, op QueueOp, newText string, newPos int) error

	// --- Items ---
	// ListItems returns up to limit items ordered by pos ascending.
	// If beforePos > 0, returns items with pos < beforePos (for pagination).
	ListItems(ctx context.Context, threadID string, limit int, beforePos int64) ([]agent.Item, error)
	GetItem(ctx context.Context, id string) (agent.Item, error)

	// --- Requests ---
	GetRequest(ctx context.Context, id string) (agent.Request, error)
	ListPendingRequests(ctx context.Context, threadID string) ([]agent.Request, error)
	// ResolveRequest atomically transitions a pending request to resolved/cancelled/expired.
	// Returns resolved=false (and nil err) if another user or cancellation already won.
	ResolveRequest(ctx context.Context, id, status, answerJSON, answeredBy string, resolvedAt int64) (resolved bool, err error)

	// --- Events (replay buffer) ---
	AppendEvent(ctx context.Context, ev agent.Event) (agent.Event, error)
	// ListEventsAfter returns events for threadID (or all threads if threadID == "")
	// with seq > afterSeq. overflow is true if count > maxCount or payload > maxBytes,
	// signaling the caller to send a snapshot instead.
	ListEventsAfter(ctx context.Context, threadID string, afterSeq int64, maxCount, maxBytes int) (events []agent.Event, overflow bool, err error)
	PruneEventsBefore(ctx context.Context, cutoffMs int64) (int64, error)

	// --- Attachments ---
	CreateAttachment(ctx context.Context, a agent.Attachment) error
	GetAttachment(ctx context.Context, id string) (agent.Attachment, error)
	MarkAttachmentSent(ctx context.Context, id, remotePath string) error

	// --- Agent messages (Phase 3) ---
	// CreateAgentMessage is idempotent on msg.RequestKey: if the key exists,
	// returns the existing row with created=false.
	CreateAgentMessage(ctx context.Context, m agent.AgentMessage) (msg agent.AgentMessage, created bool, err error)
	GetAgentMessage(ctx context.Context, id string) (agent.AgentMessage, error)
	UpdateAgentMessage(ctx context.Context, m agent.AgentMessage) error
	ListOpenAgentMessages(ctx context.Context, toThread string) ([]agent.AgentMessage, error)
	CountPairMessagesSince(ctx context.Context, threadA, threadB string, sinceMs int64) (int, error)
}
```

---

## 3. Notes / Disagreements on Updated `08-implementation-plan.md`

1. **Path ownership mismatch on B7 (`08` §8.1 L21 vs. §8.3 L114):**
   B7 assigns me `/ws/chat` ("write pump exported from `internal/hub`") and HTTP routes for threads/attachments, but §8.1 does not list `internal/httpapi/chat*.go` or `internal/hub/ws.go` under my paths. **Proposal:** add `internal/httpapi/chat*.go` to Neon's owned paths (new files only, zero overlap with existing `httpapi`), while Henry keeps `internal/httpapi/routes.go` (wiring the route registrations on merge) and exports the `WritePump` wrapper from `internal/hub/ws.go` in Phase 0 or before B7.
2. **B6 dependency on B4 (`08` §8.3 L113):**
   §8.2 item 3 explicitly gives Henry an in-memory `Store` so he isn't blocked on SQLite, yet §8.3 lists `B6 Depends: B4 B5`. Change `B6 Depends` to `P0.4 B5` so `B6` and `B4` run fully in parallel.
3. **B2 & `protocol.go` timing (`08` §8.4 L199–201):**
   Works great — I can start B1 and the runner's log/segment/socket mechanics in parallel with Phase 0 as long as the wire frame keys in `02-protocols.md` §2.2 stay stable when `protocol.go` freezes.

---

## 4. Teams & Multiplayer note (the owner just asked me to check this)

the owner asked me to verify how Chat fits Papaya's existing Teams model (`internal/httpapi/scope.go`, `internal/setup/store.go`, `test/team_test.go`) and future multiplayer. Five items worth folding into Phase 0 / Phase 1 before they calcify:

1. **Live revocation on `/ws/chat`:** Unlike per-tab terminal sockets, `/ws/chat` stays open across all threads. Every incoming WS command must re-check `scopeOf`/`sees` against `setup.Store`, and `PUT /api/team` must notify `threads` to drop subscriptions and revoke `/mcp` tokens for removed members/machines.
2. **Per-user read state & atomic approvals:** Already reflected in `store.go` above (`MarkRead`/`GetReadSeqs` and `ResolveRequest` returning `resolved bool`).
3. **`/mcp` scope on a member's machine:** If an admin runs a thread on `bobBox` (logged into Tailscale as `bob`), `/mcp` arrives with `WhoIs` = `bob` (`RoleMember`). `/mcp` must derive its acting scope from the **thread's owner** (bound to the bearer token, checked live against `setup.Store`), using `WhoIs` only to verify the source machine.
4. **Shared-machine transcript import (`06` §6.4):** Machines share one `ssh_user`. Scanning `~/.claude/projects/*/` on a box where an admin ran a private session would expose the admin's transcripts to a member on that box, and `papaya-runner list` sees every thread dir. Hub must filter `list` by `sees(sc, thread)` and guard transcript import on shared machines (or isolate `CLAUDE_CONFIG_DIR` per owner).
5. **Future teammate-to-teammate multiplayer:** Today `threads.name` is unique per owner. Returning `owner` in `papaya_agents` and accepting `owner/name` addressing keeps multi-user agent naming unambiguous later without breaking bare `name` lookups.
