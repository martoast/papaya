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
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/tsnode"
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
	// gen rises, in memory, with every policy change made through this hub.
	// Forwarders compare it with the generation they last checked under, so
	// they need not read the store for every frame.
	gen atomic.Int64

	sessMu   sync.Mutex
	sessions []personSession

	// agentHosts are the machines chat threads run on. A node that is one of
	// them hosts agents, and is a worker whatever else is said about it.
	hostsMu    sync.Mutex
	hostsReady bool
	agentHosts map[string]bool

	// tailnet is the last tailnet status read, to resolve machines to node
	// ids (chat_nodes.go).
	tailnet tailnetCache

	ctx    context.Context
	cancel context.CancelFunc
	// sockMu orders socket starts against Close: no socket is added to
	// sockets once Close has begun waiting on it.
	sockMu  sync.Mutex
	closing bool
	sockets sync.WaitGroup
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
	// Tailnet reports the tailnet's nodes, to resolve the machines Papaya
	// runs work on to stable node ids. Nil takes the status source of the
	// Server the Chat is enabled on. None at all, or a failed read, makes
	// every node a worker while any machine is configured (fail closed).
	Tailnet Statuser
	// TailnetTTL is how long one status read is reused. Zero means 10 s.
	TailnetTTL time.Duration
	// Accounts resolves the effective OS identity behind an account on a
	// machine, the key of its owner claim (12 T3). Nil refuses every thread
	// creation: no resolver is built into this version.
	Accounts AccountResolver
	// Threads, when set, is used instead of Manager for every thread
	// operation of the routes and the socket. Tests wrap the manager in it to
	// delay or end operations; nil adapts Manager.
	Threads ThreadService
}

// AccountResolver finds the effective OS identity of an account on a machine
// (docs/chat/12-review-resolutions.md T3): two names for one account must be
// one claim, so the claim is keyed by what the machine says, not by the name
// typed. Resolving it means running a command on the machine.
type AccountResolver interface {
	// EffectiveUser returns a stable identity (the uid) for sshUser on
	// machine, or an error when it cannot be known.
	EffectiveUser(ctx context.Context, machine, sshUser string) (uid string, err error)
}

// unresolvedAccounts is the AccountResolver of a hub built without a runner
// client: it can resolve nothing, so no thread is created on a guessed
// identity.
type unresolvedAccounts struct{}

func (unresolvedAccounts) EffectiveUser(_ context.Context, machine, _ string) (string, error) {
	return "", fmt.Errorf("cannot resolve the account on %s yet", machine)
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
	// maxSessions bounds the person sessions kept in memory.
	maxSessions = 256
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
	if o.TailnetTTL <= 0 {
		o.TailnetTTL = defaultTailnetTTL
	}
	if o.Accounts == nil {
		o.Accounts = unresolvedAccounts{}
	}
	if o.Threads == nil && o.Manager != nil {
		o.Threads = NewThreadService(o.Manager)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Chat{opts: o, ctx: ctx, cancel: cancel}
	c.tailnet.src = o.Tailnet
	return c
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
	m := threads.New(threads.Config{
		Store:    st,
		Adapters: map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}},
		Runners:  unavailableRunners{},
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := m.Resume(ctx); err != nil {
		m.Close()
		st.Close()
		return nil, fmt.Errorf("chat: resume threads: %w", err)
	}
	c := NewChat(ChatOptions{Store: st, Manager: m})
	c.closers = []func() error{func() error { m.Close(); return nil }, st.Close}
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
	var errs []error
	for _, f := range c.closers {
		errs = append(errs, f())
	}
	return errors.Join(errs...)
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

// EnableChat turns on the chat routes and socket for this server. A Chat
// built without a tailnet status source takes this server's.
func (s *Server) EnableChat(c *Chat) {
	c.tailnet.mu.Lock()
	if c.tailnet.src == nil && s.status != nil {
		c.tailnet.src = s.status
	}
	c.tailnet.mu.Unlock()
	s.chat = c
}

// chatRoutes registers the chat API. Every route sits behind the tailnet
// identity middleware and the cross-origin guard like the others.
func (s *Server) chatRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/chat/devices", s.adminOnly(s.listDevices))
	mux.HandleFunc("PUT /api/chat/devices/{nodeId}", s.adminOnly(s.browserOnly(s.enrolDevice)))
	mux.HandleFunc("DELETE /api/chat/devices/{nodeId}", s.adminOnly(s.browserOnly(s.removeDevice)))
	mux.HandleFunc("POST /api/chat/session", s.browserOnly(s.mintSession))
	mux.HandleFunc("DELETE /api/chat/session", s.browserOnly(s.endSession))
	mux.HandleFunc("POST /api/threads", s.browserOnly(s.createThread))
	mux.HandleFunc("GET /api/threads", s.listThreads)
	mux.HandleFunc("GET /api/threads/{id}/history", s.threadHistory)
	mux.HandleFunc("GET /api/items/{id}", s.getItem)
	mux.HandleFunc("GET /ws/chat", s.serveChatWS)
}

// policyChanges are the existing routes whose success changes who may do
// what: saving the team, saving the machine list, a machine joining itself
// (it becomes a machine Papaya runs work on, and its account may change).
var policyChanges = map[string]bool{
	"PUT /api/team":           true,
	"PUT /api/setup/machines": true,
	"POST /api/setup/join":    true,
}

// personOnlyChanges are the policy changes that, once a person device is
// enrolled, need a caller who may approve (12 T1: team, roles and machines
// are authority-bearing). The join is not among them: the machine itself
// runs it, from a shell, with no browser, and it can only add the calling
// machine, which makes it a worker, the safe direction. Device enrolment and
// removal check the same rule in their own handlers.
var personOnlyChanges = map[string]bool{
	"PUT /api/team":           true,
	"PUT /api/setup/machines": true,
}

// errNeedsPersonDevice is the refusal of an authority-bearing change made
// from a worker or without a live person session.
const errNeedsPersonDevice = "this change needs an enrolled device with an active session; make it from your enrolled device"

// chatPolicyBarrier makes the existing team and machine routes a policy
// change for chat (12 T7): the change happens under the gate's write side,
// and its success bumps the store's policy version and the in-memory
// generation before the gate is released, so open sockets re-check their
// subscriptions against it.
//
// Once a person device is enrolled, an admin's change to the team or the
// machines also needs a caller who may approve (12 T1): a program on a
// machine shares its person's tailnet login and must not be able to give
// itself machines. Until the first device is enrolled the admin role alone
// decides, as it always did, so an install that never enrols is unchanged.
func (s *Server) chatPolicyBarrier(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.Path
		if !policyChanges[key] {
			next.ServeHTTP(w, r)
			return
		}
		c := s.chat
		c.gate.Lock()
		defer c.gate.Unlock()
		if personOnlyChanges[key] && !s.mayChangePolicy(r) {
			log.Printf("chat: refused %s: no approving session on an enrolled person device", key)
			writeError(w, http.StatusForbidden, errNeedsPersonDevice)
			return
		}
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if sw.status >= 200 && sw.status < 300 {
			c.bumpLocked(r.Context())
		}
	})
}

// mayChangePolicy reports whether r may go on to an authority-bearing
// change. A member is passed on, to be refused by the admin check exactly as
// before; with no device enrolled yet, the admin check alone decides.
func (s *Server) mayChangePolicy(r *http.Request) bool {
	if tsnode.RoleFrom(r.Context()) == tsnode.RoleMember {
		return true
	}
	st := s.store()
	if st == nil || len(st.Devices()) == 0 {
		return true
	}
	f, ok := factsOf(r)
	if !ok {
		return false
	}
	caller, _, err := s.callerOf(r.Context(), f, sessionToken(r))
	return err == nil && caller.MayApprove(s.chat.now().UnixMilli())
}

// bumpLocked raises the policy version in the store and the generation in
// memory. The caller holds the gate's write side.
func (c *Chat) bumpLocked(ctx context.Context) {
	// The generation rises even if the store fails: open sockets re-check,
	// which is the safe direction.
	c.gen.Add(1)
	if _, err := c.opts.Store.BumpPolicyVersion(ctx); err != nil {
		log.Printf("chat: policy version not raised: %v", err)
	}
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
