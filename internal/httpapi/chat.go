package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Chat is the browser-facing side of Papaya chat: the person-device and
// session records that decide who may approve (docs/chat/12-review-resolutions.md
// T1), the thread routes and the /ws/chat socket. It exists only when chat is
// switched on (PAPAYA_CHAT=1); a Server without one registers none of it.
//
// One Chat may back several Servers (tests serve each tailnet identity from
// its own Server); everything it keeps is shared between them.
type Chat struct {
	opts ChatOptions

	// gate is the policy gate of 12 T7, as far as this package reaches: a
	// change of who may do what (a device enrolled or removed, the team or the
	// machines saved) takes the write side for the change, the policy bump and
	// the rise of gen; a frame forwarded from a thread subscription is checked
	// and queued under the read side. A frame queued after a revocation was
	// checked against it.
	gate sync.RWMutex
	// gen rises, in memory, with every policy change made through this hub,
	// after the store's policy version has durably risen and before the
	// change is applied. Forwarders and the socket writer compare it with the
	// generation a frame was authorised under, so they need not read the
	// store for every frame.
	gen atomic.Int64

	// onePerson is the pilot switch pilotOnePerson (chat_caps.go), copied so
	// a test can lift it for one Chat without touching another.
	onePerson bool
	// Test seams, nil in production: beforeWrite runs in each socket's
	// writer as it takes a frame; beforeHandoff in a socket's writer after a
	// protected frame passed its check, with the gate's read side held, just
	// before the bytes are written; afterHandoff when that write returned,
	// just before the read side is released; frameQueued after a protected frame was
	// queued; gateWait just before an authority takes the gate's read side,
	// with the caller's login; callerBuilt when an authority was built, under
	// the gate; afterBump inside a policy transition, after the durable bump
	// and before the change is applied, with the write side held; lockWait
	// just before a transition takes the write side; saveIDErr
	// replaces the result of recording a machine identity (atomic: a test
	// changes it while the hub runs). The others are set before any request.
	beforeWrite   func()
	beforeHandoff func()
	afterHandoff  func()
	frameQueued   func(v any)
	gateWait      func(login string)
	callerBuilt   func(login string, c agent.Caller, err error)
	afterBump     func()
	lockWait      func()
	saveIDErr     atomic.Pointer[func(setup.MachineID) error]
	// commitGateWait runs in the thread manager's commit, after the decision
	// and just before the commit gate takes the read side (CommitGate);
	// beforeIDSave in a verification after its remote lookup, just before it
	// takes the write side to save what it found (chat_nodes.go).
	commitGateWait func()
	beforeIDSave   func(host string)

	// sessionCap is the most live person sessions one login may hold; a
	// mint past it is refused (mintSession). Never an eviction.
	sessionCap int

	// latch is the fail-closed latch of a quarantine whose persistence
	// failed (chat_nodes.go): the hosts it holds are unusable as targets and,
	// while it holds any, no device may approve anywhere. It is set and
	// cleared only with the gate's write side held; latchMu guards the map
	// for readers that hold the read side or no side.
	latchMu sync.Mutex
	latch   map[string]bool
	// startPending are the configured machines whose identity was loaded
	// from disk at start and has not been verified in this process yet
	// (chat_restart.go). While it holds any, approvals are paused
	// install-wide and the commit gate refuses, as for the latch. Seeded
	// once, under the write side, before the hub serves; a host leaves it
	// when it is verified in this run or is no longer configured. Guarded by
	// latchMu.
	startPending map[string]bool
	// verifyFlipped is set when a verification made a host trusted that was
	// not trusted in this run before, so the pass that did it tells every
	// open socket to rebuild its caller (a new hello) once it is done.
	verifyFlipped atomic.Bool
	// markerErr replaces the result of writing a quarantine marker
	// (chat_restart.go); a test seam like saveIDErr.
	markerErr atomic.Pointer[func(host string) error]

	// recGen is the generation of each machine identity record, raised by
	// every write and every transition of it; recMu orders the record
	// writers and guards recGen (chat_nodes.go, "Writers of identity
	// records"). It is taken after the gate, never before it.
	recMu  sync.Mutex
	recGen map[string]uint64
	// runVerified are the hosts whose identity was confirmed on the actual
	// endpoint in THIS process (a verification that matched the record, a
	// first identification, or an acceptance). A record read from disk is
	// trusted only once its host is here: what a previous process knew,
	// including a quarantine it could not record, is not evidence now
	// (reviews/chat-core-b7-d3111be.md). Guarded by recMu.
	runVerified map[string]bool

	// vis is the visibility rule of the Server the Chat is enabled on, for
	// the thread manager (Visible); srv is that Server (DialTarget).
	vis atomic.Pointer[func(agent.Caller, agent.Thread) bool]
	srv atomic.Pointer[Server]
	// ids are machine identities and their verification (chat_nodes.go).
	ids identityCache
	// claims is the journal of account claims not yet followed by their
	// thread (chat_claims.go).
	claims claimJournal
	// The verifier: started once, kicked when the machines change.
	verifyOnce sync.Once
	kick       chan struct{}
	bg         sync.WaitGroup

	sessMu   sync.Mutex
	sessions []personSession

	// agentHosts are the machines chat threads run on. A node that is one of
	// them hosts agents, and is a worker whatever else is said about it.
	hostsMu    sync.Mutex
	hostsReady bool
	agentHosts map[string]bool

	ctx    context.Context
	cancel context.CancelFunc
	// sockMu orders socket starts against Close: no socket is added to
	// sockets once Close has begun waiting on it.
	sockMu  sync.Mutex
	closing bool
	sockets sync.WaitGroup
	// open are the open chat sockets, so a device enrolled or removed can
	// tell its own sockets at once (nudgeNode). Guarded by sockMu.
	open map[*chatSocket]struct{}

	closers []func() error
}

// Ticker is a source of ticks, as time.Ticker is.
type Ticker interface {
	C() <-chan time.Time
	Stop()
}

type sysTicker struct{ t *time.Ticker }

func (s sysTicker) C() <-chan time.Time { return s.t.C }
func (s sysTicker) Stop()               { s.t.Stop() }

// ChatOptions builds a Chat.
type ChatOptions struct {
	// Store is the chat store; Manager runs the threads in it.
	Store   store.Store
	Manager *threads.Manager
	// Now is the clock. Give the Manager the same one: a session's expiry is
	// compared with the manager's time. Nil uses the system clock.
	Now func() time.Time
	// NewTicker makes the ticker the sidebar of a socket polls the store on.
	// Nil uses the system clock; a test passes ticks it sends itself.
	NewTicker func(d time.Duration) Ticker
	// NewCapsTicker makes the ticker on which an open socket rebuilds its
	// caller, so an idle socket learns that it may no longer (or may now)
	// answer approvals. Nil uses the system clock; a test passes ticks it
	// sends itself.
	NewCapsTicker func(d time.Duration) Ticker
	// SessionTTL is how long a person session lasts. Zero means 12 hours.
	SessionTTL time.Duration
	// SocketQueueFrames and SocketQueueBytes bound what waits to be written to
	// one socket; a client that lets either fill is dropped. Zero takes the
	// hub's defaults (1000 frames, 8 MB).
	SocketQueueFrames int
	SocketQueueBytes  int64
	// SocketWriteTimeout bounds the write of one protected frame, during
	// which the socket's writer holds the gate's read side (chat_guard.go):
	// the longest a slow client can delay a policy change. Past it the
	// socket is closed. Zero takes the hub's default, 5 s.
	SocketWriteTimeout time.Duration
	// Identify verifies the machines Papaya runs work on: what the tailnet
	// answers for the address dialled for each (chat_nodes.go). Nil takes
	// the tailnet node of the Server the Chat is enabled on. With none at
	// all no machine is ever verified, so no device may approve while any
	// machine is configured (fail closed).
	Identify HostIdentifier
	// VerifyEvery is how often every machine identity is checked again.
	// Zero means 10 minutes. NewVerifyTicker makes that ticker; nil uses
	// the system clock.
	VerifyEvery     time.Duration
	NewVerifyTicker func(d time.Duration) Ticker
	// StateDir is where the journal of account claims is kept
	// (chat_claims.go). "" keeps it in memory: a claim stranded by a crash
	// is then not reported after the restart.
	StateDir string
	// Terminals lists the open terminal tabs, for the shared-account check
	// of 12 T3. Nil takes the hub of the Server the Chat is enabled on.
	Terminals TerminalLister
	// Accounts resolves the effective OS identity behind an account on a
	// machine, the key of its owner claim (12 T3), over a connection
	// DialTarget checked. Nil refuses every thread creation: no resolver is
	// built into this version.
	Accounts AccountResolver
	// Targets opens the SSH connections of chat work, each checked against
	// its target's verified identity on the connection itself (DialTarget).
	// *sshx.Pool is one. Nil: no machine can be reached for chat work, so no
	// thread can be created.
	Targets TargetDialer
	// Threads, when set, is used instead of Manager for every thread
	// operation of the routes and the socket. Tests wrap the manager in it to
	// delay or end operations; nil adapts Manager.
	Threads ThreadService
}

// AccountResolver finds the effective OS identity of an account on a machine
// (docs/chat/12-review-resolutions.md T3): two names for one account must be
// one claim, so the claim is keyed by what the machine says, not by the name
// typed. Resolving it means running a command on the machine, over conn: a
// connection DialTarget checked against the machine's verified identity, for
// conn.User, so the identity resolved is the verified machine's.
type AccountResolver interface {
	// EffectiveUser returns a stable identity (the uid) of conn.User on
	// conn's machine, or an error when it cannot be known.
	EffectiveUser(ctx context.Context, conn *TargetConn) (uid string, err error)
}

// unresolvedAccounts is the AccountResolver of a hub built without a runner
// client: it can resolve nothing, so no thread is created on a guessed
// identity.
type unresolvedAccounts struct{}

func (unresolvedAccounts) EffectiveUser(_ context.Context, conn *TargetConn) (string, error) {
	return "", fmt.Errorf("cannot resolve the account on %s yet", conn.Host)
}

// ThreadSubscription is one thread subscription: frames until it ends, and
// a way to end it. *threads.Subscription is one.
type ThreadSubscription interface {
	Frames() <-chan any
	Close()
}

// ThreadService is what the chat routes and socket need from the thread
// manager.
type ThreadService interface {
	CreateThread(ctx context.Context, caller agent.Caller, spec threads.ThreadSpec) (agent.Thread, error)
	Do(ctx context.Context, caller agent.Caller, cmd agent.ClientCommand) agent.Ack
	Subscribe(ctx context.Context, caller agent.Caller, threadID string, afterSeq *int64) (ThreadSubscription, error)
}

// NewThreadService adapts a thread manager to ThreadService.
func NewThreadService(m *threads.Manager) ThreadService { return managerService{m} }

type managerService struct{ m *threads.Manager }

func (s managerService) CreateThread(ctx context.Context, c agent.Caller, spec threads.ThreadSpec) (agent.Thread, error) {
	return s.m.CreateThread(ctx, c, spec)
}

func (s managerService) Do(ctx context.Context, c agent.Caller, cmd agent.ClientCommand) agent.Ack {
	return s.m.Do(ctx, c, cmd)
}

func (s managerService) Subscribe(ctx context.Context, c agent.Caller, id string, after *int64) (ThreadSubscription, error) {
	sub, err := s.m.Subscribe(ctx, c, id, after)
	if err != nil {
		// A nil *threads.Subscription must not become a non-nil interface.
		return nil, err
	}
	return sub, nil
}

// Limits of the chat routes and socket.
const (
	defaultSessionTTL = 12 * time.Hour
	// shellPollEvery is how often a socket's sidebar reads new events. The
	// manager has no hook for "any thread changed", so the sidebar polls.
	shellPollEvery = 250 * time.Millisecond
	// maxThreadSubs bounds the thread subscriptions of one socket.
	maxThreadSubs = 32
	// maxHistoryPage caps a history page.
	maxHistoryPage = 100
	// commandTimeout bounds one socket command.
	commandTimeout = 30 * time.Second
	// maxCommandsInFlight bounds the commands one socket runs at once; the
	// others wait their turn.
	maxCommandsInFlight = 8
	// maxCommandsQueued bounds the commands one socket has waiting or
	// running; past it a command is refused as busy.
	maxCommandsQueued = 64
	// capsCheckEvery is how often an open socket re-checks, unprompted,
	// whether its caller may answer approvals: a session expires without
	// any frame.
	capsCheckEvery = 30 * time.Second
	// maxSessions bounds the person sessions kept in memory, over every
	// login; maxSessionsPerLogin bounds one login's. Past either a mint is
	// refused; a live session is never evicted.
	maxSessions         = 256
	maxSessionsPerLogin = 32
)

// NewChat returns a Chat over a store and its manager.
func NewChat(o ChatOptions) *Chat {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.NewTicker == nil {
		o.NewTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.NewCapsTicker == nil {
		o.NewCapsTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.SessionTTL <= 0 {
		o.SessionTTL = defaultSessionTTL
	}
	if o.VerifyEvery <= 0 {
		o.VerifyEvery = defaultVerifyEvery
	}
	if o.NewVerifyTicker == nil {
		o.NewVerifyTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.Accounts == nil {
		o.Accounts = unresolvedAccounts{}
	}
	if o.Threads == nil && o.Manager != nil {
		o.Threads = NewThreadService(o.Manager)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Chat{opts: o, ctx: ctx, cancel: cancel, onePerson: pilotOnePerson, kick: make(chan struct{}, 1),
		sessionCap: maxSessionsPerLogin, latch: map[string]bool{}, startPending: map[string]bool{},
		recGen: map[string]uint64{}, runVerified: map[string]bool{}, open: map[*chatSocket]struct{}{}}
	c.ids.src = o.Identify
	c.ids.mem = map[string]setup.MachineID{}
	c.ids.retry = map[string]time.Time{}
	c.claims.path = claimJournalPath(o.StateDir)
	// A quarantine a previous process could not record in the settings but
	// did mark beside them holds again, before anything can be asked
	// (chat_restart.go). Nothing can hold the gate yet.
	c.loadMarkers()
	return c
}

// Visible reports whether caller may see t under the visibility rule of the
// Server this Chat is enabled on (seesOwned): the rule the thread manager is
// given (threads.Config.Visible), so it holds for every caller of the
// manager, not only the routes here that check it first. Before the Chat is
// enabled nothing is visible.
func (c *Chat) Visible(caller agent.Caller, t agent.Thread) bool {
	f := c.vis.Load()
	return f != nil && (*f)(caller, t)
}

// OpenChat opens the chat store at <stateDir>/chat/papaya.db, with the state
// directory as its trusted root (never a path from a request), and starts a
// thread manager on it with the Claude adapter. Its tailnet status source is
// the one of the Server it is enabled on. No runner client and no account
// resolver are built into this version, so creating a thread is refused and
// a thread that needs its agent fails visibly.
func OpenChat(stateDir string) (*Chat, error) {
	root, err := filepath.Abs(stateDir)
	if err != nil {
		return nil, fmt.Errorf("chat: state directory: %w", err)
	}
	st, err := store.OpenSQLiteWithOptions(filepath.Join(root, "chat", "papaya.db"), store.SQLiteOptions{TrustedRoot: root})
	if err != nil {
		return nil, fmt.Errorf("chat: open store: %w", err)
	}
	var c *Chat
	m := threads.New(threads.Config{
		Store:    st,
		Adapters: map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}},
		Runners:  unavailableRunners{},
		// c is set below, before any thread can be reached.
		Visible: func(caller agent.Caller, t agent.Thread) bool { return c.Visible(caller, t) },
		// Until then (Resume commits no command batch) it refuses.
		CommitGate: func(ctx context.Context) (func(), bool) { return c.CommitGate(ctx) },
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.Resume(ctx); err != nil {
		m.Close()
		st.Close()
		return nil, fmt.Errorf("chat: resume threads: %w", err)
	}
	c = NewChat(ChatOptions{Store: st, Manager: m, StateDir: chatStateDir(root)})
	c.closers = []func() error{func() error { m.Close(); return nil }, st.Close}
	if _, err := c.CheckClaims(ctx); err != nil {
		log.Printf("chat: check stranded account claims: %v", err)
	}
	return c, nil
}

// Close ends every chat socket, waits for them, and closes what OpenChat
// opened.
func (c *Chat) Close() error {
	c.sockMu.Lock()
	c.closing = true
	c.sockMu.Unlock()
	c.cancel()
	c.sockets.Wait()
	c.bg.Wait()
	var errs []error
	for _, f := range c.closers {
		errs = append(errs, f())
	}
	return errors.Join(errs...)
}

// track adds or removes an open socket.
func (c *Chat) track(k *chatSocket, open bool) {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	if open {
		c.open[k] = struct{}{}
	} else {
		delete(c.open, k)
	}
}

// nudgeNode makes every open socket of node rebuild its caller now, and send
// a new hello if what it says changed: a device enrolled or removed learns it
// at once rather than on the slow ticker. It never waits: a socket already
// nudged needs no second nudge.
func (c *Chat) nudgeNode(node string) {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	for k := range c.open {
		if k.facts.node == node {
			select {
			case k.nudge <- struct{}{}:
			default:
			}
		}
	}
}

// nudgeAll makes every open socket rebuild its caller now, and send a new
// hello if what it says changed: approvals resumed after start-up
// verification, or after an operator's request was applied. It never waits.
func (c *Chat) nudgeAll() {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	for k := range c.open {
		select {
		case k.nudge <- struct{}{}:
		default:
		}
	}
}

// Wait blocks until every chat socket has ended and all of its goroutines
// (subscriptions, sidebar, pumps) have returned.
func (c *Chat) Wait() { c.sockets.Wait() }

// socketStarted registers a socket; false once Close has begun.
func (c *Chat) socketStarted() bool {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	if c.closing {
		return false
	}
	c.sockets.Add(1)
	return true
}

func (c *Chat) now() time.Time { return c.opts.Now() }

// readGate takes the gate's read side for an authority of login. Lock order:
// the gate comes before any per-socket, per-thread or session lock, and its
// write side is never requested while its read side is held.
func (c *Chat) readGate(login string) {
	if h := c.gateWait; h != nil {
		h(login)
	}
	c.gate.RLock()
}

// writeGate takes the gate's write side, for a policy transition. It is
// never called with the read side held (sync.RWMutex is not reentrant, and a
// waiting writer blocks new readers).
func (c *Chat) writeGate() {
	if h := c.lockWait; h != nil {
		h()
	}
	c.gate.Lock()
}

// CommitGate is the commit fence of the thread manager this Chat runs
// (threads.Config.CommitGate; reviews/chat-core-b7-974546e.md finding 1). It
// takes the gate's read side for the commit of a batch that carries a
// caller's authority and keeps it until the store's commit returned. Every
// policy transition, the quarantine included, takes the write side, so a
// transition is entirely before the commit's gate or entirely after the
// commit returned. While the fail-closed latch holds (a quarantine that
// could not be recorded, so the policy version may not have moved), while a
// machine loaded from disk at start is not yet verified in this process
// (chat_restart.go), or once the chat has closed, it refuses: the read side is released and ok is false,
// and the manager writes nothing.
//
// The linearisation point of a decision's commit against the policy is the
// acquisition of the read side here. A transition waits at most for the
// commits holding it, each bounded by the store's commit time.
//
// The one caller that already holds the read side, a thread creation (held
// across its claim and its creation), marks its context (withReadSideHeld):
// the gate then checks without locking again, since sync.RWMutex is not
// reentrant and a waiting writer would block a second read lock forever.
func (c *Chat) CommitGate(ctx context.Context) (release func(), ok bool) {
	if c == nil {
		return nil, false
	}
	if readSideHeld(ctx) {
		// The latch cannot change while the read side is held.
		if c.approvalsHeld() || c.ctx.Err() != nil {
			return nil, false
		}
		return func() {}, true
	}
	if h := c.commitGateWait; h != nil {
		h()
	}
	c.gate.RLock()
	if c.approvalsHeld() || c.ctx.Err() != nil {
		c.gate.RUnlock()
		return nil, false
	}
	return c.gate.RUnlock, true
}

// readSideKey marks a context whose goroutine holds the gate's read side.
type readSideKey struct{}

// withReadSideHeld marks ctx: the goroutine using it holds the gate's read
// side for as long as it uses ctx.
func withReadSideHeld(ctx context.Context) context.Context {
	return context.WithValue(ctx, readSideKey{}, true)
}

func readSideHeld(ctx context.Context) bool {
	held, _ := ctx.Value(readSideKey{}).(bool)
	return held
}

// EnableChat turns on the chat routes and socket for this server. A Chat
// built without a machine identifier takes this server's tailnet node, and
// without a terminal list this server's hub; the first Server a Chat is
// enabled on gives it its visibility rule and runs its verifier.
func (s *Server) EnableChat(c *Chat) {
	c.ids.mu.Lock()
	if c.ids.src == nil {
		if id, ok := s.status.(HostIdentifier); ok {
			c.ids.src = id
		}
	}
	c.ids.mu.Unlock()
	vis := s.callerSees
	c.vis.CompareAndSwap(nil, &vis)
	c.srv.CompareAndSwap(nil, s)
	s.chat = c
	c.verifyOnce.Do(func() {
		// Start-up is fail closed (chat_restart.go): every machine whose
		// identity was loaded from disk is marked not yet verified in this
		// run, under the write side and before the verifier or any request
		// can run, and the verifier checks them at once.
		start := s.seedStartup()
		c.bg.Add(1)
		go c.runVerifier(s, start)
	})
}

// runVerifier checks, first, the machines start-up left unverified (start),
// then every machine identity again on each tick and whenever the machine
// list was saved, until the Chat closes.
func (c *Chat) runVerifier(s *Server, start []string) {
	defer c.bg.Done()
	t := c.opts.NewVerifyTicker(c.opts.VerifyEvery)
	defer t.Stop()
	s.startupVerify(c.ctx, start)
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-t.C():
		case <-c.kick:
		}
		s.VerifyMachines(c.ctx)
	}
}

// kickVerifier asks the verifier for a pass now, without waiting for it.
func (c *Chat) kickVerifier() {
	select {
	case c.kick <- struct{}{}:
	default:
	}
}

// chatRoutes registers the chat API. Every route sits behind the tailnet
// identity middleware and the cross-origin guard like the others.
func (s *Server) chatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/chat/devices", s.chatOn(s.chatAdminOnly(s.listDevices)))
	mux.HandleFunc("PUT /api/chat/devices/{nodeId}", s.chatOn(s.chatAdminOnly(s.chatBrowserOnly(s.enrolDevice))))
	mux.HandleFunc("DELETE /api/chat/devices/{nodeId}", s.chatOn(s.chatAdminOnly(s.chatBrowserOnly(s.removeDevice))))
	mux.HandleFunc("POST /api/chat/session", s.chatOn(s.chatBrowserOnly(s.mintSession)))
	mux.HandleFunc("DELETE /api/chat/session", s.chatOn(s.chatBrowserOnly(s.endSession)))
	mux.HandleFunc("POST /api/chat/machines/verify", s.chatOn(s.adminOnly(s.browserOnly(s.verifyMachinesRoute))))
	mux.HandleFunc("POST /api/threads", s.chatOn(s.browserOnly(s.createThread)))
	mux.HandleFunc("GET /api/threads", s.chatOn(s.listThreads))
	mux.HandleFunc("GET /api/threads/{id}/history", s.chatOn(s.threadHistory))
	mux.HandleFunc("GET /api/items/{id}", s.chatOn(s.getItem))
	mux.HandleFunc("GET /ws/chat", s.chatOn(s.serveChatWS))
}

// unavailableRunners is the runner client of a hub built without one. Every
// call fails with errNoRunnerClient, so a thread that needs its agent fails
// at once, visibly, instead of waiting for a machine that will never answer.
type unavailableRunners struct{}

var errNoRunnerClient = errors.New("the runner client is not built into this version")

var _ runner.Client = unavailableRunners{}

func (unavailableRunners) EnsureBinary(context.Context, runner.Target) (string, error) {
	return "", errNoRunnerClient
}
func (unavailableRunners) Start(context.Context, runner.Target, runner.Spec) error {
	return errNoRunnerClient
}
func (unavailableRunners) Attach(context.Context, runner.Target, string, int64, int64) (runner.Conn, error) {
	return nil, errNoRunnerClient
}
func (unavailableRunners) List(context.Context, runner.Target) ([]runner.ThreadInfo, error) {
	return nil, errNoRunnerClient
}
func (unavailableRunners) Stop(context.Context, runner.Target, string, bool) error {
	return errNoRunnerClient
}
func (unavailableRunners) RemoveState(context.Context, runner.Target, string) error {
	return errNoRunnerClient
}
