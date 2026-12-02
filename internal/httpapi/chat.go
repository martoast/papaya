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
	// SessionTTL is how long a person session lasts. Zero means 12 hours.
	SessionTTL time.Duration
	// SocketQueueFrames and SocketQueueBytes bound what waits to be written to
	// one socket; a client that lets either fill is dropped. Zero takes the
	// hub's defaults (1000 frames, 8 MB).
	SocketQueueFrames int
	SocketQueueBytes  int64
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
	if o.SessionTTL <= 0 {
		o.SessionTTL = defaultSessionTTL
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Chat{opts: o, ctx: ctx, cancel: cancel}
}

// OpenChat opens the chat store at <stateDir>/chat/papaya.db, with the state
// directory as its trusted root (never a path from a request), and starts a
// thread manager on it with the Claude adapter. No runner client is built
// into this version, so every thread that needs its agent fails visibly.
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

// EnableChat turns on the chat routes and socket for this server.
func (s *Server) EnableChat(c *Chat) { s.chat = c }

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

// policyChanges are the existing routes whose success changes who may reach
// a machine: saving the team, saving the machine list.
var policyChanges = map[string]bool{
	"PUT /api/team":           true,
	"PUT /api/setup/machines": true,
}

// chatPolicyBarrier makes the existing team and machine routes a policy
// change for chat (12 T7): the change happens under the gate's write side,
// and its success bumps the store's policy version and the in-memory
// generation before the gate is released, so open sockets re-check their
// subscriptions against it.
func (s *Server) chatPolicyBarrier(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !policyChanges[r.Method+" "+r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		c := s.chat
		c.gate.Lock()
		defer c.gate.Unlock()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		if sw.status >= 200 && sw.status < 300 {
			c.bumpLocked(r.Context())
		}
	})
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
