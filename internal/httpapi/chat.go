package httpapi

import (
	"cmp"
	"context"
	"fmt"
	"github.com/martoast/papaya/internal/usage"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/memory"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/voice"
	"github.com/martoast/papaya/internal/webpush"
)

// Chat is the browser-facing side of Papaya chat: the person-device and
// session records that decide who may approve (docs/chat/12-review-resolutions.md
// T1), the thread routes and the /ws/chat socket. It exists only when chat is
// switched on (PAPAYA_CHAT=1); a Server without one registers none of it.
//
// One Chat may back several Servers (tests serve each tailnet identity from
// its own Server); everything it keeps is shared between them.
type Chat struct {
	// openRouter keeps OpenRouter's model catalogue (chat_openrouter.go).
	openRouter openRouterCatalog
	// humanChecks keeps Colibrí's human-check records (chat_humancheck.go).
	humanChecks humanChecks
	opts        ChatOptions

	// pushFail is each person's last notification that reached no device
	// (chat_push.go).
	pushFailMu sync.Mutex
	pushFail   map[string]pushFailure

	// ledgerMu serialises the Conductor's ledger edits (ledger_set,
	// set_goal, note_agent), which read, change and write it back.
	ledgerMu sync.Mutex

	// mem holds each person's long-term memory store (chat_memory.go).
	mem memories

	// sentry is the watcher's memory (chat_watcher.go).
	sentry watcher

	// The Conductor's overview board (chat_conductor.go), made on first use.
	boardOnce sync.Once
	boardV    *conductor.Board
	// watch are the Conductors' live watch_agent watches.
	watch watches

	// signIns are the provider sign-ins started and not finished
	// (chat_accounts.go).
	signIns signIns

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

	// linkedTerminal: a terminal may be opened for a chat
	// (pilotLinkedTerminal, or ChatOptions.LinkedTerminal for testing).
	linkedTerminal bool
	// deleteThread: a chat may be deleted (pilotDeleteThread, or
	// ChatOptions.DeleteThread when set).
	deleteThread bool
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
	// ledgerReadErr makes ledger reads fail (a test seam like saveIDErr).
	ledgerReadErr atomic.Bool
	// relayCrashAfterSend makes relayDecision stop right after its send
	// committed, before it records it (a crash; a test seam).
	relayCrashAfterSend atomic.Bool
	// relayBeforeSend runs in relayDecision just before its send (tests).
	relayBeforeSend atomic.Pointer[func()]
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
	// fed is linked Papayas (federation.go); nil until the hub enables it.
	fed atomic.Pointer[federation]
	// ids are machine identities and their verification (chat_nodes.go).
	ids identityCache
	// claims is the journal of account claims not yet followed by their
	// thread (chat_claims.go).
	claims claimJournal
	// firstBusy: a background first identification runs
	// (identifyFirstLater).
	firstBusy atomic.Bool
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

	// attachMu makes an upload's check of the totals and its insert one
	// step; uploadSlots bounds the uploads received at once
	// (chat_attach.go).
	attachMu    sync.Mutex
	uploadSlots chan struct{}
	// Test seams, nil in production (chat_attach.go): beforeUploadCommit
	// runs once an upload's bytes are received and inspected, just before
	// its commit takes the gate; beforeServe once a download is authorised,
	// just before its headers and bytes are handed to the connection;
	// beforeServeHandoff before each bounded write of a download takes the
	// gate (n: 0 the headers, 1 the first chunk, ...), duringServeHandoff
	// once that write was admitted, with the read side held, just before it.
	beforeUploadCommit func()
	// beforeAccountWrite runs before an account change takes the gate to
	// check its caller again and write the vault (atAccountWrite).
	beforeAccountWrite func()
	beforeServe        func()
	beforeServeHandoff func(n int)
	duringServeHandoff func(n int)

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
	// manualShellTick is true when the caller supplied ChatOptions.NewTicker
	// to drive sidebar polls deterministically (tests).
	manualShellTick bool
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
	// Voice opens voice calls to a Conductor (chat_voice.go); nil = off.
	Voice voice.Driver
	// ScanSessions, ReadSession, StopSessionProcess run on a verified machine
	// target via papaya-runner for native session import (chat_import.go).
	ScanSessions       func(ctx context.Context, target runner.Target, agentFilter string, limit int) ([]runner.NativeSession, error)
	ReadSession        func(ctx context.Context, target runner.Target, agentKind, sessionID string, maxItems int) (*runner.NativeTranscript, error)
	StopSessionProcess func(ctx context.Context, target runner.Target, pid int, tmuxPane string) error
	// ChatMachines is the environment's ceiling on the machines chat may run
	// on (PAPAYA_CHAT_MACHINES: configured machine names); nil when it is not
	// set (chat_machines.go).
	ChatMachines []string
	// Store is the chat store; Manager runs the threads in it.
	Store   store.Store
	Manager *threads.Manager
	// Now is the clock. Give the Manager the same one: a session's expiry is
	// compared with the manager's time. Nil uses the system clock.
	Now func() time.Time
	// NewTicker makes the ticker the sidebar of a socket polls the store on.
	// Nil uses the system clock with immediate post-commit wakes (when the
	// store implements store.ChangeNotifier) and a slow fallback tick; a test
	// passes ticks it sends itself for deterministic ordering.
	NewTicker func(d time.Duration) Ticker
	// NewCapsTicker makes the ticker on which an open socket rebuilds its
	// caller, so an idle socket learns that it may no longer (or may now)
	// answer approvals. Nil uses the system clock; a test passes ticks it
	// sends itself.
	NewCapsTicker func(d time.Duration) Ticker
	// EnrolledApprovals turns on the old rule that only an enrolled device
	// with a live person session ("Confirm it is you"), on a machine that
	// runs no agents, may approve. Off (the default, Alex 2026-12-08): any
	// device the person signs in from may approve; only an install-wide
	// pause (a machine not verified) stops approvals, and agents never may.
	EnrolledApprovals bool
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
	// WatchEvery is how often the watcher looks at everyone's chats
	// (chat_watcher.go). Zero means 30 seconds; negative turns the watcher
	// off. NewWatchTicker makes that ticker; nil uses the system clock.
	WatchEvery     time.Duration
	NewWatchTicker func(d time.Duration) Ticker
	// BriefAt is the hour, "HH:MM" in each person's own time zone, of their
	// morning brief (chat_brief.go). Empty means "08:00"; "off" turns it
	// off. NewBriefTicker makes the ticker it checks on (each minute); nil
	// uses the system clock.
	BriefAt        string
	NewBriefTicker func(d time.Duration) Ticker
	// PushHook, when set, replaces Chat.Notify for the watcher and notify_person
	// (tests): a phone notification to every device of login, and how many
	// it reached. chatID is the chat it opens, tag collapses repeats.
	PushHook func(ctx context.Context, login, title, body, chatID, tag string) (int, error)
	// RetryAfter is the verifier's timer for retrying a machine that did
	// not answer: a channel that receives once d has passed, and a stop.
	// Nil uses the system clock.
	RetryAfter func(d time.Duration) (<-chan time.Time, func())
	// StateDir is where the journal of account claims is kept
	// (chat_claims.go). "" keeps it in memory: a claim stranded by a crash
	// is then not reported after the restart.
	StateDir string
	// Terminals lists the open terminal tabs, for the shared-account check
	// of 12 T3. Nil takes the hub of the Server the Chat is enabled on.
	Terminals TerminalLister
	// Accounts resolves the effective OS identity behind an account on a
	// machine, the key of its owner claim (12 T3), over a connection
	// DialTarget checked. Nil refuses every thread creation: the real one
	// (internal/chatwire) runs id -u through the runner client on that
	// connection.
	Accounts AccountResolver
	// Prepare, when set, checks over the same checked connection that chat
	// work can run on the machine (for the pilot wiring: that papaya-runner
	// is there, or that this hub has a binary for the machine's platform),
	// after the account is resolved and before anything is claimed or
	// written. A refusal answers the creation with 503 and its reason.
	Prepare TargetPreparer
	// ProviderAccounts, when set, turns on the provider accounts the hub
	// holds (chat_accounts.go). Nil: every such route answers 404.
	ProviderAccounts *AccountOptions
	// Providers, when set, supplies discovered per-machine providers and models.
	Providers *providers.Discoverer
	// Usage holds the accounts' usage limits (internal/usage); nil: none.
	// UsagePoll reads the hub accounts again (forced: on demand, throttled
	// per account); nil when there is no poller.
	Usage     *usage.Store
	UsagePoll func(ctx context.Context, forced bool)
	// Push sends phone notifications (Web Push, chat_push.go) with the hub's
	// VAPID key. Nil: the push routes answer 404 and Notify refuses.
	Push *webpush.Pusher
	// Agents are the agent kinds a thread may be created with, each of which
	// the Manager has an adapter for. Empty: claude only.
	Agents []string
	// Targets opens the SSH connections of chat work, each checked against
	// its target's verified identity on the connection itself (DialTarget).
	// *sshx.Pool is one. Nil: no machine can be reached for chat work, so no
	// thread can be created.
	Targets TargetDialer
	// Threads, when set, is used instead of Manager for every thread
	// operation of the routes and the socket. Tests wrap the manager in it to
	// delay or end operations; nil adapts Manager.
	Threads ThreadService
	// LinkedTerminal turns on the terminal opened for a chat (POST
	// /api/sessions {thread}), which the pilot keeps off
	// (pilotLinkedTerminal). PAPAYA_CHAT_LINKED_TERMINAL=1: for testing
	// only, not for production until accepted.
	LinkedTerminal bool
	// DeleteThread, when set, overrides the pilot switch for deleting a
	// chat (pilotDeleteThread) either way: PAPAYA_CHAT_DELETE=1 or 0. Nil
	// keeps the switch.
	DeleteThread *bool
	// Attachments is the hub's attachments directory (chat_attach.go); the
	// thread manager must be given the same one. Nil: attachments are off.
	Attachments *attach.Dir
	// Media is the hub's directory of pictures and videos agents produced
	// (chat_media.go), named by agent.MediaID. It is on whether or not
	// attachments are. Nil: no media are kept or served.
	Media *attach.Dir
	// Embedder, when set, embeds the Conductor's memory's facts and
	// queries (the papaya-embed sidecar: internal/memory); without it the
	// memory searches by keyword and name.
	Embedder memory.Embedder
	// FetchFile reads a file of at most max bytes on thread t's machine, as
	// its account (runner.SSHClient.FetchFile), for share_file
	// (chat_peers_share.go). Nil: agents cannot share files.
	FetchFile func(ctx context.Context, t agent.Thread, path string, max int64) ([]byte, error)
	// AttachmentsOn turns attachments on while the pilot switch
	// (pilotAttachments) is off: PAPAYA_CHAT_ATTACHMENTS, and tests. The
	// owner's own choice on a single-person install until accepted.
	AttachmentsOn bool
	// NewSweepTicker makes the ticker on which unsent uploads are swept.
	// Nil uses the system clock.
	NewSweepTicker func(d time.Duration) Ticker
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
	// HomeDir returns the home folder of conn.User on conn's machine, as
	// the machine reports it: a thread created with no folder opens there.
	// The caller checks that it is absolute.
	HomeDir(ctx context.Context, conn *TargetConn) (string, error)
}

// TargetPreparer checks, over a connection DialTarget checked, that chat work
// can run on the connection's machine.
type TargetPreparer interface {
	// PrepareTarget returns nil when work of the agent kind can run there,
	// or why not, in words a person can act on. An empty kind asks only
	// about the machine (the runner), not about any agent.
	PrepareTarget(ctx context.Context, conn *TargetConn, agentKind string) error
}

// TargetProber is an optional read-only fast path for TargetPreparer. It checks
// whether the machine is already ready (without installing or writing anything)
// so resolveAccount can run it concurrently with EffectiveUser and HomeDir; if
// ready is false, resolveAccount calls PrepareTarget only after UID and home
// validation succeed.
type TargetProber interface {
	ProbeTarget(ctx context.Context, conn *TargetConn, agentKind string) (ready bool, err error)
}

// unresolvedAccounts is the AccountResolver of a hub built without a runner
// client: it can resolve nothing, so no thread is created on a guessed
// identity.
type unresolvedAccounts struct{}

func (unresolvedAccounts) EffectiveUser(_ context.Context, conn *TargetConn) (string, error) {
	return "", fmt.Errorf("cannot resolve the account on %s yet", conn.Host)
}

func (unresolvedAccounts) HomeDir(_ context.Context, conn *TargetConn) (string, error) {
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
	// shellPollEvery is how often a socket's sidebar polls when the store
	// does not offer change notifications. When the store implements
	// store.ChangeNotifier (SQLite), sidebars wake immediately after commits
	// and fall back to shellFallbackPollEvery.
	shellPollEvery         = 250 * time.Millisecond
	shellFallbackPollEvery = 5 * time.Second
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
	manualShellTick := o.NewTicker != nil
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
	if o.RetryAfter == nil {
		o.RetryAfter = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}
	if o.WatchEvery == 0 {
		o.WatchEvery = 30 * time.Second
	}
	if o.NewWatchTicker == nil {
		o.NewWatchTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.BriefAt == "" {
		o.BriefAt = "08:00"
	}
	if o.NewBriefTicker == nil {
		o.NewBriefTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.NewVerifyTicker == nil {
		o.NewVerifyTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.Accounts == nil {
		o.Accounts = unresolvedAccounts{}
	}
	if o.NewSweepTicker == nil {
		o.NewSweepTicker = func(d time.Duration) Ticker { return sysTicker{time.NewTicker(d)} }
	}
	if o.Threads == nil && o.Manager != nil {
		o.Threads = NewThreadService(o.Manager)
	}
	ctx, cancel := context.WithCancel(context.Background())
	c := &Chat{opts: o, ctx: ctx, cancel: cancel, linkedTerminal: pilotLinkedTerminal || o.LinkedTerminal,
		deleteThread: pilotDeleteThread, kick: make(chan struct{}, 1), manualShellTick: manualShellTick,
		sessionCap: maxSessionsPerLogin, latch: map[string]bool{}, startPending: map[string]bool{},
		recGen: map[string]uint64{}, runVerified: map[string]bool{}, open: map[*chatSocket]struct{}{},
		uploadSlots: make(chan struct{}, maxUploadsInFlight)}
	if o.DeleteThread != nil {
		c.deleteThread = *o.DeleteThread
	}
	c.ids.src = o.Identify
	c.ids.mem = map[string]setup.MachineID{}
	c.ids.fails = map[string]*failState{}
	c.ids.inflight = map[string]bool{}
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

// Close ends every chat socket and the verifier, and waits for them. The
// store and the thread manager belong to whoever built the Chat
// (internal/chatwire closes them after this).
func (c *Chat) Close() error {
	c.sockMu.Lock()
	c.closing = true
	c.sockMu.Unlock()
	c.cancel()
	c.sockets.Wait()
	c.bg.Wait()
	c.closeMemories()
	return nil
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

// threadRemoved tells every open socket's sidebar that a thread is gone. A
// deleted thread's events go with it, so the sidebar poll cannot find the
// change in the store; each poller sends the removal at its next tick, if
// it showed the thread.
// ThreadRemoved tells every open sidebar that thread id is gone: the thread
// manager's threads.Config.Deleted, for a deletion that completed after its
// request was answered.
func (c *Chat) ThreadRemoved(id string) { c.threadRemoved(id) }

// wakeShells nudges every open socket's sidebar poller to check immediately
// (after a policy change or deletion). Never blocks.
func (c *Chat) wakeShells() {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	for k := range c.open {
		k.wakeShell()
	}
}

func (c *Chat) threadRemoved(id string) {
	c.sockMu.Lock()
	defer c.sockMu.Unlock()
	for k := range c.open {
		k.removedMu.Lock()
		k.removed = append(k.removed, id)
		k.removedMu.Unlock()
		k.wakeShell()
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
// could not be recorded, so the policy version may not have moved), or once
// the chat has closed, it refuses: the read side is released and ok is
// false, and the manager writes nothing. While a machine chat may run on
// that was loaded from disk at start is not yet verified in this process
// (chat_restart.go) it refuses what carries an approver's authority and any
// work on a machine not trusted in this run, and lets a plain command on a
// verified machine through (commitAllowedLocked, hotfix 0.4.1).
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
		// The latch cannot change while the read side is held. The same
		// rule as every other commit (commitAllowedLocked): a machine not yet
		// verified holds the work on itself, not a new chat on another,
		// verified machine (Alex, 2026-12-11: one offline laptop refused every
		// new chat on every machine).
		if c.ctx.Err() != nil || !c.commitAllowedLocked(ctx) {
			return nil, false
		}
		return func() {}, true
	}
	if h := c.commitGateWait; h != nil {
		h()
	}
	c.gate.RLock()
	if c.ctx.Err() != nil || !c.commitAllowedLocked(ctx) {
		c.gate.RUnlock()
		return nil, false
	}
	return c.gate.RUnlock, true
}

// commitAllowedLocked is the commit gate's check of the paused states; the
// caller holds the read side.
//
//   - The fail-closed latch refuses every commit: the quarantine that set it
//     may not have moved the policy version, so a caller built before it
//     must lose its authority (reviews/chat-core-b7-974546e.md, finding 1).
//   - A machine chat may run on that is still pending its start-up
//     verification (hotfix 0.4.1) pauses approvals install-wide and refuses
//     work ON THAT MACHINE, as the reviewer's rule says; it no longer refuses
//     a plain command on a thread of another, verified machine. Refused: a
//     batch that carries a person session's authority, anywhere; any batch
//     of a thread whose machine is not trusted in this run (targetRecord,
//     the check DialTarget and the dispatch gate make) or not selected for
//     chat; and a batch the gate cannot describe. Every caller built since
//     the hub started saw the pause, so none of them could decide with an
//     approver's authority; the refusal names the machines and why.
func (c *Chat) commitAllowedLocked(ctx context.Context) bool {
	latched, pending := c.heldHosts()
	if len(latched) > 0 {
		return false
	}
	if len(pending) == 0 {
		return true
	}
	info, ok := threads.CommitInfoFrom(ctx)
	if !ok {
		return false
	}
	which := strings.Join(pending, ", ")
	// With any device approving (EnrolledApprovals off), a machine not yet
	// verified holds only the work on itself (below), not every approval.
	if info.Authority && c.opts.EnrolledApprovals {
		info.Refusal = fmt.Sprintf("approvals are paused until %s is verified: it has not answered since Papaya started; try again once it is online", which)
		return false
	}
	s := c.srv.Load()
	if s == nil {
		return false
	}
	t, err := c.opts.Store.GetThread(ctx, info.Thread)
	if err != nil {
		info.Refusal = fmt.Sprintf("paused while %s is not verified (it has not answered since Papaya started); try again", which)
		return false
	}
	rec, err := s.targetRecord(t.Machine)
	if err == nil && s.chatAllowedRecord(rec) {
		return true
	}
	name := cmp.Or(t.MachineName, t.Machine)
	info.Refusal = fmt.Sprintf("%s is not verified in this run of Papaya (waiting for %s to answer since it started), so no work goes to it; try again once it is online", name, which)
	return false
}

// DispatchGate is the dispatch fence of the thread manager this Chat runs
// (threads.Config.DispatchGate; 12 T7, the last cancellable point;
// reviews/chat-wire-a727517.md and chat-wire-e151221.md, finding 1). The
// manager's sender calls it for every runner write of a thread, immediately
// before the write's reservation, with the thread's machine (its verified
// identity key) and the authorisation stored with the row, and keeps what it
// returns until Conn.Write returned. A connection already attached never
// passes DialTarget again, so this is what stops queued work leaving through
// it once its machine is no longer trusted, or once the authority that
// decided it has ended.
//
// It takes the gate's read side and refuses (the read side released, ok
// false, with the reason the row is recorded with):
//
//   - the machine (threads.ReasonUntrusted): the fail-closed latch holds, a
//     machine chat may run on that was loaded at start is not yet verified
//     and the row carries a person's authority (or any authority that is not
//     AuthorityNone), the chat is closing, or this machine
//     does not resolve to a record that is verified in this run, not
//     quarantined (Changed) and not latched (targetRecord, the check
//     DialTarget makes);
//   - the row's authority (threads.WithdrawnReason; rowAuthority).
//
// A transition (a quarantine, a session ended, a device or member removed)
// takes the write side, so it is entirely before an admission, which then
// refuses, or entirely after the admitted write returned: it waits for at
// most one runner write handoff per sender, bounded by the runner client's
// write deadline. Lock order: the gate first, then the identity records'
// locks (targetRecord), the store's policy read and the manager's handoff
// lock; the manager's sender holds no lock while it waits here, and no
// transition calls the manager under the write side.
func (c *Chat) DispatchGate(ctx context.Context, d threads.DispatchInfo) (release func(), ok bool, reason string) {
	if c == nil {
		return nil, false, threads.ReasonUntrusted
	}
	s := c.srv.Load()
	if s == nil {
		return nil, false, threads.ReasonUntrusted
	}
	c.gate.RLock()
	latched, pending := c.heldHosts()
	if len(latched) > 0 || c.ctx.Err() != nil || (len(pending) > 0 && d.Authority != store.AuthorityNone && c.opts.EnrolledApprovals) {
		// The latch stops everything; a machine pending its start-up
		// verification stops what carries an approver's authority, and
		// work on itself (targetRecord, below), not plain work on another
		// verified machine (hotfix 0.4.1).
		c.gate.RUnlock()
		return nil, false, threads.ReasonUntrusted
	}
	rec, err := s.targetRecord(d.Machine)
	if err != nil {
		c.gate.RUnlock()
		return nil, false, threads.ReasonUntrusted
	}
	if !s.chatAllowedRecord(rec) {
		// The machine was taken off the machines chat may run on
		// (chat_machines.go): nothing more is sent and nothing launched.
		c.gate.RUnlock()
		return nil, false, ReasonMachineNotAllowed
	}
	if !c.rowAuthority(ctx, d) || !s.fedRowAllowed(ctx, d) {
		c.gate.RUnlock()
		return nil, false, threads.WithdrawnReason(d.Kind)
	}
	return c.gate.RUnlock, true, ""
}

// rowAuthority reports whether the authority row d was decided under still
// holds. The caller holds the gate's read side, so the policy version read
// here cannot move until the row's write returned.
//
// The pilot's rule is conservative: it never re-runs the authorisation, it
// only proves nothing changed. Every change to who may do what (a session
// ended, a device enrolled or removed, the team or the machines saved, a
// quarantine recorded, and the start of this process, which ended every
// person session of the previous one: StartPolicyEpoch) raises the policy
// version, so:
//
//   - an authority-bearing row (store.AuthorityPerson: an answer, a raised
//     mode, a message that may run with full access) is admitted only if the
//     policy version is still the one it was decided under and its session
//     deadline (NotAfter) has not passed by this hub's clock: a session that
//     ends by the clock alone moves no version;
//   - a row a caller decided without that authority (store.AuthorityNone
//     with a policy version: a message from a worker machine or a device
//     without a session) is admitted only if the version has not moved
//     either: the change may have removed its sender, and the gate cannot
//     tell which change it was, so it takes the stricter reading;
//   - a row the manager wrote on its own (store.AuthorityNone, no version:
//     the initialize line of a process) has no caller whose authority could
//     end, and keeps the machine checks only; the lines the manager writes
//     on a queued run's behalf (its turn, the permission change made for
//     it) carry the run's sender's authorisation (agent.Run Decider) and are
//     judged as that sender's;
//   - a row whose authority is not recorded (store.AuthorityUnknown: stored
//     before the store kept it) or is anything else is refused.
//
// A failed read of the policy version refuses: unknown is refused.
func (c *Chat) rowAuthority(ctx context.Context, d threads.DispatchInfo) bool {
	switch d.Authority {
	case store.AuthorityNone:
		if d.Policy == 0 {
			return true
		}
	case store.AuthorityPerson:
		if d.Policy == 0 || d.NotAfter == 0 || c.now().UnixMilli() > d.NotAfter {
			return false
		}
	default:
		return false
	}
	v, err := c.opts.Store.PolicyVersion(ctx)
	return err == nil && v == d.Policy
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
		if c.opts.Attachments != nil || c.opts.Media != nil {
			c.bg.Add(1)
			go c.runSweeper()
		}
		if c.opts.WatchEvery > 0 && c.opts.Manager != nil {
			c.bg.Add(1)
			go c.runWatcher(s)
		}
		if _, _, on := parseBriefAt(c.opts.BriefAt); on && c.opts.Manager != nil && c.opts.Store != nil {
			c.bg.Add(1)
			go c.runBrief(s)
		}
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
		// A machine chat may run on that did not answer is tried again
		// when its backoff runs out (identifyFailed), not only on a tick.
		var retry <-chan time.Time
		stop := func() {}
		if d, ok := s.nextRetry(); ok {
			retry, stop = c.opts.RetryAfter(d)
		}
		select {
		case <-c.ctx.Done():
			stop()
			return
		case <-t.C():
			stop()
			s.VerifyMachines(c.ctx)
		case <-c.kick:
			stop()
			s.VerifyMachines(c.ctx)
		case <-retry:
			s.retryPass(c.ctx)
		}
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
	// Members too: their own devices only (memberDevice).
	mux.HandleFunc("GET /api/chat/devices", s.listDevices)
	mux.HandleFunc("PUT /api/chat/devices/{nodeId}", s.chatBrowserOnly(s.enrolDevice))
	mux.HandleFunc("DELETE /api/chat/devices/{nodeId}", s.chatBrowserOnly(s.removeDevice))
	mux.HandleFunc("POST /api/chat/session", s.chatBrowserOnly(s.mintSession))
	// Phone notifications: any person on chat, for their own browsers.
	mux.HandleFunc("GET /api/chat/push", s.getPush)
	mux.HandleFunc("PUT /api/chat/push", s.chatBrowserOnly(s.putPush))
	mux.HandleFunc("DELETE /api/chat/push", s.chatBrowserOnly(s.deletePush))
	mux.HandleFunc("POST /api/chat/push/test", s.chatBrowserOnly(s.testPush))
	// The Conductor's activity feed: any person on chat, their own lines.
	mux.HandleFunc("GET /api/chat/conductor/activity", s.getConductorActivity)
	// The waiting-on-you queue (chat_waiting.go): the caller's own.
	mux.HandleFunc("GET /api/chat/waiting", s.getWaiting)
	mux.HandleFunc("GET /api/chat/home", s.getHome)
	// A human check Colibrí waits on: its picture, and the person's own
	// pointer passed to it (chat_humancheck.go).
	mux.HandleFunc("GET /api/chat/humancheck", s.getHumanChecks)
	mux.HandleFunc("GET /api/chat/humancheck/{id}/stream", s.chatBrowserOnly(s.streamHumanCheck))
	mux.HandleFunc("GET /api/chat/humancheck/{id}/screen", s.getHumanCheckScreen)
	mux.HandleFunc("POST /api/chat/humancheck/{id}/pointer", s.chatBrowserOnly(s.postHumanCheckPointer))
	mux.HandleFunc("GET /api/chat/home/done/{id}", s.getHomeDone)
	mux.HandleFunc("POST /api/chat/waiting/{id}/answer", s.chatBrowserOnly(s.answerWaiting))
	mux.HandleFunc("POST /api/chat/waiting/{id}/dismiss", s.chatBrowserOnly(s.dismissWaiting))
	mux.HandleFunc("DELETE /api/chat/session", s.chatBrowserOnly(s.endSession))
	mux.HandleFunc("GET /api/chat/machines", s.chatAdminOnly(s.getChatMachines))
	mux.HandleFunc("PUT /api/chat/machines", s.chatAdminOnly(s.chatBrowserOnly(s.putChatMachines)))
	mux.HandleFunc("POST /api/chat/machines/verify", s.adminOnly(s.browserOnly(s.verifyMachinesRoute)))
	mux.HandleFunc("GET /api/chat/accounts", s.chatAdminOnly(s.listAccounts))
	mux.HandleFunc("GET /api/chat/usage", s.chatAdminOnly(s.getUsage))
	mux.HandleFunc("POST /api/chat/usage/refresh", s.chatAdminOnly(s.chatBrowserOnly(s.refreshUsage)))
	mux.HandleFunc("POST /api/chat/providers/refresh", s.chatBrowserOnly(s.refreshProviders))
	mux.HandleFunc("POST /api/chat/accounts/signin", s.chatAdminOnly(s.chatBrowserOnly(s.startSignIn)))
	mux.HandleFunc("POST /api/chat/accounts/token", s.chatAdminOnly(s.chatBrowserOnly(s.addAccountToken)))
	// Members too: a call is to the caller's own Conductor only (startVoice).
	mux.HandleFunc("GET /api/chat/voice/devices", s.chatAdminOnly(s.listVoiceDevices))
	mux.HandleFunc("PUT /api/chat/voice/devices/{nodeId}", s.chatAdminOnly(s.chatBrowserOnly(s.setVoiceDevice)))
	mux.HandleFunc("POST /api/chat/voice/session", s.chatBrowserOnly(s.startVoice))
	mux.HandleFunc("DELETE /api/chat/voice/{callId}", s.chatBrowserOnly(s.endVoice))
	mux.HandleFunc("GET /api/chat/accounts/signin/{attempt}", s.chatAdminOnly(s.pollSignIn))
	mux.HandleFunc("DELETE /api/chat/accounts/signin/{attempt}", s.chatAdminOnly(s.chatBrowserOnly(s.cancelSignIn)))
	mux.HandleFunc("POST /api/chat/accounts/signin/{attempt}", s.chatAdminOnly(s.chatBrowserOnly(s.finishSignIn)))
	mux.HandleFunc("PUT /api/chat/accounts/{id}/machines/{machine}", s.chatAdminOnly(s.chatBrowserOnly(s.setAccountGrant(true))))
	mux.HandleFunc("DELETE /api/chat/accounts/{id}/machines/{machine}", s.chatAdminOnly(s.chatBrowserOnly(s.setAccountGrant(false))))
	mux.HandleFunc("PATCH /api/chat/accounts/{id}", s.chatAdminOnly(s.chatBrowserOnly(s.renameAccount)))
	mux.HandleFunc("DELETE /api/chat/accounts/{id}", s.chatAdminOnly(s.chatBrowserOnly(s.removeAccount)))
	mux.HandleFunc("POST /api/threads", s.browserOnly(s.createThread))
	mux.HandleFunc("GET /api/threads", s.listThreads)
	mux.HandleFunc("GET /api/chat/my-accounts", s.listMyAccounts)
	mux.HandleFunc("POST /api/chat/my-accounts", s.chatBrowserOnly(s.addMyAccount))
	mux.HandleFunc("DELETE /api/chat/my-accounts/{id}", s.chatBrowserOnly(s.removeMyAccount))
	mux.HandleFunc("GET /api/shares", s.listShares)
	mux.HandleFunc("POST /api/shares", s.browserOnly(s.createShare))
	mux.HandleFunc("DELETE /api/shares/{id}", s.browserOnly(s.deleteShare))
	mux.HandleFunc("GET /api/shared", s.listShared)
	mux.HandleFunc("GET /api/shared/{link}/{id}/items", s.sharedItemsProxy)
	mux.HandleFunc("POST /api/shared/{link}/{id}/messages", s.browserOnly(s.sharedMessageProxy))
	mux.HandleFunc("POST /api/shared/{link}/{id}/interrupt", s.browserOnly(s.sharedInterruptProxy))
	mux.HandleFunc("POST /api/shared/{link}/{id}/seat", s.browserOnly(s.sharedSeatConsent))
	mux.HandleFunc("POST /api/shared/{link}/{id}/away", s.browserOnly(s.sharedAwayProxy))
	mux.HandleFunc("GET /api/shared/{link}/{id}/away", s.sharedAwayState)
	mux.HandleFunc("POST /api/shared/{link}/{id}/away/{lease}/send", s.browserOnly(s.sharedAwaySend))
	mux.HandleFunc("GET /api/shared/{link}/{id}/media/{mid}", s.sharedMediaProxy)
	mux.HandleFunc("GET /api/projects", s.listProjects)
	mux.HandleFunc("POST /api/projects", s.browserOnly(s.createProject))
	mux.HandleFunc("PATCH /api/projects/{id}", s.browserOnly(s.patchProject))
	mux.HandleFunc("DELETE /api/projects/{id}", s.browserOnly(s.deleteProject))
	// Admin only until import runs the same machine-account checks as createThread (12 T3).
	mux.HandleFunc("GET /api/chat/sessions/scan", s.chatAdminOnly(s.scanNativeSessions))
	mux.HandleFunc("POST /api/chat/sessions/import", s.chatAdminOnly(s.browserOnly(s.importNativeSession)))
	mux.HandleFunc("DELETE /api/threads/{id}", s.browserOnly(s.deleteThread))
	mux.HandleFunc("GET /api/threads/{id}/history", s.threadHistory)
	mux.HandleFunc("GET /api/items/{id}", s.getItem)
	mux.HandleFunc("POST /api/threads/{id}/attachments", s.chatBrowserOnly(s.uploadAttachment))
	mux.HandleFunc("GET /api/attachments/{id}", s.getAttachment)
	mux.HandleFunc("GET /api/media/{id}", s.getMedia)
	mux.HandleFunc("GET /ws/chat", s.serveChatWS)
}

// agentKinds are the agent kinds a thread may be created with.
func (c *Chat) agentKinds() []string {
	if len(c.opts.Agents) == 0 {
		return []string{agent.KindClaude}
	}
	return c.opts.Agents
}

func (c *Chat) agentOffered(kind string) bool {
	return kind != "" && slices.Contains(c.agentKinds(), kind)
}
