package httpapi_test

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/martoast/papaya/internal/usage"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/threads/memstore"
	"github.com/martoast/papaya/internal/transcribe"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/internal/voice"
)

// Logins used by the chat tests. Two admins, two teammates.
const (
	root  = "root@example.com"
	ops   = "ops@example.com"
	alice = "alice@example.com"
	bob   = "bob@example.com"
)

// ident is one tailnet caller: a login on a node. The node id and name are
// what WhoIs reports; a test can leave either out.
type ident struct {
	login, node, name string
}

func (i ident) WhoIs(context.Context, string) (*apitype.WhoIsResponse, error) {
	n := &tailcfg.Node{StableID: tailcfg.StableNodeID(i.node)}
	if i.name != "" {
		n.Name = i.name + ".tail0000.ts.net."
	}
	return &apitype.WhoIsResponse{Node: n, UserProfile: &tailcfg.UserProfile{LoginName: i.login}}, nil
}

// Callers. The phones and tablets run no work; box, bobbox and desk are (or
// become) machines Papaya runs work on.
var (
	rootPhone  = ident{root, "nRootPhone", "rootphone"}
	alicePhone = ident{alice, "nAlicePhone", "alicephone"}
	bobPhone   = ident{bob, "nBobPhone", "bobphone"}
	rootDesk   = ident{root, "nDesk", "desk"}
	rootBox    = ident{root, "nBox", "box"}
)

// storeAll lists every thread in the store.
var storeAll = store.ThreadFilter{IncludeArchived: true, IncludeSettled: true}

// testClock is the one clock of a fixture: the chat and the manager read it.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// manualTicker ticks only when the test sends on it.
type manualTicker struct{ c chan time.Time }

func (m manualTicker) C() <-chan time.Time { return m.c }
func (m manualTicker) Stop()               {}

type chatFix struct {
	t *testing.T
	// beforeHandoff runs between a guarded MCP answer and its handoff
	// check (chat_view_test.go).
	beforeHandoff func()
	ident         *fakeIdentify
	terminals     *fakeTerminals
	accounts      *fakeAccounts
	targets       *fakeTargets
	hubDir        string
	stateDir      string
	mem           *memstore.Store
	db            *countingStore // mem, counting writes; what the chat and the manager use
	runners       *fakeRunners
	mgr           *threads.Manager
	chat          *httpapi.Chat
	settings      *setup.Store
	// settingsPath is the settings file; opts what the fixture was built
	// with; ids numbers new threads and items across restarts.
	settingsPath string
	opts         fixOpts
	ids          atomic.Int64
	clock        *testClock
	// tickers receives the tick channel of every sidebar poller started.
	tickers chan chan time.Time
	// capsTickers receives the tick channel of every socket's approval
	// re-check (the hello frame's approveHere).
	capsTickers chan chan time.Time
	// verifyTicks ticks the chat's periodic re-verification of the machines.
	verifyTicks chan time.Time
	// retryAsked receives every wait the verifier asks for before it
	// retries a machine that did not answer; retryFire fires such a wait.
	retryAsked chan time.Duration
	retryFire  chan time.Time
	// attachDir is the hub's attachments directory (opts.attachments);
	// sweepTicks ticks the sweeper.
	attachDir  *attach.Dir
	mediaDir   *attach.Dir
	sweepTicks chan time.Time

	mu      sync.Mutex
	servers map[ident]*httptest.Server
	// admins are the configured admin logins.
	admins map[string]bool
}

type fixOpts struct {
	script func(json.RawMessage) []json.RawMessage
	// fetch is the hub's FetchFile (share_file), when set.
	fetch       func(ctx context.Context, t agent.Thread, path string, max int64) ([]byte, error)
	queueFrames int
	queueBytes  int64
	// noResolver leaves the chat with its built-in account resolver, which
	// resolves nothing.
	noResolver bool
	// prepare is the chat's TargetPreparer (nil: none).
	prepare httpapi.TargetPreparer
	// providerAccounts turns on the hub's provider accounts (nil: off).
	providerAccounts *httpapi.AccountOptions
	extra            func(*httpapi.ChatOptions)
	// threads wraps the thread service the chat uses.
	threads func(httpapi.ThreadService) httpapi.ThreadService
	// writeTimeout bounds a protected frame's write (0: the default).
	writeTimeout time.Duration
	// onePerson runs the single-person pilot: one admin (root), no team.
	// By default the fixture lifts the pilot's rule, since most tests
	// exercise a team.
	onePerson bool
	// linkedTerminal turns on the terminal opened for a chat (off in this
	// release: ChatOptions.LinkedTerminal).
	linkedTerminal bool
	// anyDevice runs the default approval rule: any device of the person
	// may approve (ChatOptions.EnrolledApprovals off). The fixture keeps the
	// enrolled-device rule otherwise, which most of these tests exercise.
	anyDevice bool
	// The deletion switch: by default the fixture turns deletion on
	// (ChatOptions.DeleteThread), since most deletion tests exercise it.
	// deleteOff turns it off; deleteDefault passes no override, so the
	// pilot's own switch applies.
	deleteOff, deleteDefault bool
	// transcriber gives the fixture's servers voice transcription (nil:
	// none).
	transcriber *transcribe.Client
	// chatDefault leaves the fixture with no chat machine selection saved,
	// so the default applies (no machine of the three allowed). Otherwise
	// the fixture selects all three, as an operator does before using chat
	// on several machines.
	chatDefault bool
	// chatCeiling is the environment's PAPAYA_CHAT_MACHINES (nil: unset).
	chatCeiling []string
	// staticHosts are the servers' configured hosts (Options.StaticHosts),
	// which the host picker and the shell's machine list show.
	staticHosts []string
	// machines gives the manager the hub's state of its machines
	// (Chat.MachineState), as internal/chatwire does.
	machines bool
	// attachments gives the hub an attachments directory and the manager
	// the same directory to read images from (chat_attach_test.go).
	attachments bool
	// gate, when set, is the manager's dispatch gate; opened, when set, is
	// called each time the manager opens an attachment's stored bytes.
	// voice gives the chat a voice driver (chat_voice_test.go).
	voice voice.Driver
	// usage, when set, is the chat's usage store (ChatOptions.Usage); the
	// manager reports agents' windows to the chat (Config.OnUsage).
	usage  *usage.Store
	gate   func(context.Context, threads.DispatchInfo) (func(), bool, string)
	opened func(name string)
}

// fakeIdentify is the tailnet's answer for each host Papaya dials: a node
// id, "not a tailnet node" (notTailnet), or a failure. A host it does not
// know fails, as an offline or unknown machine does.
type fakeIdentify struct {
	mu         sync.Mutex
	nodes      map[string]string // host -> node id
	notTailnet map[string]bool
	fail       map[string]bool
	calls      map[string]int
	holds      map[string]*identifyHold
	hangs      map[string]*identifyHang
	// endpointCalls counts the checks of established connections.
	endpointCalls int
}

func (f *fakeIdentify) IdentifyHost(ctx context.Context, host string) (tsnode.HostIdentity, error) {
	f.mu.Lock()
	f.calls[host]++
	h := f.holds[host]
	delete(f.holds, host)
	hg := f.hangs[host]
	f.mu.Unlock()
	if hg != nil {
		// Offline: every identification waits until its deadline (or the
		// test ends the hang), as a dial of an unreachable host does.
		hg.once.Do(func() { close(hg.entered) })
		select {
		case <-ctx.Done():
			return tsnode.HostIdentity{}, fmt.Errorf("dial %s: %w", host, ctx.Err())
		case <-hg.release:
			return tsnode.HostIdentity{}, fmt.Errorf("dial %s: no route", host)
		}
	}
	if h != nil {
		// Held: the answer is what the host says once the test releases it.
		close(h.entered)
		<-h.release
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.answerLocked(host)
}

// identifyHold holds the next identification of one host.
type identifyHold struct {
	entered, release chan struct{}
	once             sync.Once
}

// hold makes the next identification of host wait, after it was asked,
// until the returned release is called (also at the end of the test).
// entered is closed when it is waiting.
func (f *fakeIdentify) hold(t *testing.T, host string) (entered <-chan struct{}, release func()) {
	h := &identifyHold{entered: make(chan struct{}), release: make(chan struct{})}
	f.mu.Lock()
	if f.holds == nil {
		f.holds = map[string]*identifyHold{}
	}
	f.holds[host] = h
	f.mu.Unlock()
	rel := func() { h.once.Do(func() { close(h.release) }) }
	t.Cleanup(rel)
	return h.entered, rel
}

// identifyHang makes every identification of one host hang.
type identifyHang struct {
	entered, release chan struct{}
	once, rel        sync.Once
}

// hang makes every identification of host wait until its context ends (an
// unreachable machine: each dial waits for its timeout), then fail. entered
// is closed when the first one is waiting; release ends the hang for good
// (also at the end of the test), every waiting and later identification
// then failing at once.
func (f *fakeIdentify) hang(t *testing.T, host string) (entered <-chan struct{}, release func()) {
	h := &identifyHang{entered: make(chan struct{}), release: make(chan struct{})}
	f.mu.Lock()
	if f.hangs == nil {
		f.hangs = map[string]*identifyHang{}
	}
	f.hangs[host] = h
	f.mu.Unlock()
	rel := func() { h.rel.Do(func() { close(h.release) }) }
	t.Cleanup(rel)
	return h.entered, rel
}

func (f *fakeIdentify) answerLocked(host string) (tsnode.HostIdentity, error) {
	switch {
	case f.fail[host]:
		return tsnode.HostIdentity{}, errors.New("fake: no answer")
	case f.notTailnet[host]:
		return tsnode.HostIdentity{Address: "192.168.1.9:22", HostKey: "SHA256:" + host}, nil
	}
	if id, ok := f.nodes[host]; ok {
		return tsnode.HostIdentity{Tailnet: true, NodeID: id}, nil
	}
	return tsnode.HostIdentity{}, errors.New("fake: unknown host")
}

func (f *fakeIdentify) set(host, id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nodes[host] = id
}

func (f *fakeIdentify) setFail(host string, v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[host] = v
}

func (f *fakeIdentify) callsFor(host string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[host]
}

// fakeTerminals is the list of open terminal tabs.
type fakeTerminals struct {
	mu   sync.Mutex
	tabs []httpapi.TerminalAccount
}

func (f *fakeTerminals) TerminalAccounts() []httpapi.TerminalAccount {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]httpapi.TerminalAccount(nil), f.tabs...)
}

func (f *fakeTerminals) add(owner, host, user string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tabs = append(f.tabs, httpapi.TerminalAccount{Owner: owner, Host: host, User: user})
}

// fakeAccounts resolves an account to its uid: by default the account's
// own name prefixed with "uid-", or what same maps it to.
type fakeAccounts struct {
	mu   sync.Mutex
	same map[string]string // "machine/user" -> uid
	// hold, when set, runs before each answer (outside the lock): a test
	// blocks a lookup with it.
	hold func()
	// home, when set, answers HomeDir; by default it is "/home/<user>".
	home      func(conn *httpapi.TargetConn) (string, error)
	homeAsked int // how many times HomeDir was asked
}

// HomeDir answers over the checked connection it is given.
func (a *fakeAccounts) HomeDir(_ context.Context, conn *httpapi.TargetConn) (string, error) {
	a.mu.Lock()
	a.homeAsked++
	fn := a.home
	a.mu.Unlock()
	if fn != nil {
		return fn(conn)
	}
	return "/home/" + conn.User, nil
}

// EffectiveUser answers over the checked connection it is given: the
// machine is the connection's verified target.
func (a *fakeAccounts) EffectiveUser(_ context.Context, conn *httpapi.TargetConn) (string, error) {
	a.mu.Lock()
	h := a.hold
	a.mu.Unlock()
	if h != nil {
		h()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if uid, ok := a.same[conn.Target+"/"+conn.User]; ok {
		return uid, nil
	}
	return "uid-" + conn.User, nil
}

// IdentifyEndpoint answers for an established connection: the fake dialer's
// connections reach the address "<host>:22", so the answer is what
// IdentifyHost says of that host now. A retarget (set) between a
// verification and a dial is what the connection then sees.
func (f *fakeIdentify) IdentifyEndpoint(_ context.Context, remoteAddr, _ string) (tsnode.HostIdentity, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return tsnode.HostIdentity{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endpointCalls++
	return f.answerLocked(host)
}

// fakeTargets is the chat's TargetDialer: a "connection" to a host reaches
// the address "<host>:22" and presents one fixed host key; the verifier is
// run on it exactly as the pool runs it, and a refusal is returned typed.
// sent counts the connections handed out (work could be sent on them).
type fakeTargets struct {
	key  ssh.PublicKey
	mu   sync.Mutex
	sent map[string]int // target key -> connections handed out
}

type fakeAddr string

func (a fakeAddr) Network() string { return "tcp" }
func (a fakeAddr) String() string  { return string(a) }

func (d *fakeTargets) AcquireVerified(ctx context.Context, host, user, id string, verify sshx.ConnVerifier) (*ssh.Client, func(), error) {
	remote := fakeAddr(net.JoinHostPort(host, "22"))
	if err := verify(ctx, remote, d.key); err != nil {
		return nil, nil, &sshx.EndpointRefusedError{Host: host, Remote: string(remote), Err: err}
	}
	d.mu.Lock()
	d.sent[id]++
	d.mu.Unlock()
	return nil, func() {}, nil
}

func (d *fakeTargets) sentTo(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.sent[id]
}

func newChatFix(t *testing.T, o fixOpts) *chatFix {
	t.Helper()
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	settings, err := setup.Open(settingsPath)
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{
			{Name: "box", FQDN: "box.tail0000.ts.net", User: "dev"},
			{Name: "bobbox", FQDN: "bobbox.tail0000.ts.net", User: "bob"},
			{Name: "spare", FQDN: "spare.tail0000.ts.net", User: "dev"},
		}
	}))
	admins := map[string]bool{root: true, ops: true}
	if o.onePerson {
		// The single-person pilot: one admin, no team.
		admins = map[string]bool{root: true}
	} else {
		require.NoError(t, settings.SetTeam([]setup.Member{
			{Login: alice, Machines: []string{"box", "spare"}},
			{Login: bob, Machines: []string{"bobbox"}},
		}, func(l string) bool { return l == root || l == ops }))
	}

	if !o.chatDefault {
		require.NoError(t, settings.SetChatMachines([]string{"box", "bobbox", "spare"}))
	}
	if o.script == nil {
		o.script = echoAgent()
	}
	// The hub's state directory; the chat keeps its own under it, as
	// internal/chatwire lays it out.
	hubDir := t.TempDir()
	f := &chatFix{
		t: t, mem: memstore.New(), runners: newFakeRunners(o.script), settings: settings, settingsPath: settingsPath, opts: o,
		// Every machine of the settings is a tailnet node, as dialled by its
		// full name; so is the desk, which a test makes a machine later.
		// Phones and tablets are not listed: they run no work.
		ident: &fakeIdentify{nodes: map[string]string{
			"box.tail0000.ts.net": "nBox", "bobbox.tail0000.ts.net": "nBobBox",
			"spare.tail0000.ts.net": "nSpare", "desk.tail0000.ts.net": "nDesk",
		}, notTailnet: map[string]bool{}, fail: map[string]bool{}, calls: map[string]int{}},
		terminals:   &fakeTerminals{},
		accounts:    &fakeAccounts{same: map[string]string{}},
		targets:     &fakeTargets{key: testHostKey(t), sent: map[string]int{}},
		hubDir:      hubDir,
		stateDir:    filepath.Join(hubDir, "chat"),
		clock:       &testClock{t: time.UnixMilli(1_800_000_000_000)},
		tickers:     make(chan chan time.Time, 64),
		capsTickers: make(chan chan time.Time, 64),
		verifyTicks: make(chan time.Time),
		retryAsked:  make(chan time.Duration, 64),
		retryFire:   make(chan time.Time),
		sweepTicks:  make(chan time.Time),
		servers:     map[ident]*httptest.Server{},
		admins:      admins,
	}
	// The store's commit-boundary clock is the fixture's clock.
	f.mem.SetNow(func() int64 { return f.clock.Now().UnixMilli() })
	f.db = &countingStore{Store: f.mem}
	f.start()
	t.Cleanup(func() {
		f.closeServers()
		f.chat.Close()
		f.mgr.Close()
	})
	return f
}

// start builds the thread manager and the Chat over the fixture's store,
// settings and state directory: what a hub process does when it starts.
func (f *chatFix) start() {
	o := f.opts
	var opener threads.Attachments
	if o.attachments {
		dir, err := attach.OpenDir(filepath.Join(f.stateDir, "attachments"))
		require.NoError(f.t, err)
		f.attachDir = dir
		opener = dirOpener{dir, o.opened}
	}
	if f.mediaDir == nil {
		dir, err := attach.OpenDirOf(filepath.Join(f.stateDir, "media"), agent.ValidMediaID)
		require.NoError(f.t, err)
		f.mediaDir = dir
	}
	cfg := threads.Config{
		OnUsage: func(t agent.Thread, ws []usage.Window) {
			if f.chat != nil {
				f.chat.OnUsage(t, ws)
			}
		},
		Attachments: opener, DispatchGate: o.gate,
		StoreMedia: func(ctx context.Context, threadID, owner string, b agent.Blob) error {
			return f.chat.StoreMedia(ctx, threadID, owner, agent.MediaFromTool, b)
		},
		Store: f.db, Adapters: map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}}, Runners: f.runners,
		Now:     func() int64 { return f.clock.Now().UnixMilli() },
		NewID:   func(p string) string { return fmt.Sprintf("%s-%04d", p, f.ids.Add(1)) },
		Backoff: func(int) time.Duration { return time.Millisecond },
		// The hub's visibility rule, as internal/chatwire gives it.
		Visible: func(c agent.Caller, t agent.Thread) bool { return f.chat.Visible(c, t) },
		// And its commit fence.
		CommitGate: func(ctx context.Context) (func(), bool) { return f.chat.CommitGate(ctx) },
		// And the release of a deleted thread's account claim.
		ReleaseThread: func(ctx context.Context, t agent.Thread) error { return f.chat.ReleaseThread(ctx, t) },
		Deleted:       func(id string) { f.chat.ThreadRemoved(id) },
	}
	if o.machines {
		cfg.Machine = func(key string) threads.MachineState { return f.chat.MachineState(key) }
	}
	f.mgr = threads.New(cfg)
	var svc httpapi.ThreadService = httpapi.NewThreadService(f.mgr)
	if o.threads != nil {
		svc = o.threads(svc)
	}
	var accounts httpapi.AccountResolver = f.accounts
	if o.noResolver {
		accounts = nil
	}
	chatOpts := httpapi.ChatOptions{
		Store: f.db, Manager: f.mgr, Threads: svc, Now: f.clock.Now, Identify: f.ident, Accounts: accounts,
		Targets: f.targets, Terminals: f.terminals, StateDir: f.stateDir, SocketWriteTimeout: o.writeTimeout, Prepare: o.prepare,
		LinkedTerminal:    o.linkedTerminal,
		EnrolledApprovals: !o.anyDevice,
		DeleteThread:      deleteSwitch(o),
		ProviderAccounts:  o.providerAccounts,
		Voice:             o.voice,
		Usage:             o.usage,
		NewVerifyTicker:   func(time.Duration) httpapi.Ticker { return manualTicker{f.verifyTicks} },
		RetryAfter: func(d time.Duration) (<-chan time.Time, func()) {
			select {
			case f.retryAsked <- d:
			default: // a test that does not read them
			}
			return f.retryFire, func() {}
		},
		NewTicker: func(time.Duration) httpapi.Ticker {
			c := make(chan time.Time)
			select {
			case f.tickers <- c:
			default: // a test that starts many pollers ticks none of them
			}
			return manualTicker{c}
		},
		NewCapsTicker: func(time.Duration) httpapi.Ticker {
			c := make(chan time.Time)
			select {
			case f.capsTickers <- c:
			default:
			}
			return manualTicker{c}
		},
		SocketQueueFrames: o.queueFrames, SocketQueueBytes: o.queueBytes,
		ChatMachines:   o.chatCeiling,
		Attachments:    f.attachDir,
		Media:          f.mediaDir,
		FetchFile:      o.fetch,
		AttachmentsOn:  o.attachments,
		NewSweepTicker: func(time.Duration) httpapi.Ticker { return manualTicker{f.sweepTicks} },
		// The morning brief runs only when a test calls BriefPass.
		NewBriefTicker: func(time.Duration) httpapi.Ticker { return manualTicker{make(chan time.Time)} },
	}
	if o.extra != nil {
		o.extra(&chatOpts)
	}
	f.chat = httpapi.NewChat(chatOpts)
}

// deleteSwitch is the fixture's override of the deletion switch.
func deleteSwitch(o fixOpts) *bool {
	if o.deleteDefault {
		return nil
	}
	on := !o.deleteOff
	return &on
}

// restart stops this hub (its servers, its Chat and its manager) and starts
// a new one over the same settings file, store and state directory, as a
// process restart does: the settings are read again from disk, and nothing
// kept in memory (sessions, the latch, what was verified) survives. The new
// Chat starts its verifier with the first server a test asks for.
func (f *chatFix) restart() {
	f.t.Helper()
	f.closeServers()
	f.mu.Lock()
	f.servers = map[ident]*httptest.Server{}
	f.mu.Unlock()
	require.NoError(f.t, f.chat.Close())
	f.mgr.Close()
	settings, err := setup.Open(f.settingsPath)
	require.NoError(f.t, err)
	f.settings = settings
	f.start()
}

func (f *chatFix) closeServers() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.servers {
		s.Close()
	}
}

// server is the HTTP server that sees every request as coming from id. All
// of a fixture's servers share one Chat, one store and one settings file.
func (f *chatFix) server(id ident) *httptest.Server {
	f.mu.Lock()
	defer f.mu.Unlock()
	if s, ok := f.servers[id]; ok {
		return s
	}
	auth := tsnode.NewAuth(id, f.admins, nil)
	auth.SetMembers(f.settings.MemberOf)
	api := httpapi.NewWithTranscriber(nil, auth, nil, nil, f.opts.transcriber, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev", StaticHosts: f.opts.staticHosts})
	api.EnableSetup(httpapi.SetupDeps{Store: f.settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	api.EnableChat(f.chat)
	s := httptest.NewServer(api.Handler())
	f.servers[id] = s
	return s
}

func (f *chatFix) operatorServer() *httptest.Server {
	api := httpapi.NewWithTranscriber(nil, nil, nil, nil, f.opts.transcriber, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev", StaticHosts: f.opts.staticHosts})
	api.EnableSetup(httpapi.SetupDeps{Store: f.settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	api.EnableChat(f.chat)
	s := httptest.NewServer(api.OperatorHandler())
	f.t.Cleanup(s.Close)
	return s
}

// call makes one request as id. A request that changes something carries
// the page's Origin, as a browser would; cookie is a session token or "".
func (f *chatFix) call(id ident, method, path string, body any, cookie string) (int, []byte, *http.Response) {
	f.t.Helper()
	return f.callOrigin(id, method, path, body, cookie, true)
}

func (f *chatFix) callOrigin(id ident, method, path string, body any, cookie string, origin bool) (int, []byte, *http.Response) {
	f.t.Helper()
	srv := f.server(id)
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(f.t, err)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	require.NoError(f.t, err)
	if origin {
		req.Header.Set("Origin", srv.URL)
	}
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "papaya_chat_session", Value: cookie})
	}
	resp, err := srv.Client().Do(req)
	require.NoError(f.t, err)
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	require.NoError(f.t, err)
	return resp.StatusCode, out, resp
}

// mint makes a person session for id and returns its token.
func (f *chatFix) mint(id ident) string {
	f.t.Helper()
	code, body, resp := f.call(id, "POST", "/api/chat/session", nil, "")
	require.Equalf(f.t, http.StatusOK, code, "mint for %v: %s", id, body)
	for _, c := range resp.Cookies() {
		if c.Name == "papaya_chat_session" {
			return c.Value
		}
	}
	f.t.Fatal("no session cookie")
	return ""
}

// enrol enrols node as a device, authorised by by with session cookie.
func (f *chatFix) enrol(by ident, cookie, node string) {
	f.t.Helper()
	code, body, _ := f.call(by, "PUT", "/api/chat/devices/"+node, map[string]string{"label": node}, cookie)
	require.Equalf(f.t, http.StatusOK, code, "enrol %s: %s", node, body)
}

// enrolmentCode issues an enrolment code for login, as the operator command
// on the hub host does.
func (f *chatFix) enrolmentCode(login string) string {
	f.t.Helper()
	code, err := setup.IssueProof(f.settings.ProofPath(), login, setup.ProofTTL, f.clock.Now())
	require.NoError(f.t, err)
	return code
}

// enrolWithCode enrols id's own node with an enrolment code and returns the
// status.
func (f *chatFix) enrolWithCode(id ident, code string) (int, string) {
	f.t.Helper()
	status, body, _ := f.call(id, "PUT", "/api/chat/devices/"+id.node, map[string]string{"label": id.name, "proof": code}, "")
	return status, string(body)
}

// bootstrap enrols rootPhone as the first device, with an enrolment code,
// and returns a session on it.
func (f *chatFix) bootstrap() string {
	f.t.Helper()
	code, body := f.enrolWithCode(rootPhone, f.enrolmentCode(root))
	require.Equalf(f.t, http.StatusOK, code, "bootstrap: %s", body)
	return f.mint(rootPhone)
}

// createThread makes a thread through the API as id.
func (f *chatFix) createThread(id ident, cookie string, spec map[string]string) agent.Thread {
	f.t.Helper()
	if spec["agent"] == "" {
		spec["agent"] = agent.KindClaude
	}
	if spec["cwd"] == "" {
		spec["cwd"] = "/work/project"
	}
	code, body, _ := f.call(id, "POST", "/api/threads", spec, cookie)
	require.Equalf(f.t, http.StatusCreated, code, "create thread: %s", body)
	var th agent.Thread
	require.NoError(f.t, json.Unmarshal(body, &th))
	return th
}

// outboxKinds lists the kinds of a thread's outbox rows.
func (f *chatFix) outboxKinds(threadID string) []string {
	f.t.Helper()
	rows, err := f.mem.ListOutbox(context.Background(), threadID)
	require.NoError(f.t, err)
	var out []string
	for _, r := range rows {
		out = append(out, r.Kind)
	}
	return out
}

func countOf(xs []string, x string) int {
	n := 0
	for _, v := range xs {
		if v == x {
			n++
		}
	}
	return n
}

func (f *chatFix) policy() int64 {
	f.t.Helper()
	v, err := f.mem.PolicyVersion(context.Background())
	require.NoError(f.t, err)
	return v
}

// putThread stores a thread directly, for tests that need many.
func (f *chatFix) putThread(t agent.Thread) {
	f.t.Helper()
	require.NoError(f.t, f.mem.CreateThread(context.Background(), t))
}

// ---- a socket client ----

type wsc struct {
	t    *testing.T
	conn *websocket.Conn
	n    int
	// hello is the first frame the socket received.
	hello httpapi.HelloFrame
}

type dialOpts struct {
	cookie string
	noOrig bool
	rcvBuf int
}

func (f *chatFix) dial(id ident, o dialOpts) *wsc {
	f.t.Helper()
	c, resp, err := f.dialRaw(id, o)
	require.NoErrorf(f.t, err, "dial: %v", resp)
	c.hello = c.nextHello()
	return c
}

func (f *chatFix) dialRaw(id ident, o dialOpts) (*wsc, *http.Response, error) {
	srv := f.server(id)
	h := http.Header{}
	if !o.noOrig {
		h.Set("Origin", srv.URL)
	}
	if o.cookie != "" {
		h.Set("Cookie", "papaya_chat_session="+o.cookie)
	}
	d := *websocket.DefaultDialer
	if o.rcvBuf > 0 {
		d.NetDial = func(network, addr string) (net.Conn, error) {
			nd := net.Dialer{Control: func(_, _ string, rc syscall.RawConn) error {
				var serr error
				err := rc.Control(func(fd uintptr) {
					serr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, o.rcvBuf)
				})
				if err != nil {
					return err
				}
				return serr
			}}
			return nd.Dial(network, addr)
		}
	}
	conn, resp, err := d.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/ws/chat", h)
	if err != nil {
		return nil, resp, err
	}
	f.t.Cleanup(func() { conn.Close() })
	return &wsc{t: f.t, conn: conn}, resp, nil
}

func (w *wsc) send(v any) {
	w.t.Helper()
	raw, ok := v.(string)
	if !ok {
		b, err := json.Marshal(v)
		require.NoError(w.t, err)
		raw = string(b)
	}
	require.NoError(w.t, w.conn.WriteMessage(websocket.TextMessage, []byte(raw)))
}

// frame is one decoded frame, kept raw too.
type frame struct {
	Type     string          `json:"type"`
	ClientID string          `json:"clientId"`
	OK       bool            `json:"ok"`
	Code     string          `json:"code"`
	Error    string          `json:"error"`
	ThreadID string          `json:"threadId"`
	Seq      int64           `json:"seq"`
	Event    json.RawMessage `json:"event"`
	Thread   json.RawMessage `json:"thread"`
	Threads  []agent.Thread  `json:"threads"`
	raw      []byte
}

// next reads the next frame, failing after ten seconds.
func (w *wsc) next() frame {
	w.t.Helper()
	w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := w.conn.ReadMessage()
	require.NoError(w.t, err)
	var fr frame
	require.NoErrorf(w.t, json.Unmarshal(data, &fr), "%s", data)
	fr.raw = data
	return fr
}

// nextHello reads the next frame and requires it to be a hello frame.
func (w *wsc) nextHello() httpapi.HelloFrame {
	w.t.Helper()
	fr := w.next()
	require.Equalf(w.t, "hello", fr.Type, "expected a hello frame: %s", fr.raw)
	var h httpapi.HelloFrame
	dec := json.NewDecoder(bytes.NewReader(fr.raw))
	dec.DisallowUnknownFields()
	require.NoError(w.t, dec.Decode(&h))
	return h
}

// until reads frames until one matches, and returns it.
func (w *wsc) until(match func(frame) bool) frame {
	w.t.Helper()
	for {
		fr := w.next()
		if match(fr) {
			return fr
		}
	}
}

func (w *wsc) ack(clientID string) frame {
	w.t.Helper()
	return w.until(func(fr frame) bool { return fr.Type == agent.FrameAck && fr.ClientID == clientID })
}

// do sends a command with a fresh clientId and returns its ack.
func (w *wsc) do(cmd map[string]any) frame {
	w.t.Helper()
	w.n++
	id := fmt.Sprintf("c%d-%d", time.Now().UnixNano(), w.n)
	cmd["clientId"] = id
	w.send(cmd)
	return w.ack(id)
}

// pendingRequest sends a message on th and waits for the approval the agent
// asks for, on a subscription of w.
func (w *wsc) pendingRequest(threadID string) agent.Request {
	w.t.Helper()
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": threadID})
	w.n++
	id := fmt.Sprintf("c%d-%d", time.Now().UnixNano(), w.n)
	w.send(map[string]any{"type": agent.CmdMessageSend, "threadId": threadID, "text": "go", "clientId": id})
	// The request's event may arrive before or after the send's ack: both
	// are read from the same stream, so neither is skipped.
	acked := false
	var found *agent.Request
	for !acked || found == nil {
		fr := w.next()
		switch {
		case fr.Type == agent.FrameAck && fr.ClientID == id:
			require.Truef(w.t, fr.OK, "send: %s", fr.raw)
			acked = true
		case fr.Type == agent.FrameThreadEvent && fr.ThreadID == threadID && found == nil:
			var ev struct {
				Kind    string          `json:"kind"`
				Payload json.RawMessage `json:"payload"`
			}
			require.NoError(w.t, json.Unmarshal(fr.Event, &ev))
			if ev.Kind != agent.EventRequest {
				continue
			}
			var req agent.Request
			require.NoError(w.t, json.Unmarshal(ev.Payload, &req))
			if req.Status == agent.ReqPending {
				found = &req
			}
		}
	}
	w.send(map[string]any{"type": agent.CmdThreadUnsubscribe, "threadId": threadID})
	return *found
}

// testHostKey is a fresh SSH host key, the one the fake connections present.
func testHostKey(t *testing.T) ssh.PublicKey {
	t.Helper()
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	key, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	return key
}

// countingStore is the fixture's store, counting every call that writes, so
// a test can show that something wrote nothing.
type countingStore struct {
	store.Store
	writes atomic.Int64

	// Hooks a test sets to hold or fail calls; nil passes through.
	mu            sync.Mutex
	beforeCommit  func(threadID string, b store.Batch)
	beforeReceipt func(principal, clientID string)
	bumpErr       error
	receiptErr    error
	listErr       error // the next ListThreads fails with it, once
}

// failNextList makes the next ListThreads fail with err.
func (c *countingStore) failNextList(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listErr = err
}

// failReceipts makes every GetReceipt fail with err (nil: they pass).
func (c *countingStore) failReceipts(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.receiptErr = err
}

func (c *countingStore) ListThreads(ctx context.Context, f store.ThreadFilter) ([]agent.Thread, error) {
	c.mu.Lock()
	err := c.listErr
	c.listErr = nil
	c.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return c.Store.ListThreads(ctx, f)
}

func (c *countingStore) setHooks(commit func(string, store.Batch), receipt func(string, string), bumpErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.beforeCommit, c.beforeReceipt, c.bumpErr = commit, receipt, bumpErr
}

func (c *countingStore) GetReceipt(ctx context.Context, principal, clientID string) (store.Receipt, bool, error) {
	c.mu.Lock()
	h, err := c.beforeReceipt, c.receiptErr
	c.mu.Unlock()
	if h != nil {
		h(principal, clientID)
	}
	if err != nil {
		return store.Receipt{}, false, err
	}
	return c.Store.GetReceipt(ctx, principal, clientID)
}

func (c *countingStore) count() { c.writes.Add(1) }

func (c *countingStore) CreateThread(ctx context.Context, t agent.Thread) error {
	c.count()
	return c.Store.CreateThread(ctx, t)
}

func (c *countingStore) DeleteThread(ctx context.Context, id string) error {
	c.count()
	return c.Store.DeleteThread(ctx, id)
}

func (c *countingStore) DeleteThreadAudited(ctx context.Context, id string, e store.AuditEntry) error {
	c.count()
	return c.Store.DeleteThreadAudited(ctx, id, e)
}

func (c *countingStore) MarkRead(ctx context.Context, threadID, user string, seq int64) error {
	c.count()
	return c.Store.MarkRead(ctx, threadID, user, seq)
}

func (c *countingStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	c.count()
	c.mu.Lock()
	h := c.beforeCommit
	c.mu.Unlock()
	if h != nil {
		h(threadID, b)
	}
	return c.Store.CommitBatch(ctx, threadID, b)
}

func (c *countingStore) AppendEvent(ctx context.Context, ev agent.Event) (agent.Event, error) {
	c.count()
	return c.Store.AppendEvent(ctx, ev)
}

func (c *countingStore) PruneEventsBefore(ctx context.Context, cutoffMs int64) (int64, error) {
	c.count()
	return c.Store.PruneEventsBefore(ctx, cutoffMs)
}

func (c *countingStore) PutReceipt(ctx context.Context, r store.Receipt) (store.Receipt, bool, error) {
	c.count()
	return c.Store.PutReceipt(ctx, r)
}

func (c *countingStore) PruneReceiptsBefore(ctx context.Context, cutoffMs int64) (int64, error) {
	c.count()
	return c.Store.PruneReceiptsBefore(ctx, cutoffMs)
}

func (c *countingStore) AppendAudit(ctx context.Context, e store.AuditEntry) error {
	c.count()
	return c.Store.AppendAudit(ctx, e)
}

func (c *countingStore) BumpPolicyVersion(ctx context.Context) (int64, error) {
	c.count()
	c.mu.Lock()
	err := c.bumpErr
	c.mu.Unlock()
	if err != nil {
		return 0, err
	}
	return c.Store.BumpPolicyVersion(ctx)
}

func (c *countingStore) ClaimMachineAccount(ctx context.Context, machine, sshUser, owner string) (string, bool, error) {
	c.count()
	return c.Store.ClaimMachineAccount(ctx, machine, sshUser, owner)
}

func (c *countingStore) CreateAttachment(ctx context.Context, a agent.Attachment) error {
	c.count()
	return c.Store.CreateAttachment(ctx, a)
}

func (c *countingStore) MarkAttachmentSent(ctx context.Context, id, remotePath string) error {
	c.count()
	return c.Store.MarkAttachmentSent(ctx, id, remotePath)
}

func (c *countingStore) CreateAgentMessage(ctx context.Context, m agent.AgentMessage) (agent.AgentMessage, bool, error) {
	c.count()
	return c.Store.CreateAgentMessage(ctx, m)
}

func (c *countingStore) UpdateAgentMessage(ctx context.Context, m agent.AgentMessage) error {
	c.count()
	return c.Store.UpdateAgentMessage(ctx, m)
}

// dirOpener is the manager's threads.Attachments over the hub's directory,
// as internal/chatwire builds it.
type dirOpener struct {
	d      *attach.Dir
	opened func(name string)
}

func (o dirOpener) Open(name string) (io.ReadCloser, error) {
	if o.opened != nil {
		o.opened(name)
	}
	return o.d.Open(name)
}
