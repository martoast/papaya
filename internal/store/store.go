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
