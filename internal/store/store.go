// Package store is the persistence contract of Papaya chat
// (docs/chat/03-data-model.md). Drafted by Neon, 2026-12-01.
package store

import (
	"context"
	"errors"

	"github.com/martoast/papaya/internal/agent"
)

var (
	// ErrNotFound: the thread, run, item, request or row does not exist.
	ErrNotFound = errors.New("store: not found")
	// ErrConflict: the change contradicts what is stored (a duplicate id or
	// name, a row for another thread, a cursor for another thread, a receipt
	// with a different payload).
	ErrConflict = errors.New("store: conflict")
	// ErrExpired: a batch carried a commit-boundary deadline (Batch.NotAfter)
	// and the store's clock, read inside the transaction, was past it. Nothing
	// of the batch was written, its receipt included. It is distinct from
	// ErrConflict: what was stored did not change, the caller's time ran out.
	ErrExpired = errors.New("store: authority expired before the commit")
	// ErrAttachmentsOff: the database was opened without attachments
	// (SQLiteOptions.Attachments) and is still at the schema before them,
	// so it cannot record, read or claim one.
	ErrAttachmentsOff = errors.New("store: attachments are not switched on for this database")
)

// ReplayOutcome says whether a replay from a cursor is complete.
type ReplayOutcome int

const (
	ReplayOK ReplayOutcome = iota
	ReplayOverflow
	ReplayPruned
)

// Snapshot is a thread at one sequence number.
type Snapshot struct {
	Seq           int64
	Thread        agent.Thread
	Runs          []agent.Run
	Items         []agent.Item
	Requests      []agent.Request
	HistoryCursor string
}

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
	Name            *string
	Title           *string
	Model           *string
	Effort          *string
	PermMode        *string
	NativeSessionID *string
	NativeOpened    *bool
	// Agent, Account and Natives change only when the thread switches agent
	// (internal/threads handoff); Switch* is a switch chosen but not made yet.
	Agent            *string
	Account          *string
	Natives          *string
	SwitchAgent      *string
	SwitchAccount    *string
	SwitchModel      *string
	SwitchEffort     *string
	Background       *string // agent.BackgroundList
	Goal             *string // agent.GoalJSON
	Status           *string
	ActiveRunID      *string // pointer to "" clears the column
	PendingRequestID *string
	LastError        *string
	LastErrorClass   *string
	LimitResetAt     *int64
	ContextTokens    *int
	ContextWindow    *int
	QueuedCount      *int
	Phase            *string // "" clears it
	Offline          *bool
	PendingKind      *string
	LastLine         *string
	AttachGen        *int64  // last writer generation handed to the runner; only ever raised
	RunnerLogID      *string // identity of the runner log this thread's RunnerSeq refers to
	RunnerProc       *string // agent process the applied runner log shows running; "" clears it
	DeletingAt       *int64  // when the thread's deletion began; never cleared
	MachineName      *string
	AttentionKind    *string // agent.Thread.Attention; "" clears it, with its text
	AttentionText    *string
	// The sidebar's view of the runs (agent.Thread): kept with the thread
	// so a sidebar is read without its runs.
	ActiveRunStartedAt *int64
	LastRunStatus      *string
	LastRunEndedAt     *int64
	PinnedAt           *int64
	ProjectID          *string
	ProjectSeen        *string
	ProjectLead        *bool
	SwitchFor          *string
	HomeAgent          *string
	HomeAccount        *string
	HomeModel          *string
	HomeEffort         *string
	Payer              *string
	AwayNote           *string
	Digest             *string
	DigestTo           *int
	Notes              *string
	NotesTo            *int
	SettledAt          *int64
	ArchivedAt         *int64
	UpdatedAt          int64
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
	// Scores are score events committed with the change that earned them
	// (a goal marked met), counted once per owner, kind and key.
	Scores []Score
	// ExpectPending lists stored request ids that must still be undecided for
	// this batch to apply: status pending AND no answer or answerer recorded.
	// (A decision records the answer while the status stays pending until the
	// agent is known to have received it, so "pending" alone would let a
	// second decision through.) If any is not, nothing is applied and the error
	// wraps ErrConflict. A decision on a request is committed with this set,
	// in the same batch as its audit row and its outbox row, so the check and
	// the change are one transaction and two answers can never both be
	// recorded (docs/chat/12-review-resolutions.md T6).
	ExpectPending []string
	// ExpectProc, when set, must equal the stored Proc of every request in
	// ExpectPending: a decision is for a request of one agent process, and a
	// request whose process is unknown (empty) can never be answered.
	ExpectProc string
	// ExpectPolicy, when non-zero, must equal the current policy version: the
	// caller was authorised under that version, and a revocation committed
	// since makes the batch fail with ErrConflict rather than apply.
	ExpectPolicy int64
	// NotAfter, when non-zero, is the last moment (unix milliseconds) at which
	// the batch may commit. The store reads its own clock inside the
	// transaction, after every other check has been made and before anything
	// is written; if that clock is past NotAfter the whole batch is refused
	// with ErrExpired and nothing is written. Equal is allowed. A decision
	// whose authority comes from a person session sets it to the session's
	// end, so a session that expires by the clock alone (no policy change)
	// between the decision and the commit cannot commit
	// (docs/chat/12-review-resolutions.md T6).
	NotAfter int64
	// Receipt, when set, is stored with the batch: the record that a browser
	// command was handled, and its result, exist exactly when its effects do.
	// If a receipt with the same principal and client id is already stored the
	// batch is not applied and the error wraps ErrConflict; the caller reads
	// the stored one with GetReceipt.
	Receipt *Receipt
	// OutboxStates changes the state of existing outbox rows in the same
	// transaction as whatever the batch records about them (a run started
	// because its line was written, a request cancelled because its answer
	// can no longer be delivered).
	OutboxStates []OutboxState
	// Attachments are the uploads the batch's message refers to: each is
	// claimed for that message in the same transaction as the message itself,
	// so an upload is either swept or referred to, never both. Every claim
	// must find its attachment in this thread, owned by Owner, and not
	// claimed yet, or claimed by the same ClientID (a resend of the same
	// command); otherwise nothing of the batch is applied and the error wraps
	// ErrConflict.
	Attachments []AttachmentClaim
}

// AttachmentClaim records that message MessageID (a user item id) refers to
// attachment ID. RemotePath is where a file would be placed on the thread's
// machine: always "" while only images are sent, inline.
type AttachmentClaim struct {
	ID         string
	Owner      string
	MessageID  string
	ClientID   string
	RemotePath string
}

// AttachmentFilter selects attachments for ListAttachments. ThreadID, when
// set, keeps one thread's. UnclaimedBefore, when non-zero, keeps only those
// no message refers to, created before it (unix milliseconds): what the
// sweeper removes.
type AttachmentFilter struct {
	ThreadID        string
	UnclaimedBefore int64
}

// Rules every implementation enforces inside CommitBatch.
//
// Requests. A request is created once and what it asks never changes. An
// upsert of an existing request may change Status and ResolvedAt, and may set
// Answer and AnsweredBy when they are still empty. Kind, NativeID, Proc,
// ThreadID, RunID, ItemID, Payload and CreatedAt are immutable: an upsert that
// differs in any of them fails the batch with ErrConflict. An Answer or
// AnsweredBy already stored is never cleared or replaced: an upsert carrying an
// empty or different one keeps the stored value (the adapter's later "resolved"
// update knows nothing of who decided). Proc is persisted and returned by
// GetRequest, ListPendingRequests and Snapshot.
//
// A request's status moves only forward: pending -> resolved | cancelled |
// expired | undeliverable. An upsert that would return a request to pending,
// or change one final status into another, keeps the stored status (a late or
// replayed projection must never reopen a decided request).
//
// Outbox rows are inserted in state pending only. They move only forward: pending -> sent | undeliverable | unknown,
// and unknown -> sent (a late acknowledgement is a fact). Sent is final.
// Undeliverable is final unless a later acknowledgement proves the line was
// written after all, in which case it becomes sent. A change to sent must
// carry the runner sequence of the logged line (SentSeq > 0): "sent" without
// that evidence fails the batch. Any other transition, and any state change
// for a row that does not exist, fails the batch, and with it everything else
// in the batch. A row's authorisation (Authority, Policy, Login, Node,
// NotAfter) is written with it and never changed, and so is a run's
// (agent.Run Decider): an upsert of an existing run keeps the stored one.
//
// Durability. A batch that has returned without error survives a crash of the
// hub and of the host: its outbox rows may already be on their way to a
// runner. An implementation on SQLite therefore commits with
// synchronous=FULL on its writer connection.

// OutboxState is a change to one outbox row.
type OutboxState struct {
	ID      string
	State   string // OutboxSent | OutboxUndeliverable | OutboxUnknown
	SentSeq int64  // for OutboxSent: the runner sequence of the logged line
	Reason  string // for OutboxUndeliverable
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
	Reason    string // why the row is undeliverable or its outcome unknown
	Proc      string // agent process instance the line was addressed to
	CreatedAt int64

	// The authorisation the row was decided under (12 T7: every queued
	// runner write carries the policy version it was authorised under and
	// the principal it is for). The thread manager's sender passes it to the
	// hub's dispatch gate when it takes the row from its queue, so a
	// revocation that lands while the row waits can still cancel it, after
	// a restart too.
	//
	// Authority says whether the row carries a person session's authority
	// (AuthorityPerson: an approval, a raised mode, a message that may run
	// with full access), carries none (AuthorityNone), or is not recorded
	// (AuthorityUnknown: a row stored before these fields existed). Policy
	// is the policy version the deciding caller was authorised under (0:
	// no caller, a line the manager writes on its own). Login and Node are
	// that caller's login and tailnet node. NotAfter is the end of the
	// person session whose authority decided it (unix milliseconds, the
	// last allowed moment, as Batch.NotAfter; 0: none). Stored as given.
	Authority string
	Policy    int64
	Login     string
	Node      string
	NotAfter  int64

	// QuoteExpires, when set, is when the verified selection the line
	// carries (a decision's pick relayed by the Conductor) stops being
	// verified: a row not handed to the runner by then is refused, never
	// written with that header (unix ms; 0: none).
	QuoteExpires int64
}

// Outbox authority (OutboxEntry.Authority).
const (
	// AuthorityUnknown: not recorded. A row stored before the store kept
	// its authorisation reads so; the hub treats it as authority-bearing.
	AuthorityUnknown = ""
	// AuthorityNone: decided without a person session's authority (a
	// caller who may not approve, or the manager itself).
	AuthorityNone = "none"
	// AuthorityPerson: decided with a person session's authority.
	AuthorityPerson = "person"
)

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

// PushSubscription is one browser that takes Web Push notifications for a
// person (internal/webpush). The endpoint is the browser's own address on
// its push service, so it is unique: one browser belongs to one login, the
// last to subscribe it.
type PushSubscription struct {
	Login    string
	Endpoint string
	P256dh   string
	Auth     string
	// Label says which browser it is ("Safari on iPhone"), for the person.
	Label     string
	CreatedAt int64
	// TZ is the browser's IANA time zone ("Europe/Madrid"), or "": the
	// morning brief goes out at its hour in the zone of the person's newest
	// subscription.
	TZ string
}

// ConductorActivity is one line of a person's Conductor activity feed:
// something the watcher noticed, or something their Conductor did through
// a tool. The hub records it, never from what a model wrote alone.
type ConductorActivity struct {
	ID    int64
	Owner string
	At    int64 // unix ms
	// Kind is "noticed", "acted" or "pinged".
	Kind string
	// ChatID and ChatName are the chat it is about, if any.
	ChatID, ChatName string
	Text             string
}

// ConductorActivityKeep is how many lines a person's feed keeps; older
// ones are pruned as new ones come.
const ConductorActivityKeep = 500

// ActivityFilter selects a person's activity lines, newest first.
type ActivityFilter struct {
	Owner string
	// Before, when set, keeps only lines with a smaller id (the next page).
	Before int64
	// SinceAt, when set, keeps only lines after this time (unix ms).
	SinceAt int64
	// Limit caps the lines returned (at most 4 x ConductorActivityKeep, for
	// the scorecard's two weeks of score lines); 0, or above that, is
	// ConductorActivityKeep.
	Limit int
}

// Store is the persistence contract used by internal/threads and internal/mcp.
// All methods are safe for concurrent use.
type Store interface {
	Close() error

	// --- Threads ---
	CreateThread(ctx context.Context, t agent.Thread) error
	GetThread(ctx context.Context, id string) (agent.Thread, error)
	// GetThreadByName resolves a named agent for an owner (case-insensitive).
	// Names are unique per owner and project: with the same name in several
	// projects it returns one of them; use ListThreads to see them all.
	GetThreadByName(ctx context.Context, owner, name string) (agent.Thread, error)

	// --- Projects (agent.Project) ---
	// CreateProject fails with ErrConflict when the owner has a project of
	// that name (case-insensitive).
	CreateProject(ctx context.Context, p agent.Project) error
	GetProject(ctx context.Context, id string) (agent.Project, error)
	ListProjects(ctx context.Context, owner string) ([]agent.Project, error)
	// UpdateProject stores p's name, brief, rev and updated time.
	UpdateProject(ctx context.Context, p agent.Project) error
	// DeleteProject removes it; the chats in it are left in no project.
	DeleteProject(ctx context.Context, id string) error

	// --- Shares (agent.Share) ---
	// AddShare fails with ErrConflict when the same target is already
	// shared with the same person over the same link.
	AddShare(ctx context.Context, sh agent.Share) error
	// ListShares is every share of owner ("" for all owners).
	ListShares(ctx context.Context, owner string) ([]agent.Share, error)
	DeleteShare(ctx context.Context, id string) error
	// SetShareSeatConsent records the teammate's consent on share id.
	SetShareSeatConsent(ctx context.Context, id string, consent bool) error
	ListThreads(ctx context.Context, f ThreadFilter) ([]agent.Thread, error)
	// DeleteThread removes the thread and everything keyed to it: its runs,
	// items, requests, events, outbox rows, read marks, attachments and the
	// agent messages it sent or received. Audit entries are kept: they are
	// the record of what was done. Receipts carry no thread and expire.
	DeleteThread(ctx context.Context, id string) error
	// DeleteThreadAudited is DeleteThread and AppendAudit(e) in one
	// transaction: both happen or neither does. ErrNotFound (nothing
	// written) when the thread does not exist.
	DeleteThreadAudited(ctx context.Context, id string, e AuditEntry) error

	// --- Per-user read state (multiplayer / teams) ---
	MarkRead(ctx context.Context, threadID, user string, seq int64) error
	GetReadSeqs(ctx context.Context, user string) (map[string]int64, error)

	// --- The one write path for anything a browser can see ---
	// Every change to a thread, its runs, items and requests goes through
	// CommitBatch, together with the events that announce it and the outbox
	// rows it causes. A change made any other way would have no sequence
	// number and no committed thread.event, and a reconnecting browser could
	// never learn of it (docs/chat/12-review-resolutions.md R1, R2). That is
	// why there is no separate "create run", "edit queue" or "update thread":
	// the thread manager builds those as batches.
	// CommitBatch persists all mutations in one transaction, assigns Event.Seq,
	// updates threads.last_seq, and advances runner_seq if requested.
	CommitBatch(ctx context.Context, threadID string, b Batch) ([]agent.Event, error)

	// Snapshot reads a thread as it is at one sequence number, in a single
	// read view: the thread, its runs, its pending requests, the newest
	// itemLimit items in (pos, id) order, the watermark Seq (the thread's last
	// committed sequence) and the cursor for older items. A subscriber is sent
	// exactly this, then events with a higher sequence (12 R2).
	Snapshot(ctx context.Context, threadID string, itemLimit int) (Snapshot, error)

	// --- Runs & Queue ---
	GetRun(ctx context.Context, id string) (agent.Run, error)
	ListRuns(ctx context.Context, threadID string) ([]agent.Run, error)
	// RunStartedAfter checks for an actual start strictly after at, including ended runs.
	RunStartedAfter(ctx context.Context, threadID string, at int64) (bool, error)
	NextQueuedRun(ctx context.Context, threadID string) (agent.Run, bool, error)

	// --- Items ---
	// ListItems returns up to limit items in the total order (pos, id), newest
	// last. before is an opaque cursor from a previous call ("" = the newest
	// page); next is the cursor for the page before this one, "" when none.
	ListItems(ctx context.Context, threadID string, limit int, before string) (items []agent.Item, next string, err error)
	GetItem(ctx context.Context, id string) (agent.Item, error)

	// --- Requests ---
	GetRequest(ctx context.Context, id string) (agent.Request, error)
	ListPendingRequests(ctx context.Context, threadID string) ([]agent.Request, error)

	// --- Events (replay buffer) ---
	AppendEvent(ctx context.Context, ev agent.Event) (agent.Event, error)
	// ListEventsAfter returns the events of threadID ("" = all threads) with
	// seq > afterSeq, in order. Replay has three outcomes, and a caller must
	// tell them apart:
	//   - ReplayOK: events is everything after the cursor (possibly empty: the
	//     cursor is current);
	//   - ReplayOverflow: there are more than maxCount events or maxBytes of
	//     payload; send a snapshot;
	//   - ReplayPruned: the cursor is older than what is still kept, so events
	//     after it may be missing; send a snapshot. An empty result must never
	//     be mistaken for this.
	ListEventsAfter(ctx context.Context, threadID string, afterSeq int64, maxCount, maxBytes int) (events []agent.Event, outcome ReplayOutcome, err error)
	PruneEventsBefore(ctx context.Context, cutoffMs int64) (int64, error)

	// --- Outbox: everything the hub sends to an agent (12 R1) ---
	// Outbox rows are added through Batch.Outbox, in the same transaction as
	// the state change that caused them.
	PendingOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error)
	// UnknownOutbox returns only uncertain deliveries, in insertion order.
	UnknownOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error)
	// ListOutbox returns every row of a thread in insertion order, whatever
	// its state. Outbox state changes go through Batch.OutboxStates.
	ListOutbox(ctx context.Context, threadID string) ([]OutboxEntry, error)

	// --- Command receipts: safe retry of browser commands (12 R1) ---
	// GetReceipt returns the stored result of a command, if there is one.
	// Receipts are written only through Batch.Receipt, or with PutReceipt for
	// a command that was refused and so has no batch.
	GetReceipt(ctx context.Context, principal, clientID string) (r Receipt, found bool, err error)
	// PutReceipt stores the result of a refused command. If a receipt exists
	// for (principal, clientID) it returns it with existed=true; when its
	// payload hash differs, err wraps ErrConflict.
	PutReceipt(ctx context.Context, r Receipt) (stored Receipt, existed bool, err error)
	PruneReceiptsBefore(ctx context.Context, cutoffMs int64) (int64, error)

	// --- Audit (12, teams) ---
	AppendAudit(ctx context.Context, e AuditEntry) error
	ListAudit(ctx context.Context, f AuditFilter) ([]AuditEntry, error)

	// --- Policy and machine accounts (12 T3, T7) ---
	// PolicyVersion rises on every change to team, machine grants or roles.
	PolicyVersion(ctx context.Context) (int64, error)
	BumpPolicyVersion(ctx context.Context) (int64, error)
	// ClaimMachineAccount binds a machine account to owner. The key is the
	// canonical machine id and the EFFECTIVE OS identity there (resolved on
	// the machine), passed as sshUser: two names for one account are one
	// claim (docs/chat/12-review-resolutions.md T3). It
	// returns the current owner; claimed is false when someone else holds it.
	ClaimMachineAccount(ctx context.Context, machine, sshUser, owner string) (current string, claimed bool, err error)
	// ReleaseMachineAccounts removes every claim owner holds on machine and
	// returns how many there were. The caller decides that none is still
	// needed (no other thread of owner on machine, no claim being taken).
	ReleaseMachineAccounts(ctx context.Context, machine, owner string) (int, error)
	// MachineAccountOwner reports the owner holding the claim for (machine,
	// sshUser), if any, without creating or modifying a claim.
	MachineAccountOwner(ctx context.Context, machine, sshUser string) (owner string, ok bool, err error)

	// --- The Conductor's ledger (internal/conductor): one per person ---
	// GetLedger returns owner's ledger and when it was written; ErrNotFound
	// when there is none.
	GetLedger(ctx context.Context, owner string) (body string, updatedAt int64, err error)
	// PutLedger replaces owner's ledger.
	PutLedger(ctx context.Context, owner, body string, at int64) error
	// --- Media (agent.Media: pictures and videos agents produced) ---
	// CreateMedia records m; an existing record with its id is kept, no error.
	CreateMedia(ctx context.Context, m agent.MediaFile) error
	GetMedia(ctx context.Context, id string) (agent.MediaFile, error)
	// ListMediaPaths returns the stored file names of every media record.
	ListMediaPaths(ctx context.Context) (map[string]bool, error)

	// --- Push subscriptions (internal/webpush) ---
	// PutPushSubscription stores p, replacing the row with its endpoint
	// (whoever's it was) but keeping that row's CreatedAt when the login is
	// the same.
	PutPushSubscription(ctx context.Context, p PushSubscription) error
	// ListPushSubscriptions returns login's subscriptions, oldest first.
	ListPushSubscriptions(ctx context.Context, login string) ([]PushSubscription, error)
	// DeletePushSubscription removes login's subscription at endpoint; one
	// that is not there, or is another login's, is no error and stays.
	DeletePushSubscription(ctx context.Context, login, endpoint string) error

	// --- The Conductor's activity feed and morning brief ---
	// AddConductorActivity records a with the next id (returned) and prunes
	// a.Owner's feed to the newest ConductorActivityKeep lines.
	AddConductorActivity(ctx context.Context, a ConductorActivity) (int64, error)
	// ListConductorActivity returns the lines f selects, newest first.
	ListConductorActivity(ctx context.Context, f ActivityFilter) ([]ConductorActivity, error)
	// GetBriefAt is when owner's last morning brief went out (unix ms); 0
	// when none has.
	GetBriefAt(ctx context.Context, owner string) (int64, error)
	// PutBriefAt records when owner's morning brief went out.
	PutBriefAt(ctx context.Context, owner string, at int64) error

	// --- Decisions the Conductor put to its person (ask_alex) ---
	// AddDecision stores d with the next id (returned).
	AddDecision(ctx context.Context, d Decision) (int64, error)
	// ListOpenDecisions is owner's decisions neither answered, dismissed nor
	// pending, newest first.
	ListOpenDecisions(ctx context.Context, owner string) ([]Decision, error)
	// ListAnsweredDecisions is owner's decisions answered at or after since,
	// newest first (at most 50).
	ListAnsweredDecisions(ctx context.Context, owner string, since int64) ([]Decision, error)
	// GetDecision is decision id (ErrNotFound when there is none).
	GetDecision(ctx context.Context, id int64) (Decision, error)
	// CloseDecision answers (answer != "") or dismisses (answer == "")
	// owner's open decision id at at; false when it is not open (pending
	// counts as not open) or not theirs.
	CloseDecision(ctx context.Context, owner string, id int64, answer string, at int64) (bool, error)
	// ReserveDecision makes owner's open decision id pending with an answer
	// on its way: its answer, the chat it goes to and the caller it is sent
	// as (JSON) are fixed, so a retry after a crash or an unknown outcome
	// sends exactly the same. False when it is not open (answered,
	// dismissed, resolved, or already pending).
	// attempt names this reservation: its send's receipt key, and what
	// SettleDecision and ReleaseDecision must name.
	// chosen is the option the person picked when that alone is their
	// answer ("" otherwise): kept once it is answered, for one relay of it
	// to the chat it is about (ClaimDecisionGrant).
	// chosenUntil is the end of the picking session (unix ms): a pick whose
	// answer settles after it is dropped (SettleDecision).
	ReserveDecision(ctx context.Context, owner string, id int64, answer, chosen string, chosenUntil int64, dest, caller, attempt string, at int64) (bool, error)
	// SettleDecision closes a pending decision as answered (keeping its pick
	// only when at is before its chosenUntil, as MayApprove); ReleaseDecision
	// makes it open again (its answer was refused). Both act only on the
	// pending reservation attempt names, never a newer one.
	SettleDecision(ctx context.Context, owner string, id int64, attempt string, at int64) error
	ReleaseDecision(ctx context.Context, owner string, id int64, attempt string) error
	// ListPendingDecisions is every owner's decisions pending since before
	// before (their answers to retry).
	ListPendingDecisions(ctx context.Context, before int64) ([]Decision, error)
	// ClaimDecisionGrant takes the one relay of owner's answered decision
	// id: it must have a chosen option picked at or after notBefore, be
	// about chatID, and not be relayed yet. A first claim is named attempt;
	// a claim already taken but not settled (refused, its outcome unknown,
	// or a crash) is returned as it is, so the relay is retried with the
	// same text (GrantText, fixed by the first claim) under the receipt key
	// the pick fixed (its PendingAttempt). False when it cannot be claimed.
	// A claim is never released: one pick, one receipt key, one send.
	ClaimDecisionGrant(ctx context.Context, owner string, id int64, chatID, attempt, text string, notBefore, at int64) (Decision, bool, error)
	// SettleDecisionGrant records the claimed relay as taken by the chat.
	SettleDecisionGrant(ctx context.Context, owner string, id int64, attempt string, at int64) error

	// --- The Conductor's scorecard (each event counted once, ever) ---
	// AddScore records one score event of owner, keyed so it counts once:
	// false when that (kind, key) was already recorded.
	AddScore(ctx context.Context, owner, kind, key string, at int64) (bool, error)
	// CountScores counts owner's score events by kind in [from, to).
	CountScores(ctx context.Context, owner string, from, to int64) (map[string]int, error)
	// RecordCorrection records a correction (kind "correction", key its
	// source message; with repeat, a "repeat" event too) and, in the same
	// transaction, the new ledger body when ledger is not "": nothing is
	// kept unless all is. False when that source was already recorded.
	RecordCorrection(ctx context.Context, owner, source string, repeat bool, ledger string, at int64) (bool, error)

	// --- The Conductor's timers (remind_me) ---
	// AddConductorTimer stores t with the next id (returned).
	AddConductorTimer(ctx context.Context, t ConductorTimer) (int64, error)
	// ListConductorTimers is owner's timers not delivered yet, soonest first.
	ListConductorTimers(ctx context.Context, owner string) ([]ConductorTimer, error)
	// DueConductorTimers is every owner's timers not delivered yet whose
	// time is at or before now and that nobody holds a claim on newer than
	// staleBefore, soonest first.
	DueConductorTimers(ctx context.Context, now, staleBefore int64) ([]ConductorTimer, error)
	// ClaimConductorTimer claims timer id at at for delivery: false when it
	// is delivered, gone, or claimed after staleBefore by someone else. A
	// claim that is never followed by DeliveredConductorTimer (a crash, a
	// failed delivery) goes stale and the timer is due again.
	ClaimConductorTimer(ctx context.Context, id, at, staleBefore int64) (bool, error)
	// DeliveredConductorTimer records that timer id was delivered at at,
	// under the claim made at claimedAt only (a claim taken over since is
	// not settled by the old one); false when that claim no longer holds.
	DeliveredConductorTimer(ctx context.Context, id, claimedAt, at int64) (bool, error)
	// CancelConductorTimer removes owner's timer id; false when there was
	// no such timer of theirs not delivered yet.
	CancelConductorTimer(ctx context.Context, owner string, id int64) (bool, error)

	// --- Attachments ---
	CreateAttachment(ctx context.Context, a agent.Attachment) error
	GetAttachment(ctx context.Context, id string) (agent.Attachment, error)
	MarkAttachmentSent(ctx context.Context, id, remotePath string) error
	// ListAttachments returns the attachments f selects, oldest first.
	ListAttachments(ctx context.Context, f AttachmentFilter) ([]agent.Attachment, error)
	// DeleteAttachment removes the row of attachment id. With unclaimedOnly
	// it removes it only while no message refers to it, and reports
	// ErrConflict when one does (the sweeper racing a send). A missing row
	// is ErrNotFound.
	DeleteAttachment(ctx context.Context, id string, unclaimedOnly bool) error
	// AttachmentBytes returns the bytes stored for threadID and for the
	// whole hub, to enforce the totals on upload.
	AttachmentBytes(ctx context.Context, threadID string) (thread, total int64, err error)

	// --- Agent messages (Phase 3) ---
	// CreateAgentMessage is idempotent on msg.RequestKey: if the key exists,
	// returns the existing row with created=false.
	CreateAgentMessage(ctx context.Context, m agent.AgentMessage) (msg agent.AgentMessage, created bool, err error)
	GetAgentMessage(ctx context.Context, id string) (agent.AgentMessage, error)
	UpdateAgentMessage(ctx context.Context, m agent.AgentMessage) error
	ListOpenAgentMessages(ctx context.Context, toThread string) ([]agent.AgentMessage, error)
	CountPairMessagesSince(ctx context.Context, threadA, threadB string, sinceMs int64) (int, error)
}

// ChangeNotifier is an optional interface implemented by stores that signal
// watchers after a durable commit affecting threads, events, or policy.
// Signals are coalesced (at least one wake per commit) and carry no data;
// callers still read from the store with their own cursor and authority checks.
type ChangeNotifier interface {
	WatchChanges() (ch <-chan struct{}, stop func())
}

// ConductorTimer is a reminder a Conductor set for itself (remind_me): at At
// (unix ms) the hub wakes the owner's Conductor with Text.
type ConductorTimer struct {
	ID        int64
	Owner     string
	At        int64
	Text      string
	CreatedAt int64
	FiredAt   int64 // when it was last claimed for delivery; 0 never
	// DeliveredAt is when it was delivered; 0 until then (it stays due).
	DeliveredAt int64
	// Message and Dest are what is sent and to which chat (the owner's
	// Conductor when it was set), fixed then: every try sends the same.
	Message string
	Dest    string
}

// Decision is something the Conductor put to its person (ask_alex), with
// the options it offers; their answer goes back to the Conductor as their
// own message.
type Decision struct {
	ID        int64
	Owner     string
	Title     string
	Context   string
	Options   []string
	ChatID    string // the chat it is about, if any
	CreatedAt int64
	ClosedAt  int64  // answered or dismissed; 0 while open
	Answer    string // "" when dismissed
	// While an answer is on its way (pending): when it was reserved, the
	// chat it goes to and the caller it is sent as (JSON).
	PendingAt      int64
	PendingDest    string
	PendingCaller  string
	PendingAttempt string // names this reservation (its send's receipt key)
	// Chosen is the option the person picked when that alone was their
	// answer, on a device that may approve; ChosenAt is when they picked it.
	// GrantUsedAt is when its one relay was claimed (0: not yet),
	// GrantAttempt names that claim, GrantSentAt is when the chat took it.
	Chosen       string
	ChosenAt     int64
	GrantUsedAt  int64
	GrantAttempt string
	GrantSentAt  int64
	GrantText    string // the Conductor's message the relay carries
	ChosenUntil  int64  // the end of the session that picked it
}

// Score is one event of the Conductor's scorecard (conductor_scores).
type Score struct {
	Owner, Kind, Key string
	At               int64
}
