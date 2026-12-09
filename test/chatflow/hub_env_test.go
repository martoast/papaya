//go:build linux

package chatflow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/chatwire"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/test/harness"
)

// The hub tests drive the hub's real HTTP routes and chat socket, built by
// the wiring cmd/papaya uses (internal/chatwire), over httptest. The machine
// is test/harness's SSH server with real exec, reached through a real
// sshx.Pool; papaya-runner is the real one, installed by the hub itself from
// a runner-binaries directory; the fake agent stands in for claude. The
// tailnet is the one thing simulated: who a request comes from (WhoIs, by
// the loopback address the test client binds) and what the tailnet answers
// for the machine and for the endpoint a connection reached.

// robinLogin is the one person of the single-person pilot.
const robinLogin = "robin@example.com"

// device is one tailnet node a request can come from.
type device struct {
	name, ip, node string
}

var (
	// phone is Robin's person device.
	phone = device{"phone", "127.0.0.2", "nPhone"}
	// atWorkstation is a request from the machine the agents run on: a
	// worker, whatever it is signed in as.
	atWorkstation = device{"workstation", "127.0.0.3", "nWorkstation"}
)

// workstationNode is the machine's stable node id.
const workstationNode = "nWorkstation"

// tailnet is the simulated tailnet: WhoIs by source address, and the
// identity of the machine as the hub dials it (IdentifyHost) and as a
// connection reaches it (IdentifyEndpoint).
type tailnet struct {
	mu      sync.Mutex
	devices map[string]device // by ip
	// endpointNode is the node the endpoint check names for a connection
	// that presents the machine's host key; hostNode the node the
	// verifier's identification names for the host.
	endpointNode, hostNode string
	hostKey                string // SHA-256 fingerprint of the SSH server's key
	endpointChecks         int
	hold                   chan struct{} // when set, IdentifyHost waits for it
	held                   chan struct{} // closed when an identification is waiting on hold
}

func (n *tailnet) WhoIs(_ context.Context, remoteAddr string) (*apitype.WhoIsResponse, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return nil, err
	}
	n.mu.Lock()
	d, ok := n.devices[host]
	n.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("tailnet: no node at %s", host)
	}
	return &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: tailcfg.StableNodeID(d.node), Name: d.name + ".tail0000.ts.net."},
		UserProfile: &tailcfg.UserProfile{LoginName: robinLogin},
	}, nil
}

func (n *tailnet) IdentifyHost(ctx context.Context, host string) (tsnode.HostIdentity, error) {
	n.mu.Lock()
	hold, held := n.hold, n.held
	n.mu.Unlock()
	if hold != nil {
		select {
		case <-held:
		default:
			close(held)
		}
		select {
		case <-hold:
		case <-ctx.Done():
			return tsnode.HostIdentity{}, ctx.Err()
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if host != machine {
		return tsnode.HostIdentity{}, fmt.Errorf("tailnet: unknown host %q", host)
	}
	return tsnode.HostIdentity{Tailnet: true, NodeID: n.hostNode}, nil
}

func (n *tailnet) IdentifyEndpoint(_ context.Context, remoteAddr, hostKey string) (tsnode.HostIdentity, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.endpointChecks++
	if hostKey != n.hostKey {
		return tsnode.HostIdentity{}, fmt.Errorf("tailnet: no node presents %s at %s", hostKey, remoteAddr)
	}
	return tsnode.HostIdentity{Tailnet: true, NodeID: n.endpointNode}, nil
}

// holdIdentify makes every identification of the machine wait until the
// returned release is called (also at the end of the test).
func (n *tailnet) holdIdentify(t *testing.T) (held <-chan struct{}, release func()) {
	n.mu.Lock()
	n.hold, n.held = make(chan struct{}), make(chan struct{})
	hold, h := n.hold, n.held
	n.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			n.mu.Lock()
			n.hold = nil
			n.mu.Unlock()
			close(hold)
		})
	}
	t.Cleanup(release)
	return h, release
}

func (n *tailnet) setEndpointNode(node string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.endpointNode = node
}

// setHostNode sets the node the verifier's identification names for the
// machine.
func (n *tailnet) setHostNode(node string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.hostNode = node
}

func (n *tailnet) checks() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.endpointChecks
}

// hubEnv is one hub process (and its restarts) over one state directory, one
// machine and one simulated tailnet.
type hubEnv struct {
	t   *testing.T
	ctx context.Context

	dir       string // private temp root
	hubState  string // the hub's state directory
	runnerDir string // papaya-runner's state directory on the machine
	project   string // the project folder on the machine
	binDir    string // the hub's runner-binaries directory
	remoteBin string // where the hub installs papaya-runner on the machine

	ssh      *harness.SSHServer
	dialer   *harness.CountingDialer
	pool     *sshx.Pool
	net      *tailnet
	settings *setup.Store
	adapter  *fakeAdapter
	ids      *idGen

	chat *chatwire.Chat
	http *httptest.Server
	term *hub.Hub
	// beforeDispatch, when set, runs on the manager's sender just before it
	// asks the dispatch gate about a runner write (chatwire.Options).
	beforeDispatch atomic.Pointer[func(machine string)]
	// skew is added to the system clock to give the hub's clock (chatwire
	// Options.Now): a test moves it forward to expire a session by the clock
	// alone.
	skew atomic.Int64 // nanoseconds
	// idleClose is chatwire Options.IdleCloseAfter (0: its default).
	idleClose time.Duration

	mu      sync.Mutex
	threads []string
	socks   []*wsock
	clients []*http.Transport
}

type hubOpt func(*hubEnv)

// withBinDir gives the hub another runner-binaries directory.
func withBinDir(dir string) hubOpt { return func(h *hubEnv) { h.binDir = dir } }

// withHubIdleClose closes idle agents after d.
func withHubIdleClose(d time.Duration) hubOpt { return func(h *hubEnv) { h.idleClose = d } }

func newHubEnv(t *testing.T, opts ...hubOpt) *hubEnv {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir, err := os.MkdirTemp("/tmp", "hf-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, 0o700))
	var tag [3]byte
	_, _ = rand.Read(tag[:])
	h := &hubEnv{
		t: t, ctx: ctx, dir: dir,
		hubState:  filepath.Join(dir, "hub"),
		runnerDir: filepath.Join(dir, "state"),
		project:   filepath.Join(dir, "work"),
		binDir:    filepath.Join(dir, "runners"),
		remoteBin: filepath.Join(dir, "bin", "papaya-runner"),
		adapter:   &fakeAdapter{bin: bins.fake},
		ids:       &idGen{tag: hex.EncodeToString(tag[:])},
	}
	for _, d := range []string{h.hubState, h.runnerDir, h.project, h.binDir} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}
	// The release image's layout: papaya-runner-<os>-<arch>.
	require.NoError(t, os.WriteFile(filepath.Join(h.binDir, "papaya-runner-linux-"+runtime.GOARCH), bins.runnerBytes, 0o700))
	for _, o := range opts {
		o(h)
	}

	h.ssh = harness.NewSSHServer(t, harness.AuthNone)
	h.ssh.EnableRealExec()
	h.dialer = harness.NewCountingDialer(map[string]string{machine: h.ssh.Addr})
	h.pool = sshx.NewPool(h.dialer, sshx.Config{UseTailscaleSSH: true, KnownHostsPath: h.ssh.KnownHostsFile(t, machine)})
	t.Cleanup(h.pool.CloseAll)
	h.net = &tailnet{
		devices:      map[string]device{phone.ip: phone, atWorkstation.ip: atWorkstation},
		endpointNode: workstationNode, hostNode: workstationNode,
		hostKey: ssh.FingerprintSHA256(h.ssh.Signer.PublicKey()),
	}

	h.settings, err = setup.Open(filepath.Join(h.hubState, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, h.settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{{Name: machine, User: "dev"}}
	}))

	// Registered first, so it runs last: no runner or agent outlives the
	// test, whatever failed.
	t.Cleanup(h.killEverything)
	h.start()
	t.Cleanup(func() {
		if t.Failed() {
			h.dump()
		}
		h.stop()
		h.mu.Lock()
		for _, tr := range h.clients {
			tr.CloseIdleConnections()
		}
		h.mu.Unlock()
	})
	return h
}

// start is a hub process starting: the routes built as cmd/papaya builds
// them, then chat wired by chatwire over the state directory as it is.
func (h *hubEnv) start() {
	h.t.Helper()
	settings, err := setup.Open(filepath.Join(h.hubState, "settings.json"))
	require.NoError(h.t, err)
	h.settings = settings
	auth := tsnode.NewAuth(h.net, map[string]bool{robinLogin: true}, nil)
	auth.SetMembers(settings.MemberOf)
	h.term = hub.New(h.pool, hub.Options{MaxSessions: 8})
	api := httpapi.New(h.term, auth, nil, fstest.MapFS{"index.html": {Data: []byte("<!doctype html>")}},
		httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev", MaxSessions: 8})
	api.EnableSetup(httpapi.SetupDeps{Store: settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	h.chat, err = chatwire.Open(chatwire.Options{
		StateDir:     h.hubState,
		RunnerBinDir: h.binDir,
		Targets:      h.pool,
		// The seams: the simulated tailnet, the fake agent, where
		// papaya-runner lives on the test machine, a short fixed backoff and
		// ids that never repeat across restarts.
		Identify:       h.net,
		Adapter:        h.adapter,
		RemoteBinPath:  h.remoteBin,
		RemoteStateDir: h.runnerDir,
		Backoff:        func(int) time.Duration { return 50 * time.Millisecond },
		NewID:          h.ids.next,
		IdleCloseAfter: h.idleClose,
		AttachmentsOn:  true,
		// These tests exercise the enrolled-device rule (mint, revoke).
		EnrolledApprovals: true,
		Now:               func() time.Time { return time.Now().Add(time.Duration(h.skew.Load())) },
		// The readiness probe at creation looks for the agent the fake
		// adapter starts.
		AgentExecutable: h.adapter.bin,
		BeforeDispatch: func(m string) {
			if f := h.beforeDispatch.Load(); f != nil {
				(*f)(m)
			}
		},
	})
	require.NoError(h.t, err)
	require.NoError(h.t, h.chat.Start(h.ctx, api))
	require.NoError(h.t, settings.SetBootstrapOwner(robinLogin))
	h.http = httptest.NewServer(api.Handler())
}

// stop is the hub shutting down as cmd/papaya does: stop accepting, then
// chat closes its sockets, its manager (agents keep running) and its store.
func (h *hubEnv) stop() {
	if h.http == nil {
		return
	}
	h.http.Close()
	h.http = nil
	require.NoError(h.t, h.chat.Close())
	h.term.CloseAll("test hub stopping")
}

// restart stops the hub and starts a new one on the same state directory.
func (h *hubEnv) restart() {
	h.t.Helper()
	h.stop()
	h.start()
}

// killEverything stops every runner the test started and kills what
// survives.
func (h *hubEnv) killEverything() {
	h.mu.Lock()
	ids := append([]string(nil), h.threads...)
	h.mu.Unlock()
	for _, id := range ids {
		m, err := readMeta(h.runnerDir, id)
		if err != nil {
			continue
		}
		for _, pid := range []int{m.AgentPID, m.RunnerPID} {
			if pid > 0 && processAlive(pid) {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}
}

func readMeta(stateDir, threadID string) (runnerMeta, error) {
	var m runnerMeta
	b, err := os.ReadFile(filepath.Join(stateDir, "threads", threadID, "meta.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

// ---- HTTP as a device ----

// client is an HTTP client whose connections come from d's address.
func (h *hubEnv) client(d device) *http.Client {
	tr := &http.Transport{DialContext: (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(d.ip)}}).DialContext}
	h.mu.Lock()
	h.clients = append(h.clients, tr)
	h.mu.Unlock()
	return &http.Client{Transport: tr, Timeout: waitTimeout}
}

// call makes one request from d with the page's Origin, as a browser does;
// cookie is the session cookie's value or "".
func (h *hubEnv) call(d device, method, path string, body any, cookie string) (int, []byte, *http.Response) {
	h.t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		require.NoError(h.t, err)
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(h.ctx, method, h.http.URL+path, rdr)
	require.NoError(h.t, err)
	req.Header.Set("Origin", h.http.URL)
	if cookie != "" {
		req.AddCookie(&http.Cookie{Name: "papaya_chat_session", Value: cookie})
	}
	resp, err := h.client(d).Do(req)
	require.NoError(h.t, err)
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	require.NoError(h.t, err)
	return resp.StatusCode, out, resp
}

// enrolmentCode issues a code for Robin as the operator command on the hub
// host does (cmd/papaya chat-enrol-code).
func (h *hubEnv) enrolmentCode() string {
	h.t.Helper()
	code, err := setup.IssueProof(h.settings.ProofPath(), robinLogin, setup.ProofTTL, time.Now())
	require.NoError(h.t, err)
	return code
}

// enrol enrols the phone with an enrolment code.
func (h *hubEnv) enrol() {
	h.t.Helper()
	code, body, _ := h.call(phone, "PUT", "/api/chat/devices/"+phone.node, map[string]string{"label": "phone", "proof": h.enrolmentCode()}, "")
	require.Equalf(h.t, http.StatusOK, code, "enrol: %s", body)
}

// mint confirms it is Robin on the phone and returns the session cookie's
// value, checking the cookie's attributes.
func (h *hubEnv) mint() string {
	h.t.Helper()
	// Right after a (re)start approvals are paused until the start-up pass
	// has verified the machines: wait it out, as a person would see it lift.
	code, body, resp := h.call(phone, "POST", "/api/chat/session", nil, "")
	for end := time.Now().Add(10 * time.Second); code == http.StatusConflict && strings.Contains(string(body), `"paused"`) && time.Now().Before(end); {
		time.Sleep(20 * time.Millisecond)
		code, body, resp = h.call(phone, "POST", "/api/chat/session", nil, "")
	}
	require.Equalf(h.t, http.StatusOK, code, "mint: %s", body)
	for _, c := range resp.Cookies() {
		if c.Name == "papaya_chat_session" {
			require.True(h.t, c.HttpOnly, "HttpOnly")
			require.True(h.t, c.Secure, "Secure")
			require.Equal(h.t, http.SameSiteStrictMode, c.SameSite)
			require.Equal(h.t, "/", c.Path)
			require.NotEmpty(h.t, c.Value)
			return c.Value
		}
	}
	h.t.Fatalf("no session cookie in %v", resp.Header.Values("Set-Cookie"))
	return ""
}

// createThread creates a thread on the machine with the phone's session.
func (h *hubEnv) createThread(cookie string, extra map[string]string) agent.Thread {
	h.t.Helper()
	body := map[string]string{"machine": machine, "cwd": h.project, "agent": agent.KindClaude}
	for k, v := range extra {
		body[k] = v
	}
	code, out, _ := h.call(phone, "POST", "/api/threads", body, cookie)
	require.Equalf(h.t, http.StatusCreated, code, "create thread: %s", out)
	var th agent.Thread
	require.NoError(h.t, json.Unmarshal(out, &th))
	h.mu.Lock()
	h.threads = append(h.threads, th.ID)
	h.mu.Unlock()
	return th
}

// ---- the socket ----

// hframe is one frame from the socket, decoded loosely, kept raw too.
type hframe struct {
	Type         string             `json:"type"`
	ClientID     string             `json:"clientId"`
	OK           bool               `json:"ok"`
	Code         string             `json:"code"`
	Error        string             `json:"error"`
	By           string             `json:"by"`
	RunID        string             `json:"runId"`
	ItemID       string             `json:"itemId"`
	ThreadID     string             `json:"threadId"`
	Seq          int64              `json:"seq"`
	State        string             `json:"state"`
	Ack          *agent.Ack         `json:"ack"`
	Capabilities agent.Capabilities `json:"capabilities"`
	raw          []byte
}

// wsock is one chat socket of a device.
type wsock struct {
	t    *testing.T
	name string
	conn *websocket.Conn

	mu      sync.Mutex
	frames  []hframe
	dropped []hframe        // acks the test client dropped
	drop    map[string]bool // clientIds whose ack is dropped
	wake    chan struct{}
	ended   error
	done    chan struct{}
	n       int
}

// dial opens /ws/chat from d with the page's Origin and cookie.
func (h *hubEnv) dial(d device, cookie string) *wsock {
	h.t.Helper()
	hdr := http.Header{}
	hdr.Set("Origin", h.http.URL)
	if cookie != "" {
		hdr.Set("Cookie", "papaya_chat_session="+cookie)
	}
	dl := websocket.Dialer{
		NetDialContext:   (&net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(d.ip)}}).DialContext,
		HandshakeTimeout: waitTimeout,
	}
	conn, resp, err := dl.DialContext(h.ctx, "ws"+strings.TrimPrefix(h.http.URL, "http")+"/ws/chat", hdr)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	require.NoError(h.t, err)
	s := &wsock{t: h.t, name: d.name, conn: conn, drop: map[string]bool{}, wake: make(chan struct{}), done: make(chan struct{})}
	go s.read()
	h.t.Cleanup(func() { _ = conn.Close(); <-s.done })
	h.mu.Lock()
	h.socks = append(h.socks, s)
	h.mu.Unlock()
	return s
}

func (s *wsock) read() {
	defer close(s.done)
	for {
		_, data, err := s.conn.ReadMessage()
		s.mu.Lock()
		if err != nil {
			s.ended = err
			close(s.wake)
			s.wake = make(chan struct{})
			s.mu.Unlock()
			return
		}
		var f hframe
		if json.Unmarshal(data, &f) != nil {
			f = hframe{Type: "undecodable"}
		}
		f.raw = data
		if f.Type == agent.FrameAck && s.drop[f.ClientID] {
			// A lost acknowledgement: the browser never sees it.
			s.dropped = append(s.dropped, f)
		} else {
			s.frames = append(s.frames, f)
		}
		close(s.wake)
		s.wake = make(chan struct{})
		s.mu.Unlock()
	}
}

// wait waits until cond holds for the frames received so far.
func (s *wsock) wait(what string, cond func(fs []hframe) bool) []hframe {
	s.t.Helper()
	deadline := time.After(waitTimeout)
	for {
		s.mu.Lock()
		fs := append([]hframe(nil), s.frames...)
		wake, ended := s.wake, s.ended
		s.mu.Unlock()
		if cond(fs) {
			return fs
		}
		if ended != nil {
			s.t.Fatalf("the %s socket ended (%v) while waiting for %s", s.name, ended, what)
		}
		select {
		case <-wake:
		case <-deadline:
			s.t.Fatalf("timed out after %s waiting for %s on the %s socket", waitTimeout, what, s.name)
		}
	}
}

// waitEnded waits until the server closed the socket.
func (s *wsock) waitEnded() error {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(waitTimeout):
		s.t.Fatalf("the %s socket was not closed", s.name)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ended
}

// approval is what the last hello said about approvals here.
func (s *wsock) approval() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := len(s.frames) - 1; i >= 0; i-- {
		if s.frames[i].Type == agent.FrameHello {
			return s.frames[i].Capabilities.Approval
		}
	}
	return ""
}

// waitApproval waits until the last hello says state.
func (s *wsock) waitApproval(state string) {
	s.t.Helper()
	s.wait("a hello saying "+state, func([]hframe) bool { return s.approval() == state })
}

// hellos lists the approval states of every hello, in order.
func (s *wsock) hellos() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, f := range s.frames {
		if f.Type == agent.FrameHello {
			out = append(out, f.Capabilities.Approval)
		}
	}
	return out
}

func (s *wsock) send(v any) {
	s.t.Helper()
	raw, err := json.Marshal(v)
	require.NoError(s.t, err)
	require.NoError(s.t, s.conn.WriteMessage(websocket.TextMessage, raw))
}

// newID is a fresh client id.
func (s *wsock) newID() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.n++
	return fmt.Sprintf("%s-%d-%d", s.name, time.Now().UnixNano(), s.n)
}

// command sends cmd with a fresh client id and returns the id.
func (s *wsock) command(cmd map[string]any) string {
	s.t.Helper()
	id := s.newID()
	cmd["clientId"] = id
	s.send(cmd)
	return id
}

// ack waits for the ack of clientID.
func (s *wsock) ack(clientID string) hframe {
	s.t.Helper()
	var got hframe
	s.wait("the ack of "+clientID, func(fs []hframe) bool {
		for _, f := range fs {
			if f.Type == agent.FrameAck && f.ClientID == clientID {
				got = f
				return true
			}
		}
		return false
	})
	return got
}

// do sends cmd and returns its ack.
func (s *wsock) do(cmd map[string]any) hframe {
	s.t.Helper()
	return s.ack(s.command(cmd))
}

// dropAckOf makes the client drop the ack of clientID, as a connection that
// fails just before it arrives would.
func (s *wsock) dropAckOf(clientID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drop[clientID] = true
}

func (s *wsock) droppedAck(clientID string) (hframe, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.dropped {
		if f.ClientID == clientID {
			return f, true
		}
	}
	return hframe{}, false
}

// status asks command.status about clientID and returns the answer.
func (s *wsock) status(clientID string) agent.CommandStatusFrame {
	s.t.Helper()
	s.send(map[string]any{"type": agent.CmdCommandStatus, "clientId": clientID})
	var out agent.CommandStatusFrame
	s.wait("the status of "+clientID, func(fs []hframe) bool {
		for _, f := range fs {
			if f.Type == agent.FrameCommandStatus && f.ClientID == clientID {
				require.NoError(s.t, json.Unmarshal(f.raw, &out))
				return true
			}
		}
		return false
	})
	return out
}

func (s *wsock) subscribe(threadID string) {
	s.t.Helper()
	s.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": threadID})
}

// threadFrames are the thread's frames, as the agent types a browser decodes.
func (s *wsock) threadFrames(threadID string) []any {
	s.mu.Lock()
	fs := append([]hframe(nil), s.frames...)
	s.mu.Unlock()
	var out []any
	for _, f := range fs {
		if f.ThreadID != threadID {
			continue
		}
		var v any
		var err error
		switch f.Type {
		case agent.FrameThreadSnapshot:
			var x agent.SnapshotFrame
			err, v = json.Unmarshal(f.raw, &x), x
		case agent.FrameThreadEvent:
			var x agent.EventFrame
			err, v = json.Unmarshal(f.raw, &x), x
		case agent.FrameThreadStream:
			var x agent.StreamFrame
			err, v = json.Unmarshal(f.raw, &x), x
		default:
			continue
		}
		require.NoErrorf(s.t, err, "%s", f.raw)
		out = append(out, v)
	}
	return out
}

// waitView waits until cond holds for what the socket shows of the thread.
func (s *wsock) waitView(threadID, what string, cond func(v view) bool) view {
	s.t.Helper()
	var v view
	s.wait(what, func([]hframe) bool {
		v = viewOf(s.threadFrames(threadID))
		return cond(v)
	})
	return v
}

func (s *wsock) waitRunEnded(threadID, runID string) agent.Run {
	s.t.Helper()
	v := s.waitView(threadID, "run "+runID+" to end", func(v view) bool {
		r, ok := v.runs[runID]
		return ok && runEnded(r.Status)
	})
	return v.runs[runID]
}

func (s *wsock) waitPendingRequest(threadID, runID string) agent.Request {
	s.t.Helper()
	var found agent.Request
	s.waitView(threadID, "a pending request of run "+runID, func(v view) bool {
		for _, rq := range v.reqs {
			if rq.RunID == runID && rq.Status == agent.ReqPending {
				found = rq
				return true
			}
		}
		return false
	})
	return found
}

// sendOK sends a message on the socket and returns its ack, which must be ok.
func (s *wsock) sendOK(threadID, text string) hframe {
	s.t.Helper()
	a := s.do(map[string]any{"type": agent.CmdMessageSend, "threadId": threadID, "text": text})
	require.Truef(s.t, a.OK, "message.send refused: %s", a.raw)
	return a
}

// ---- the machine ----

func (h *hubEnv) runnerLog(threadID string) []runner.Line {
	h.t.Helper()
	lines, err := readRunnerLog(filepath.Join(h.runnerDir, "threads", threadID))
	require.NoError(h.t, err)
	return lines
}

func (h *hubEnv) meta(threadID string) runnerMeta {
	h.t.Helper()
	m, err := readMeta(h.runnerDir, threadID)
	require.NoError(h.t, err)
	return m
}

// eventually waits for a condition no frame announces.
func (h *hubEnv) eventually(what string, cond func() (bool, string)) {
	h.t.Helper()
	deadline := time.Now().Add(waitTimeout)
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	last := ""
	for {
		ok, why := cond()
		if ok {
			return
		}
		last = why
		if time.Now().After(deadline) {
			h.t.Fatalf("timed out after %s waiting for %s (last: %s)", waitTimeout, what, last)
		}
		<-tick.C
	}
}

// ---- failure output ----

func (h *hubEnv) dump() {
	h.mu.Lock()
	socks, ids := append([]*wsock(nil), h.socks...), append([]string(nil), h.threads...)
	h.mu.Unlock()
	for _, s := range socks {
		s.mu.Lock()
		fs, ended := s.frames, s.ended
		s.mu.Unlock()
		from := max(0, len(fs)-40)
		h.t.Logf("%s socket: last %d of %d frames (ended: %v):", s.name, len(fs)-from, len(fs), ended)
		for _, f := range fs[from:] {
			h.t.Logf("  %s", clip(string(f.raw), 300))
		}
	}
	for _, id := range ids {
		lines, err := readRunnerLog(filepath.Join(h.runnerDir, "threads", id))
		if err != nil {
			h.t.Logf("runner log of %s: %v", id, err)
			continue
		}
		from := max(0, len(lines)-40)
		h.t.Logf("runner log of %s, last %d of %d lines:", id, len(lines)-from, len(lines))
		for _, l := range lines[from:] {
			h.t.Logf("  %d %s proc=%s id=%s %s", l.Seq, l.Src, l.Proc, l.ID, clip(string(l.Line), 240))
		}
	}
	execs := h.ssh.Execs()
	from := max(0, len(execs)-20)
	h.t.Logf("last %d of %d commands run on the machine:", len(execs)-from, len(execs))
	for _, c := range execs[from:] {
		h.t.Logf("  %s", clip(c, 200))
	}
}
