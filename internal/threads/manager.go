package threads

import (
	"context"
	"errors"
	"fmt"
	"github.com/martoast/papaya/internal/usage"
	"log"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Errors returned by CreateThread, Subscribe and Resume. Do reports the same
// outcomes as Ack codes.
var (
	// ErrNotFound: the thread does not exist, or the caller may not see it.
	// The two are deliberately the same answer (12 T2).
	ErrNotFound = errors.New("threads: not found")
	// ErrForbidden: the caller may see the thread but not do this.
	ErrForbidden = errors.New("threads: forbidden")
	// ErrInvalid: the request is malformed.
	ErrInvalid = errors.New("threads: invalid")
	// ErrClosed: the manager has been closed.
	ErrClosed = errors.New("threads: manager closed")
)

// Ack codes (agent.Ack.Code).
const (
	CodeInvalid         = "invalid"
	CodeForbidden       = "forbidden"
	CodeNotFound        = "not_found"
	CodeConflict        = "conflict"
	CodeAlreadyAnswered = "already_answered"
	// CodeBusy means the command was not carried out, or its outcome is not
	// known yet: retry with the same clientId, and the receipt answers.
	CodeBusy = "busy"
)

// Config is what a Manager is built from.
type Config struct {
	// Store holds every thread; the manager is the only writer of the
	// threads it runs.
	Store store.Store
	// Adapters knows each agent kind, by kind.
	Adapters map[string]agent.Adapter
	// DefaultFull: a thread created with no mode asked runs with full
	// access where its agent can (Alex, 2026-12-09: "Full everywhere");
	// auto otherwise, and when off.
	DefaultFull bool
	// PapayaTools offers every agent the Papaya MCP server
	// (agent.LaunchOptions.PapayaTools). Set it only when the hub answers
	// the runner's mcp_call frames with the tools.
	PapayaTools bool
	// RotationSeed, when set, is what a Conductor (agent.Thread.Conductor)
	// starting a fresh session is given before the recent conversation: its
	// ledger and the overview (rotate.go). Nil: Conductors never rotate.
	RotationSeed func(ctx context.Context, t agent.Thread) string
	// OnUsage, when set, is told the usage windows an agent reported, with
	// the thread as it runs (Account is the account in effect, "" for the
	// machine's own sign-in). It is called on the thread's actor and must
	// not block.
	OnUsage func(t agent.Thread, ws []usage.Window)
	// RotateAt is the share of the context window at which a Conductor
	// rotates to a fresh session; 0 means DefaultRotateAt.
	RotateAt float64
	// StoreMedia keeps the bytes of a picture an adapter cut out of a tool
	// result (agent.Blob), for the thread and its owner, before the item that
	// names it is committed. The same blob may come again (a replay): it must
	// then succeed without storing anything twice. Nil: such pictures are
	// left out of their items.
	StoreMedia func(ctx context.Context, threadID, owner string, b agent.Blob) error
	// SwitchCheck, when set, judges a switch of a thread to another agent
	// and account (switch.go) the way a new thread's agent and account are
	// judged: it returns the words of a refusal, or "" to allow it.
	SwitchCheck func(ctx context.Context, caller agent.Caller, t agent.Thread, kind, account string) string
	// DriverCheck, when set, judges a message's own driver (driver.go) for
	// its sender: whose account it is (the payer: the chat's owner, or a
	// teammate the chat is shared with, on their own account) and whether
	// that sender may use it here; it returns the payer, or the words of a
	// refusal. Without it, only the owner's accounts are judged, by
	// SwitchCheck.
	DriverCheck func(ctx context.Context, caller agent.Caller, t agent.Thread, d agent.Driver) (payer, refusal string)
	// Runners reaches papaya-runner on the machines.
	Runners runner.Client
	// Now returns the time in unix milliseconds. Nil uses the system clock.
	Now func() int64
	// NewID returns a fresh unique id with the given prefix. Ids must never
	// repeat, also across restarts: outbox ids are runner write ids, and the
	// runner drops an id it has seen. Nil uses random UUIDs. An agent's native
	// session id is not one of these: its adapter mints it (NewSessionID).
	NewID func(prefix string) string
	// Backoff is the wait before reconnect attempt n (1-based) after a runner
	// connection, a provisioning or a write failed. Nil waits retryBase,
	// doubling up to retryCap, each wait shortened at random by up to
	// retryJitter of itself (Rand), so the threads of one machine do not
	// retry in step. A function given here is used exactly as it answers,
	// without jitter: tests pass a fixed schedule.
	Backoff func(attempt int) time.Duration
	// Rand returns a number in [0, 1) that draws the jitter of the default
	// backoff. Nil uses math/rand/v2.
	Rand func() float64
	// OutageNoticeAfter is how long the runner must stay unreachable before
	// the thread says so (retry.go): a machine that answers again within it,
	// as after a hub restart while identities are verified, shows nothing.
	// Zero shows the notice at the first failure.
	OutageNoticeAfter time.Duration
	// StopConfirmTimeout is how long a forced stop waits for the runner log
	// to show its process ended before the thread says it could not confirm
	// the stop (forcestop.go). Zero means 15 s.
	StopConfirmTimeout time.Duration
	// Logf records what an operator should know and the thread's own
	// timeline does not carry in full (forcestop.go: an error from the runner
	// that matches nothing sent). Nil uses log.Printf. It is never given an
	// outbox line.
	Logf func(format string, args ...any)
	// ModeConfirmTimeout is how long the manager waits for the agent to
	// confirm a permission-mode change before treating it as not confirmed.
	// Zero means 30 s.
	ModeConfirmTimeout time.Duration
	// NewTimer makes the one-shot timers of the manager's own deadlines (a
	// permission change that must be confirmed, runner progress still to be
	// saved). Nil uses the system clock; a test passes timers it fires itself.
	NewTimer func(d time.Duration) Timer
	// Visible, when set, narrows who may see a thread: a caller sees it only
	// if the owner-or-admin rule of 12 T2 AND this function both say so. The
	// hub passes its own rule (an admin sees members' threads, never another
	// admin's), so no caller of the manager depends on remembering to apply
	// it first. A thread it hides answers exactly as a missing one.
	Visible func(agent.Caller, agent.Thread) bool
	// MCP answers the Papaya tools an agent calls (peer.go); nil: every
	// call is answered "not available".
	MCP MCPHandler
	// CommitGate, when set, is the hub's commit fence against its policy
	// transitions. The manager calls it immediately before the store commit
	// of every batch that carries a caller's authority (the batches that
	// carry ExpectPolicy: a mutating command's, and a creation's
	// announcement) and holds what it returns until CommitBatch has
	// returned, then calls release. ok false refuses the batch: nothing is
	// written, the command gets no receipt (forbidden, msgPaused) and a
	// creation fails as forbidden. ctx is the creation's context, or the
	// actor's for a command. Nil commits as before (the manager alone).
	//
	// It may block until a policy transition ends, so the manager calls it
	// holding none of its own locks (the actor's goroutine holds none at its
	// commit; Manager.mu is never held there): a transition never waits on
	// the manager, so nothing it needs is held while the gate is awaited.
	CommitGate func(ctx context.Context) (release func(), ok bool)
	// DispatchGate, when set, is the hub's fence at the last cancellable
	// point of a runner write (12 T7; the protocol at the top of actor.go).
	// The sender calls it for every outbox row (messages, answers, control
	// lines, steers) immediately before the row's reservation, with the
	// thread's machine and the authorisation stored with the row
	// (DispatchInfo), and holds what it returns until Conn.Write has
	// returned, then calls release. ok false refuses the row: it is never
	// written and is recorded undeliverable with reason (ReasonUntrusted
	// when reason is empty). A forced stop's Conn.Stop does not pass it:
	// stopping is always allowed. ctx is the connection's. Nil dispatches as
	// before.
	//
	// It is asked too before an agent process is started for a run
	// (DispatchInfo.Launch), with the run's pending turn as the row, and held
	// until runner Start has returned; a refusal starts nothing and settles
	// that turn as a refused write (actor.go provision). ctx is then the
	// actor's.
	//
	// It may block until a policy transition ends; the sender holds none of
	// the manager's locks while it waits, and a transition must not wait on
	// the manager while it holds the gate.
	DispatchGate func(ctx context.Context, d DispatchInfo) (release func(), ok bool, reason string)
	// IdleCloseAfter is how long a thread's agent process may sit idle
	// before it is closed (idle.go); the next message resumes the session
	// in a new process. Zero means 2 minutes; a negative value never closes
	// an idle process. The timers are made with NewTimer.
	IdleCloseAfter time.Duration
	// Machine, when set, is what the hub knows now about a machine, by the
	// verified identity key a thread runs on (agent.Thread.Machine): its
	// configured display name and whether it is quarantined. The manager
	// has no other way to learn it: the machines are the hub's
	// (internal/httpapi). It is called when a thread is created and by
	// RefreshMachines; it must not wait on the manager.
	Machine func(machine string) MachineState
	// ReleaseThread, when set, releases what the hub keeps for a thread
	// being deleted (its machine-account claim), just before the thread
	// leaves the store (delete.go). It must be safe to repeat, and must not
	// wait on the manager.
	ReleaseThread func(ctx context.Context, t agent.Thread) error
	// Deleted, when set, is told that a thread's deletion completed and the
	// thread has left the store, however it completed: within the request
	// that asked for it, on a later retry, at a start, or after an operator
	// forgot its runner (delete.go). The hub removes the thread from open
	// sidebars. It must not wait on the manager.
	Deleted func(threadID string)
	// DeleteBackoff is the wait before attempt n+1 (n >= 1) of a deletion
	// that could not complete (delete.go). Nil waits deleteRetryBase,
	// doubling up to deleteRetryCap. The waits are made with NewTimer.
	DeleteBackoff func(attempt int) time.Duration
	// Attachments gives the sender the hub's stored bytes of the images
	// a message carries (attachments.go). Nil: a message with attachments
	// is refused.
	Attachments Attachments
	// Credentials hands sign-ins the hub holds to the agent processes of
	// threads whose Account names one (agent.HubAccountID; cred.go). Nil:
	// such a thread's work fails, saying this Papaya holds no accounts.
	Credentials Credentials
}

// DispatchInfo is what the dispatch gate is asked about: one outbox row at
// the moment the sender takes it from its queue (12 T7: the dequeue is the
// last cancellable point). The authorisation fields are the row's as stored
// (store.OutboxEntry), so a row read back after a restart carries the same.
type DispatchInfo struct {
	Machine  string // the thread's machine: its verified identity key
	ThreadID string
	RowID    string
	Kind     string // turn | steer | respond | interrupt | set | mode | init
	// Launch: the question is whether an agent process may be started for
	// the row's run (runner Start), not whether the row may be written. The
	// same rule answers both; the row is the run's pending turn.
	Launch bool
	// Authority, Policy, Login, Node and NotAfter: store.OutboxEntry's.
	Authority string
	Policy    int64
	Login     string
	Node      string
	NotAfter  int64
}

// dispatchInfo is the gate's question about row on machine.
func dispatchInfo(machine string, row store.OutboxEntry) DispatchInfo {
	return DispatchInfo{
		Machine: machine, ThreadID: row.ThreadID, RowID: row.ID, Kind: row.Kind,
		Authority: row.Authority, Policy: row.Policy, Login: row.Login, Node: row.Node, NotAfter: row.NotAfter,
	}
}

// Reasons a dispatch gate gives for a refused row; each is stored as the
// row's undeliverable reason and shown to the person.
const (
	// ReasonUntrusted: the thread's machine is not trusted right now, or
	// approvals are paused.
	ReasonUntrusted = "the machine is not trusted right now"
	// ReasonApprovalWithdrawn: an answer whose authority (the session that
	// gave it, or the policy it was given under) ended before it was sent.
	ReasonApprovalWithdrawn = "the approval was withdrawn before it was sent"
	// ReasonQuoteExpired: a message carrying a verified selection (a
	// decision's pick the Conductor relayed) not sent before it expired.
	ReasonQuoteExpired = "the verified selection it carried expired before it was sent; ask the person to pick again in their waiting list"
	// ReasonMessageWithdrawn: a message (a turn, a steer, or the
	// permission change made for its run) whose sender's authority ended or
	// changed before it was sent.
	ReasonMessageWithdrawn = "the session that sent it ended or its access changed before it was sent"
	// ReasonAccessChanged: any other row whose caller's authority ended or
	// changed before it was sent.
	ReasonAccessChanged = "the access it was sent with changed before it was sent"
)

// WithdrawnReason is the reason a gate gives for a row of kind whose
// recorded authority no longer holds.
func WithdrawnReason(kind string) string {
	switch kind {
	case kindRespond:
		return ReasonApprovalWithdrawn
	case kindTurn, kindSteer, kindMode:
		return ReasonMessageWithdrawn
	}
	return ReasonAccessChanged
}

// Timer is a one-shot timer, as time.Timer is.
type Timer interface {
	// C delivers the time once, when the timer fires.
	C() <-chan time.Time
	// Stop prevents the timer from firing; it reports whether it did.
	Stop() bool
}

type sysTimer struct{ t *time.Timer }

func (s sysTimer) C() <-chan time.Time { return s.t.C }
func (s sysTimer) Stop() bool          { return s.t.Stop() }

// ThreadSpec is what a person chooses when creating a thread.
type ThreadSpec struct {
	Name     string // optional: makes the thread a named agent
	Title    string // optional: shown until a title is generated
	Machine  string // tailnet host the agent runs on
	SSHUser  string // account on that machine
	Cwd      string // the project folder on that machine
	Agent    string // agent kind; an adapter must exist for it
	Account  string // optional: the agent's own account (config directory)
	Model    string // optional: the agent's default when empty
	Effort   string // optional: model reasoning effort
	PermMode string // empty means agent.ModeAuto
	// Conductor makes the thread its owner's Conductor (internal/conductor);
	// the store refuses a second live one per owner.
	Conductor bool
	// ProjectID files the chat in one of its owner's projects (checked by
	// the caller); "" for none.
	ProjectID string
	// ProjectLead makes it that project's lead chat (checked by the caller).
	ProjectLead bool
}

// Manager owns the live threads. All methods are safe for concurrent use.
type Manager struct {
	cfg    Config
	ctx    context.Context
	cancel context.CancelFunc

	mu     sync.Mutex
	actors map[string]*actor
	// deleting are the threads whose deletion is being carried out, each
	// with its job (delete.go). No actor starts for one.
	deleting map[string]*deleteJob
	// markMu orders the marking of deletions (delete.go): one at a time,
	// so a thread is marked once. Taken before the commit gate, never
	// under it, and never with mu held.
	markMu sync.Mutex
	// releaseMu makes a deletion's claim release and its removal from the
	// store one step against every other deletion's (delete.go): of the
	// owner's last threads on a machine, the last to leave releases.
	releaseMu sync.Mutex
	closed    bool
	wg        sync.WaitGroup // one per actor goroutine and resumed deletion

	// Test seams around the last handoff of an outbox row to Conn.Write; nil
	// in production. beforeHandoff runs on the sender goroutine just before
	// the row's reservation (the protocol at the top of actor.go);
	// afterHandoff runs just after it, with its outcome (true: reserved and
	// about to be written). Set them before any thread is used.
	beforeHandoff func(rowID string)
	afterHandoff  func(rowID string, handed bool)
}

// New returns a Manager. It starts no thread until one is used; call Resume
// after a hub start to pick up threads that were working.
func New(cfg Config) *Manager {
	if cfg.Now == nil {
		cfg.Now = func() int64 { return time.Now().UnixMilli() }
	}
	if cfg.NewID == nil {
		cfg.NewID = func(prefix string) string { return prefix + "_" + uuid.NewString() }
	}
	if cfg.Rand == nil {
		cfg.Rand = rand.Float64
	}
	if cfg.ModeConfirmTimeout <= 0 {
		cfg.ModeConfirmTimeout = 30 * time.Second
	}
	if cfg.StopConfirmTimeout <= 0 {
		cfg.StopConfirmTimeout = defaultStopConfirmTimeout
	}
	if cfg.Logf == nil {
		cfg.Logf = log.Printf
	}
	if cfg.NewTimer == nil {
		cfg.NewTimer = func(d time.Duration) Timer { return sysTimer{time.NewTimer(d)} }
	}
	if cfg.IdleCloseAfter == 0 {
		cfg.IdleCloseAfter = defaultIdleCloseAfter
	}
	if cfg.DeleteBackoff == nil {
		cfg.DeleteBackoff = deleteBackoff
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{cfg: cfg, ctx: ctx, cancel: cancel, actors: map[string]*actor{}, deleting: map[string]*deleteJob{}}
}

// Close stops every thread actor and waits for all of their goroutines.
// Agents keep running on their machines; a new Manager reattaches.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.cancel()
	m.wg.Wait()
}

func (m *Manager) now() int64 { return m.cfg.Now() }

// Resume starts the actor of every thread that was working when the hub
// stopped: an active status, or agent lines still waiting in the outbox. Each
// reattaches to its runner and replays the log (01 "Failure cases"). So does
// an idle thread whose agent process may still run, while idle close is on:
// that process is closed once its idle time, counted from the last activity
// stored, has passed (idle.go).
func (m *Manager) Resume(ctx context.Context) error {
	ts, err := m.cfg.Store.ListThreads(ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	if err != nil {
		return fmt.Errorf("threads: list threads: %w", err)
	}
	// Deletions a previous hub left under way are completed.
	m.resumeDeletions(ts)
	for _, t := range ts {
		if t.DeletingAt != 0 {
			continue
		}
		// An idle agent is closed once its time has passed, a settled one at
		// once (idle.go): both need their actor.
		working := activeStatus(t.Status) || (t.RunnerProc != "" && (m.cfg.IdleCloseAfter > 0 || t.SettledAt != 0))
		if !working {
			rows, err := m.cfg.Store.PendingOutbox(ctx, t.ID)
			if err != nil {
				return fmt.Errorf("threads: pending outbox of %s: %w", t.ID, err)
			}
			working = len(rows) > 0
		}
		// A stored list of background work is the live process's to say:
		// with a process, its actor reconciles it from the log (setWarm);
		// with none, nothing runs, and the list is cleared here (Sol on
		// ff7bd37).
		if !working && t.Background != "" && t.RunnerProc != "" {
			working = true
		}
		if !working {
			if t.Offline || t.Background != "" {
				if err := m.clearStale(ctx, t.ID); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := m.actorFor(t); err != nil {
			return err
		}
	}
	return nil
}

// clearStale clears, on a thread that Resume leaves without an actor, the
// offline flag and (with no process) the list of background work. Offline
// says the hub tried to reach the thread's machine or
// runner and could not; a thread with nothing to reach (no work, no process
// to follow) is not being reached by this hub, so a flag stored before the
// restart (by an older hub, or for an outage this hub will not retry) says
// nothing true now. The next command that needs the runner finds out, and
// sets it again if the machine cannot be reached. Clearing it is not
// activity: the thread does not move in the sidebar (UpdatedAt stays). It
// holds m.mu, as commitMachine does, so no actor starts for the thread until
// the change is committed.
func (m *Manager) clearStale(ctx context.Context, threadID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return ErrClosed
	}
	if _, ok := m.actors[threadID]; ok {
		return nil // an actor runs it: the flag is its to keep
	}
	old, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	if !old.Offline && old.Background == "" {
		return nil
	}
	t := old
	t.Offline = false
	if t.RunnerProc == "" {
		t.Background = "" // no process: nothing of it runs in the background
	}
	payload, err := marshal(t)
	if err != nil {
		return err
	}
	if _, err := m.cfg.Store.CommitBatch(ctx, threadID, store.Batch{
		ThreadPatch: diffPatch(old, t),
		Events:      []agent.Event{{ThreadID: threadID, Kind: agent.EventThread, Payload: payload, At: m.now()}},
	}); err != nil {
		return fmt.Errorf("threads: clear the stale state of %s: %w", threadID, err)
	}
	return nil
}

// visible is the scope rule of 12 T2: the owner and admins see a thread,
// nobody else learns that it exists.
func visible(c agent.Caller, t agent.Thread) bool {
	if c.Linked != nil {
		// A linked Papaya's agent: only through the hub's own rule
		// (Config.Visible), never as an owner or an admin of this hub.
		return c.Login != "" && c.AgentOf != "" && !c.Admin
	}
	return c.Login != "" && (t.Owner == c.Login || c.Admin || (c.TeamMessage && c.AgentOf != ""))
}

// visible is the rule the manager applies: the base rule, narrowed by
// Config.Visible when one is given. It can only hide more, never show more.
func (m *Manager) visible(c agent.Caller, t agent.Thread) bool {
	if !visible(c, t) {
		return false
	}
	if m.cfg.Visible == nil {
		// A linked Papaya's agent sees only by the hub's own rule: with
		// none, nothing (fail closed).
		return c.Linked == nil
	}
	return m.cfg.Visible(c, t)
}

// CreateThread stores a new idle thread owned by the caller.
func (m *Manager) CreateThread(ctx context.Context, caller agent.Caller, spec ThreadSpec) (agent.Thread, error) {
	if caller.Login == "" {
		return agent.Thread{}, fmt.Errorf("%w: no caller", ErrForbidden)
	}
	ad, ok := m.cfg.Adapters[spec.Agent]
	if !ok {
		return agent.Thread{}, fmt.Errorf("%w: no adapter for agent %q", ErrInvalid, spec.Agent)
	}
	if spec.Machine == "" || spec.Cwd == "" {
		return agent.Thread{}, fmt.Errorf("%w: a thread needs a machine and a folder", ErrInvalid)
	}
	// No mode asked: full access where the agent can run it (Alex,
	// 2026-12-09: "Full everywhere"), else auto. Full by default needs no
	// approver: it is the install's choice, not this caller's grant.
	mode := spec.PermMode
	defaulted := mode == ""
	if defaulted {
		mode = agent.ModeAuto
		if m.cfg.DefaultFull && ad.Capabilities().LiveModeSwitch {
			mode = agent.ModeFull
		}
	}
	if agent.ModeRank(mode) == 0 && mode != agent.ModePlan {
		return agent.Thread{}, fmt.Errorf("%w: unknown permission mode %q", ErrInvalid, mode)
	}
	now := m.now()
	// An agent kind whose mode cannot be changed while it runs is never
	// started above auto: a run whose sender may not run full access could
	// not be brought down to its ceiling (mode.go).
	if mode == agent.ModeFull && !ad.Capabilities().LiveModeSwitch {
		return agent.Thread{}, fmt.Errorf("%w: full access is not available for %s chats yet", ErrInvalid, spec.Agent)
	}
	// Full access is authority-bearing (12 T1): only a person on an enrolled
	// device may start a thread in it.
	if mode == agent.ModeFull && !defaulted && !caller.MayApprove(now) {
		return agent.Thread{}, fmt.Errorf("%w: full access needs an approving device", ErrForbidden)
	}
	eff := strings.TrimSpace(spec.Effort)
	if !validEffortToken(eff) {
		return agent.Thread{}, fmt.Errorf("%w: unknown effort %q", ErrInvalid, eff)
	}
	t := agent.Thread{
		ID: m.cfg.NewID("t"), Owner: caller.Login, Name: spec.Name, Title: spec.Title, ProjectID: spec.ProjectID, ProjectLead: spec.ProjectLead && spec.ProjectID != "",
		Machine: spec.Machine, SSHUser: spec.SSHUser, Cwd: spec.Cwd, Agent: spec.Agent,
		Account: spec.Account, Model: spec.Model, Effort: eff, PermMode: mode,
		NativeSessionID: ad.NewSessionID(), Status: agent.ThreadIdle, CreatedAt: now, UpdatedAt: now,
		Conductor: spec.Conductor,
	}
	if m.cfg.Machine != nil {
		// A quarantined machine never gets a thread (the hub refuses it
		// first), so only its name is taken here.
		t.MachineName = m.cfg.Machine(spec.Machine).Name
	}
	if err := m.cfg.Store.CreateThread(ctx, t); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return agent.Thread{}, fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		return agent.Thread{}, fmt.Errorf("threads: create thread: %w", err)
	}
	// The creation is announced like every other change, so the thread has a
	// committed event and an audit entry from its first moment.
	//
	// store.Store cannot create a thread and commit a batch in one
	// transaction (that would need CreateThread to take the batch, or Batch to
	// carry the new thread). Until it can, a failed announcement removes the
	// thread again: CreateThread then fails with nothing left behind, and a
	// retry with the same spec mints a fresh id and finds the name free.
	payload, err := marshal(t)
	if err == nil {
		var evs []agent.Event
		evs, err = m.gatedCommit(ctx, t.ID, store.Batch{
			Events: []agent.Event{{ThreadID: t.ID, Kind: agent.EventThread, Payload: payload, At: now}},
			Audit:  []store.AuditEntry{auditOf(caller, t, now, "thread.create", t.ID)},
			// The creator was authorised under this policy version; a
			// revocation committed since refuses the thread (12 T7).
			ExpectPolicy: caller.Policy,
			// A creation decided with a person session's authority (full
			// access) must commit before that session ends.
			NotAfter: notAfterOf(caller, now),
		})
		if err == nil {
			t.LastSeq = evs[len(evs)-1].Seq
			return t, nil
		}
	}
	// The removal must happen even when the caller's context is what failed.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if derr := m.cfg.Store.DeleteThread(dctx, t.ID); derr != nil && !errors.Is(derr, store.ErrNotFound) {
		return agent.Thread{}, fmt.Errorf("threads: announce thread: %w (and removing it again failed: %v)", err, derr)
	}
	if errors.Is(err, store.ErrExpired) {
		return agent.Thread{}, fmt.Errorf("%w: %s", ErrForbidden, msgExpired)
	}
	if errors.Is(err, errCommitRefused) {
		return agent.Thread{}, fmt.Errorf("%w: %s", ErrForbidden, refusedMsg(err))
	}
	if m.policyMoved(dctx, caller) {
		return agent.Thread{}, fmt.Errorf("%w: %s", ErrForbidden, msgPolicyMoved)
	}
	return agent.Thread{}, fmt.Errorf("threads: announce thread: %w", err)
}

// Do carries out one browser command and answers it. The command has been
// decoded with agent.DecodeCommand; it is validated again here.
func (m *Manager) Do(ctx context.Context, caller agent.Caller, cmd agent.ClientCommand) agent.Ack {
	if err := cmd.Validate(); err != nil {
		return nack(cmd, CodeInvalid, err.Error())
	}
	if (caller.TeamMessage || caller.Linked != nil) && cmd.Type != agent.CmdMessageSend &&
		!(caller.Linked != nil && caller.Linked.Person && cmd.Type == agent.CmdRunInterrupt) {
		// Across owners, or from a linked Papaya, a message is all that
		// crosses: never a stop, a setting or an answer.
		return nack(cmd, CodeForbidden, "only a message can be sent to that chat")
	}
	switch cmd.Type {
	case agent.CmdMessageSend, agent.CmdRunInterrupt, agent.CmdTaskStop, agent.CmdRequestRespond, agent.CmdThreadSet,
		agent.CmdThreadSettle, agent.CmdThreadUnsettle:
	case agent.CmdQueueEdit:
		if cmd.Op != agent.QueueCancel && cmd.Op != agent.QueueEdit && cmd.Op != agent.QueuePromote {
			return nack(cmd, CodeInvalid, "moving a queued message is not available yet")
		}
	default:
		return nack(cmd, CodeInvalid, cmd.Type+" is not a command for Do")
	}
	threadID := cmd.ThreadID
	if cmd.Type == agent.CmdRequestRespond && threadID == "" {
		req, err := m.cfg.Store.GetRequest(ctx, cmd.RequestID)
		if errors.Is(err, store.ErrNotFound) {
			return nack(cmd, CodeNotFound, "no such request")
		}
		if err != nil {
			return nack(cmd, CodeBusy, "could not read the request: "+err.Error())
		}
		threadID = req.ThreadID
	}
	if cmd.Type == agent.CmdQueueEdit && threadID == "" {
		run, err := m.cfg.Store.GetRun(ctx, cmd.RunID)
		if errors.Is(err, store.ErrNotFound) {
			return nack(cmd, CodeNotFound, msgNotQueued)
		}
		if err != nil {
			return nack(cmd, CodeBusy, "could not read the queued message: "+err.Error())
		}
		threadID = run.ThreadID
	}
	// One retry: an actor that ended itself after a store failure is replaced
	// by a fresh one that replays the log (see actor.fail).
	for attempt := 0; attempt < 2; attempt++ {
		a, err := m.actorForID(ctx, caller, threadID)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return notFound(cmd)
			}
			return nack(cmd, CodeBusy, err.Error())
		}
		reply := make(chan agent.Ack, 1)
		select {
		case a.cmds <- cmdMsg{caller: caller, cmd: cmd, reply: reply}:
		case <-a.done:
			continue
		case <-ctx.Done():
			return nack(cmd, CodeBusy, "not sent: "+ctx.Err().Error())
		}
		select {
		case ack := <-reply:
			return ack
		case <-a.done:
			// The actor answers every command it took before it ends, so
			// a reply may be waiting.
			select {
			case ack := <-reply:
				return ack
			default:
				return nack(cmd, CodeBusy, "the thread stopped; retry with the same clientId")
			}
		case <-ctx.Done():
			// The command may still be carried out; its receipt will
			// answer a retry with the same clientId (12 R1).
			return nack(cmd, CodeBusy, "no answer yet; retry with the same clientId")
		}
	}
	return nack(cmd, CodeBusy, "the thread is restarting; retry with the same clientId")
}

// Subscribe follows one thread's timeline (12 R2). The first frames are a
// snapshot (or, when afterSeq is given and the gap is small, the missed
// events), then a SyncedFrame, then live frames in order.
func (m *Manager) Subscribe(ctx context.Context, caller agent.Caller, threadID string, afterSeq *int64) (*Subscription, error) {
	for attempt := 0; attempt < 2; attempt++ {
		a, err := m.actorForID(ctx, caller, threadID)
		if err != nil {
			return nil, err
		}
		s := newSubscription(a, threadID)
		reply := make(chan error, 1)
		select {
		case a.subReqs <- subReq{sub: s, caller: caller, afterSeq: afterSeq, reply: reply}:
		case <-a.done:
			continue
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case err := <-reply:
			if err != nil {
				s.Close()
				return nil, err
			}
			go s.pump()
			return s, nil
		case <-a.done:
			select {
			case err := <-reply:
				if err == nil {
					go s.pump()
					return s, nil
				}
			default:
			}
			s.Close()
		case <-ctx.Done():
			// The actor may have registered it; closing makes it drop the
			// subscription on its next frame.
			s.Close()
			return nil, ctx.Err()
		}
	}
	return nil, fmt.Errorf("threads: the thread is restarting")
}

// actorForID loads the thread, checks the caller may see it, and returns its
// actor, starting one if needed.
// CallerMode is the mode thread threadID's agent may lend when it calls a
// Papaya tool from run expectRun: the mode that run executes at, from the
// thread's actor (never a copy of the thread). Supervised when expectRun is
// not the active run any more (a delayed call must not borrow a later run's
// ceiling) or there is none (Sol on agent-steer e2cd0c1, 5d7d791).
func (m *Manager) CallerMode(ctx context.Context, threadID, expectRun string) string {
	run, mode := m.callerMode(ctx, threadID)
	if expectRun == "" || run != expectRun {
		return agent.ModeSupervised
	}
	return mode
}

func (m *Manager) callerMode(ctx context.Context, threadID string) (runID, mode string) {
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if err != nil {
		return "", agent.ModeSupervised
	}
	a, err := m.actorFor(t)
	if err != nil {
		return "", agent.ModeSupervised
	}
	q := make(chan callerMode, 1)
	select {
	case a.modeQs <- q:
	case <-a.done:
		return "", agent.ModeSupervised
	case <-ctx.Done():
		return "", agent.ModeSupervised
	}
	select {
	case cm := <-q:
		if cm.runID == "" || agent.ModeRank(cm.mode) <= 0 {
			return cm.runID, agent.ModeSupervised
		}
		return cm.runID, cm.mode
	case <-a.done:
		return "", agent.ModeSupervised
	}
}

// HoldPersonTurn takes a hold on the person's authority of run runID of the
// thread, for a privileged action (typing into a terminal tab, a
// Conductor's start_chat): it succeeds only while that exact run is the
// active one, a person started it (typed or spoken) and no agent's message
// joined it; while held, no agent's message joins it (it queues). The
// returned release must be called when the action is over. The hold is the
// authority at hand-off: the action is admitted while the run is active and
// untainted, and an action already under way (a paste, a chat's creation)
// is not undone if the run ends meanwhile; ending the run only means no new
// hold is given (Sol on e2cd0c1: the accepted lifetime).
func (m *Manager) HoldPersonTurn(ctx context.Context, threadID, runID string) (func(), bool) {
	release, _, ok := m.HoldPersonTurnMode(ctx, threadID, runID)
	return release, ok
}

// HoldPersonTurnMode is HoldPersonTurn that also says the mode the held run
// executes at, read in the same step as the hold: authority and ceiling come
// from the same run at acquisition.
func (m *Manager) HoldPersonTurnMode(ctx context.Context, threadID, runID string) (func(), string, bool) {
	if runID == "" {
		return nil, "", false
	}
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if err != nil {
		return nil, "", false
	}
	a, err := m.actorFor(t)
	if err != nil {
		return nil, "", false
	}
	var mode string
	ask := func(acquire bool) bool {
		reply := make(chan holdReply, 1)
		select {
		case a.holds <- holdMsg{runID: runID, acquire: acquire, reply: reply}:
		case <-a.done:
			return false
		}
		select {
		case r := <-reply:
			if acquire {
				mode = r.mode
			}
			return r.ok
		case <-a.done:
			return false
		}
	}
	if !ask(true) {
		return nil, "", false
	}
	var once sync.Once
	return func() { once.Do(func() { ask(false) }) }, mode, true
}

// BackgroundWork reports whether the thread's agent process has background
// tasks still running, which the store does not show: after its turn ended
// such an agent carries on by itself. Only agents that report their tasks
// (agent.BackgroundReporter: Claude) can say yes; false when no actor or
// process is live. A snapshot, for words shown to agents.
func (m *Manager) BackgroundWork(threadID string) bool {
	m.mu.Lock()
	a := m.actors[threadID]
	m.mu.Unlock()
	return a != nil && a.bgWork.Load()
}

func (m *Manager) actorForID(ctx context.Context, caller agent.Caller, threadID string) (*actor, error) {
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("threads: read thread: %w", err)
	}
	if !m.visible(caller, t) {
		return nil, ErrNotFound
	}
	return m.actorFor(t)
}

func (m *Manager) actorFor(t agent.Thread) (*actor, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, ErrClosed
	}
	if _, ok := m.deleting[t.ID]; ok || t.DeletingAt != 0 {
		return nil, ErrNotFound // being deleted: it takes nothing more
	}
	if a, ok := m.actors[t.ID]; ok {
		return a, nil
	}
	ad, ok := m.cfg.Adapters[t.Agent]
	if !ok {
		return nil, fmt.Errorf("threads: no adapter for agent %q", t.Agent)
	}
	a := newActor(m, t, ad)
	m.actors[t.ID] = a
	m.wg.Add(1)
	go func() {
		defer m.wg.Done()
		a.run()
		m.mu.Lock()
		if m.actors[t.ID] == a {
			delete(m.actors, t.ID)
		}
		m.mu.Unlock()
	}()
	return a, nil
}

// notFound answers a command whose thread is missing or hidden. An answer
// named only by its request says the request is missing, exactly as for a
// request id that does not exist, so a hidden thread's request id tells
// nothing.
func notFound(cmd agent.ClientCommand) agent.Ack {
	if cmd.Type == agent.CmdRequestRespond && cmd.ThreadID == "" {
		return nack(cmd, CodeNotFound, "no such request")
	}
	return nack(cmd, CodeNotFound, "no such thread")
}

func nack(cmd agent.ClientCommand, code, msg string) agent.Ack {
	return agent.Ack{Type: agent.FrameAck, ClientID: cmd.ClientID, Code: code, Error: msg}
}

func auditOf(c agent.Caller, t agent.Thread, now int64, action, target string) store.AuditEntry {
	role := "owner"
	switch {
	case c.Linked != nil:
		role = "linked"
	case c.TeamMessage:
		role = "teammate"
	case t.Owner != c.Login:
		role = "admin"
	}
	return store.AuditEntry{
		At: now, Actor: c.Login, Role: role, Action: action, ThreadID: t.ID,
		Target: target, Outcome: "ok", Policy: c.Policy, Node: c.Node,
	}
}

// HumanInputPending reports an undelivered human follow-up, excluding
// explicit queue entries and messages from other agents.
func (m *Manager) HumanInputPending(threadID string) bool {
	m.mu.Lock()
	a := m.actors[threadID]
	m.mu.Unlock()
	return a != nil && a.humanPending.Load()
}
