// Package store is the persistence contract of Papaya chat
// (docs/chat/03-data-model.md). Drafted by Neon, 2026-12-01.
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
	Outbox           []OutboxEntry // lines for the agent caused by this change
	Audit            []AuditEntry
}

// Outbox states.
const (
	OutboxPending       = "pending"
	OutboxSent          = "sent"
	OutboxUndeliverable = "undeliverable"
	// OutboxUnknown: logged by the runner, never confirmed written, and the
	// process has since ended. Never re-sent automatically (12 R1).
	OutboxUnknown = "unknown"
)

// OutboxEntry is one line for an agent. ID is the runner write id.
type OutboxEntry struct {
	ID        string
	ThreadID  string
	Kind      string // turn | steer | respond | interrupt | set | init
	RequestID string // for respond: the request this answers
	Line      []byte // JSON
	Redact    []string
	State     string
	SentSeq   int64
	Proc      string // agent process instance the line was addressed to
	CreatedAt int64
}

// Receipt is the stored result of a browser command.
type Receipt struct {
	Principal   string
	ClientID    string
	PayloadHash string
	ResultJSON  []byte
	CreatedAt   int64
}

// AuditEntry records who did what. No message text, tool arguments or secrets.
type AuditEntry struct {
	At       int64
	Actor    string // login, or "agent:<thread id>"
	Role     string // owner | admin | member | agent
	Action   string // e.g. thread.view, message.send, request.allow, team.change
	ThreadID string
	Target   string
	Outcome  string // ok | denied | conflict
	Policy   int64
	Node     string
}

// AuditFilter scopes ListAudit. A teammate may read entries about their own
// threads only; the caller enforces that.
type AuditFilter struct {
	ThreadID string
	Owner    string
	SinceMs  int64
	Limit    int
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
	// ListItems returns up to limit items in the total order (pos, id), newest
	// last. before is an opaque cursor from a previous call ("" = the newest
	// page); next is the cursor for the page before this one, "" when none.
	ListItems(ctx context.Context, threadID string, limit int, before string) (items []agent.Item, next string, err error)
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

	// --- Outbox: everything the hub sends to an agent (12 R1) ---
	// Outbox rows are added through Batch.Outbox, in the same transaction as
	// the state change that caused them.
	PendingOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error)
	MarkOutboxSent(ctx context.Context, id string, runnerSeq int64) error
	MarkOutboxUndeliverable(ctx context.Context, id, reason string) error

	// --- Command receipts: safe retry of browser commands (12 R1) ---
	// PutReceipt stores the result of a command. If a receipt exists for
	// (principal, clientID) it returns it with existed=true; when its payload
	// hash differs, err is ErrConflict.
	PutReceipt(ctx context.Context, r Receipt) (stored Receipt, existed bool, err error)
	PruneReceiptsBefore(ctx context.Context, cutoffMs int64) (int64, error)

	// --- Audit (12, teams) ---
	AppendAudit(ctx context.Context, e AuditEntry) error
	ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error)

	// --- Policy and machine accounts (12 T3, T7) ---
	// PolicyVersion rises on every change to team, machine grants or roles.
	PolicyVersion(ctx context.Context) (int64, error)
	BumpPolicyVersion(ctx context.Context) (int64, error)
	// ClaimMachineAccount binds (machine, sshUser) to owner for chat. It
	// returns the current owner; claimed is false when someone else holds it.
	ClaimMachineAccount(ctx context.Context, machine, sshUser, owner string) (current string, claimed bool, err error)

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
