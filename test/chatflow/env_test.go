//go:build linux

package chatflow

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/test/harness"
)

// waitTimeout bounds every wait on a condition. It is generous because the
// tests run under -race on a small shared machine; a healthy run finishes
// each wait in well under a second.
const waitTimeout = 30 * time.Second

// The machine the threads run on, as the hub names it. The fake SSH server
// answers for it.
const machine = "workstation"

var bins struct {
	runner      string // papaya-runner, built by TestMain
	fake        string // test/fakeagent, built by TestMain
	runnerBytes []byte
}

func TestMain(m *testing.M) {
	// Under the account's home folder, not the system temp folder:
	// papaya-runner starts only an executable whose every folder is the
	// account's or root's and not writable by others, and /tmp is shared
	// (sticky, world-writable).
	base, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintln(os.Stderr, "chatflow: home folder:", err)
		os.Exit(1)
	}
	dir, err := os.MkdirTemp(base, ".chatflow-bin-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "chatflow: temp dir:", err)
		os.Exit(1)
	}
	bins.runner = filepath.Join(dir, "papaya-runner")
	bins.fake = filepath.Join(dir, "fakeagent")
	for out, pkg := range map[string]string{
		bins.runner: "github.com/martoast/papaya/cmd/papaya-runner",
		bins.fake:   "github.com/martoast/papaya/test/fakeagent",
	} {
		if b, err := exec.Command("go", "build", "-o", out, pkg).CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "chatflow: go build %s: %v\n%s", pkg, err, b)
			_ = os.RemoveAll(dir)
			os.Exit(1)
		}
	}
	if bins.runnerBytes, err = os.ReadFile(bins.runner); err != nil {
		fmt.Fprintln(os.Stderr, "chatflow: read runner binary:", err)
		_ = os.RemoveAll(dir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// Callers. Robin owns every thread; on her enrolled device she may approve,
// from a worker machine she may not (12 T1).
var (
	robin       = agent.Caller{Login: "robin", Node: "node-robin-laptop", NodeRole: agent.NodePerson, SessionExpiresAt: 1 << 62}
	robinWorker = agent.Caller{Login: "robin", Node: "node-workstation", NodeRole: agent.NodeWorker}
)

// recording is the path of one of the Claude adapter's recordings.
func recording(name string) string {
	p, err := filepath.Abs(filepath.Join("..", "..", "internal", "agent", "claude", "testdata", name))
	if err != nil {
		panic(err) // Abs of a relative path fails only without a working directory
	}
	return p
}

// localFixture is the path of a fixture of this package.
func localFixture(name string) string {
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		panic(err)
	}
	return p
}

// ---- the adapter ----

// fakeAdapter is the real Claude adapter with one change: the command line it
// builds starts the fake agent instead of claude, with the fake's own flags
// appended. Everything else (the session, the flags Papaya passes, --resume)
// is the adapter's.
type fakeAdapter struct {
	claude.Adapter
	bin string

	mu       sync.Mutex
	extra    []string      // the fake's flags for the next launches
	launches []runner.Spec // every spec handed out, in order
}

func (a *fakeAdapter) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	spec, err := a.Adapter.LaunchSpec(t, opt)
	if err != nil {
		return spec, err
	}
	if len(spec.Argv) == 0 || spec.Argv[0] != "claude" {
		return spec, fmt.Errorf("chatflow: the adapter's command line does not start claude: %q", spec.Argv)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	argv := append([]string{a.bin}, spec.Argv[1:]...)
	spec.Argv = append(argv, a.extra...)
	a.launches = append(a.launches, spec)
	return spec, nil
}

func (a *fakeAdapter) setExtra(args ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.extra = args
}

func (a *fakeAdapter) specs() []runner.Spec {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]runner.Spec(nil), a.launches...)
}

// ---- the latency shim ----

// gatedClient is the real runner client. A write armed on its gate is held
// twice: before it is handed to the runner, and after the runner has
// answered it, before the answer reaches the manager's sender. That is a slow
// network on the write path, nothing more: what is written, logged and
// answered is all the real runner's doing.
type gatedClient struct {
	runner.Client
	gate *writeGate
}

func (c gatedClient) Attach(ctx context.Context, t runner.Target, threadID string, afterSeq, gen int64) (runner.Conn, error) {
	conn, err := c.Client.Attach(ctx, t, threadID, afterSeq, gen)
	if err != nil {
		return nil, err
	}
	return gatedConn{Conn: conn, gate: c.gate}, nil
}

// Lease is the real client's: a launch runs Start on a transport leased
// before the policy gate (runner.Lease), and a wrapper that hid it would
// leave the manager a lease that acquires under the gate, which the client
// refuses (runner.ErrAcquireUnderGate).
func (c gatedClient) Lease(ctx context.Context, t runner.Target) (runner.Lease, error) {
	return runner.LeaseOf(ctx, c.Client, t)
}

type gatedConn struct {
	runner.Conn
	gate *writeGate
}

func (c gatedConn) Write(ctx context.Context, proc, id string, line json.RawMessage, redact []string) (int64, error) {
	h := c.gate.take(id, line)
	if h == nil {
		return c.Conn.Write(ctx, proc, id, line, redact)
	}
	close(h.entered)
	select {
	case <-h.release1:
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	seq, err := c.Conn.Write(ctx, proc, id, line, redact)
	h.seq, h.err = seq, err
	close(h.written)
	select {
	case <-h.release2:
	case <-ctx.Done():
	}
	return seq, err
}

type writeGate struct {
	mu    sync.Mutex
	armed *hold
}

// hold is one held write. The test closes release1 to let it reach the
// runner and release2 to let the runner's answer through.
type hold struct {
	match    func(line []byte) bool
	id       string
	entered  chan struct{} // closed when the write is held before the runner
	written  chan struct{} // closed when the runner has answered it
	seq      int64
	err      error
	release1 chan struct{}
	release2 chan struct{}
	once1    sync.Once
	once2    sync.Once
}

func (h *hold) letThrough() { h.once1.Do(func() { close(h.release1) }) }
func (h *hold) letAnswer()  { h.once2.Do(func() { close(h.release2) }) }

func (g *writeGate) arm(t *testing.T, match func(line []byte) bool) *hold {
	h := &hold{
		match: match, entered: make(chan struct{}), written: make(chan struct{}),
		release1: make(chan struct{}), release2: make(chan struct{}),
	}
	g.mu.Lock()
	g.armed = h
	g.mu.Unlock()
	// Never leave the manager's sender held after the test.
	t.Cleanup(func() { h.letThrough(); h.letAnswer() })
	return h
}

func (g *writeGate) take(id string, line []byte) *hold {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.armed == nil || !g.armed.match(line) {
		return nil
	}
	h := g.armed
	g.armed = nil
	h.id = id
	return h
}

// ---- the environment ----

type idGen struct {
	tag string
	n   atomic.Int64
}

// next returns ids that never repeat within the environment, across manager
// restarts, and stay short enough for the runner's socket path.
func (g *idGen) next(prefix string) string {
	return fmt.Sprintf("%s_%s%d", prefix, g.tag, g.n.Add(1))
}

type env struct {
	t        *testing.T
	ctx      context.Context
	dir      string
	stateDir string
	project  string
	target   runner.Target

	srv     *harness.SSHServer
	client  *runner.SSHClient
	runners runner.Client
	gate    *writeGate
	adapter *fakeAdapter
	ids     *idGen

	// noBinaries: the hub has no papaya-runner to install (its
	// BinaryProvider fails); installs counts the provider's calls.
	noBinaries atomic.Bool
	installs   atomic.Int64
	// What the manager reported: threads deleted (Config.Deleted, which
	// sends the sidebars' removal frame in a hub) and claim releases
	// (Config.ReleaseThread).
	deleted  []string
	releases []string

	freshMachine bool          // do not install papaya-runner before the test
	idleClose    time.Duration // the manager's Config.IdleCloseAfter (0: its default)

	dbPath string
	st     store.Store
	mgr    *threads.Manager

	mu      sync.Mutex
	threads []string
	recs    []*recorder
}

type envOpt func(*env)

// onFreshMachine leaves the machine without papaya-runner, as a machine the
// hub has never used is.
func onFreshMachine() envOpt { return func(e *env) { e.freshMachine = true } }

// withIdleClose has the manager close idle agents after d.
func withIdleClose(d time.Duration) envOpt { return func(e *env) { e.idleClose = d } }

// withGate puts the latency shim around the runner client.
func withGate() envOpt {
	return func(e *env) {
		e.gate = &writeGate{}
		e.runners = gatedClient{Client: e.client, gate: e.gate}
	}
}

func newEnv(t *testing.T, opts ...envOpt) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	// A short path: the runner's unix socket lives under the state directory.
	dir, err := os.MkdirTemp("/tmp", "cf-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, 0o700))

	e := &env{
		t: t, ctx: ctx, dir: dir,
		stateDir: filepath.Join(dir, "state"),
		project:  filepath.Join(dir, "work"),
		target:   runner.Target{Host: machine, User: "dev"},
		dbPath:   filepath.Join(dir, "hub.db"),
	}
	require.NoError(t, os.MkdirAll(e.stateDir, 0o700))
	require.NoError(t, os.MkdirAll(e.project, 0o700))
	var tag [3]byte
	_, _ = rand.Read(tag[:])
	e.ids = &idGen{tag: hex.EncodeToString(tag[:])}

	e.srv = harness.NewSSHServer(t, harness.AuthNone)
	e.srv.EnableRealExec()
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{machine: e.srv.Addr}), sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  e.srv.KnownHostsFile(t, machine),
	})
	t.Cleanup(pool.CloseAll)
	e.client, err = runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: filepath.Join(dir, "bin", "papaya-runner"),
		StateDir:      e.stateDir,
		BinaryProvider: func(string, string) ([]byte, error) {
			e.installs.Add(1)
			if e.noBinaries.Load() {
				return nil, errors.New("chatflow: this hub has no papaya-runner for the machine")
			}
			return bins.runnerBytes, nil
		},
	})
	require.NoError(t, err)
	e.runners = e.client
	e.adapter = &fakeAdapter{bin: bins.fake}
	for _, o := range opts {
		o(e)
	}
	if !e.freshMachine {
		// A machine the hub has used before has papaya-runner installed. See
		// TestFirstMessageOnFreshMachine for one that has not.
		ictx, icancel := context.WithTimeout(ctx, waitTimeout)
		_, err := e.client.EnsureBinary(ictx, e.target)
		icancel()
		require.NoError(t, err)
	}

	// Registered before anything can start an agent, so that no runner or
	// agent outlives the test whatever fails; it runs after the manager is
	// closed (cleanups run last-in, first-out).
	t.Cleanup(e.stopEverything)
	e.openStore()
	t.Cleanup(func() {
		if e.st != nil {
			_ = e.st.Close()
		}
	})
	e.startManager()
	t.Cleanup(func() {
		if t.Failed() {
			e.dump()
		}
		e.mu.Lock()
		recs := e.recs
		e.mu.Unlock()
		for _, r := range recs {
			r.close()
		}
		if e.mgr != nil {
			e.mgr.Close()
		}
	})
	return e
}

func (e *env) openStore() {
	// The test's private directory stands in for the deployment's state root.
	st, err := store.OpenSQLiteWithOptions(e.dbPath, store.SQLiteOptions{TrustedRoot: e.dir})
	require.NoError(e.t, err)
	e.st = st
}

func (e *env) startManager() {
	e.mgr = threads.New(threads.Config{
		Store:    e.st,
		Adapters: map[string]agent.Adapter{agent.KindClaude: e.adapter},
		Runners:  e.runners,
		NewID:    e.ids.next,
		Backoff:  func(int) time.Duration { return 50 * time.Millisecond },
		// Idle close runs on the system clock here: the real runner closes.
		IdleCloseAfter: e.idleClose,
		Deleted: func(id string) {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.deleted = append(e.deleted, id)
		},
		ReleaseThread: func(_ context.Context, t agent.Thread) error {
			e.mu.Lock()
			defer e.mu.Unlock()
			e.releases = append(e.releases, t.ID)
			return nil
		},
	})
}

// restartHub closes the manager and the store, as a hub that stops does, and
// opens both again on the same database file. Agents keep running. It
// returns the thread as the stopped hub left it in the store.
func (e *env) restartHub(threadID string) agent.Thread {
	e.t.Helper()
	e.mu.Lock()
	recs := e.recs
	e.recs = nil
	e.mu.Unlock()
	for _, r := range recs {
		r.close()
	}
	e.mgr.Close()
	e.mgr = nil
	require.NoError(e.t, e.st.Close())
	e.st = nil
	e.openStore()
	left, err := e.st.GetThread(e.ctx, threadID)
	require.NoError(e.t, err)
	e.startManager()
	require.NoError(e.t, e.mgr.Resume(e.ctx))
	return left
}

// stopEverything force-stops every runner the test started and kills what
// survives, so that nothing outlives the test.
func (e *env) stopEverything() {
	e.mu.Lock()
	ids := append([]string(nil), e.threads...)
	e.mu.Unlock()
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		_ = e.client.Stop(ctx, e.target, id, true)
		cancel()
		if m, err := e.meta(id); err == nil {
			for _, pid := range []int{m.AgentPID, m.RunnerPID} {
				if pid > 0 && processAlive(pid) {
					_ = syscall.Kill(-pid, syscall.SIGKILL)
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
		}
	}
}

func (e *env) createThread() agent.Thread {
	e.t.Helper()
	th, err := e.mgr.CreateThread(e.ctx, robin, threads.ThreadSpec{
		Title: "end to end", Machine: machine, SSHUser: e.target.User, Cwd: e.project,
		Agent: agent.KindClaude, PermMode: agent.ModeSupervised,
	})
	require.NoError(e.t, err)
	e.mu.Lock()
	e.threads = append(e.threads, th.ID)
	e.mu.Unlock()
	return th
}

func (e *env) do(caller agent.Caller, cmd agent.ClientCommand) agent.Ack {
	e.t.Helper()
	cmd.ClientID = e.ids.next("c")
	ctx, cancel := context.WithTimeout(e.ctx, waitTimeout)
	defer cancel()
	return e.mgr.Do(ctx, caller, cmd)
}

func (e *env) send(threadID, text, mode string) agent.Ack {
	e.t.Helper()
	return e.do(robin, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: threadID, Text: text, Mode: mode})
}

func (e *env) respond(caller agent.Caller, requestID, decision, feedback string) agent.Ack {
	e.t.Helper()
	return e.do(caller, agent.ClientCommand{Type: agent.CmdRequestRespond, RequestID: requestID, Decision: decision, Feedback: feedback})
}

// sendOK sends a message that must start or queue a run, and returns the run
// and the outbox id of the message.
func (e *env) sendOK(threadID, text string) (runID, msgID string) {
	e.t.Helper()
	ack := e.send(threadID, text, "")
	require.Truef(e.t, ack.OK, "message.send refused: %+v", ack)
	return ack.RunID, strings.TrimPrefix(ack.ItemID, threadID+"/user:")
}

// ---- subscriptions ----

// recorder keeps every frame of one subscription.
type recorder struct {
	sub    *threads.Subscription
	mu     sync.Mutex
	frames []any
	wake   chan struct{} // closed and replaced on every frame
	ended  bool
	done   chan struct{}
}

func (e *env) subscribe(threadID string) *recorder {
	e.t.Helper()
	sub, err := e.mgr.Subscribe(e.ctx, robin, threadID, nil)
	require.NoError(e.t, err)
	r := &recorder{sub: sub, wake: make(chan struct{}), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		for f := range sub.Frames() {
			r.mu.Lock()
			r.frames = append(r.frames, f)
			close(r.wake)
			r.wake = make(chan struct{})
			r.mu.Unlock()
		}
		r.mu.Lock()
		r.ended = true
		close(r.wake)
		r.wake = make(chan struct{})
		r.mu.Unlock()
	}()
	e.mu.Lock()
	e.recs = append(e.recs, r)
	e.mu.Unlock()
	return r
}

func (r *recorder) close() {
	r.sub.Close()
	<-r.done
}

// view is a thread as a browser following the subscription would show it.
type view struct {
	thread  agent.Thread
	items   map[string]agent.Item
	runs    map[string]agent.Run
	reqs    map[string]agent.Request
	events  []agent.EventFrame
	streams []agent.StreamFrame
}

func (r *recorder) view() view {
	r.mu.Lock()
	frames := append([]any(nil), r.frames...)
	r.mu.Unlock()
	return viewOf(frames)
}

// viewOf folds a thread's frames (agent.SnapshotFrame, agent.EventFrame,
// agent.StreamFrame; anything else is skipped) into what a browser shows.
func viewOf(frames []any) view {
	v := view{items: map[string]agent.Item{}, runs: map[string]agent.Run{}, reqs: map[string]agent.Request{}}
	for _, f := range frames {
		switch f := f.(type) {
		case agent.SnapshotFrame:
			v.thread = f.Thread
			for _, it := range f.Items {
				v.items[it.ID] = it
			}
			for _, run := range f.Runs {
				v.runs[run.ID] = run
			}
			for _, rq := range f.Requests {
				v.reqs[rq.ID] = rq
			}
		case agent.EventFrame:
			v.events = append(v.events, f)
			switch f.Event.Kind {
			case agent.EventItem:
				var it agent.Item
				if json.Unmarshal(f.Event.Payload, &it) == nil {
					v.items[it.ID] = it
				}
			case agent.EventRun:
				var run agent.Run
				if json.Unmarshal(f.Event.Payload, &run) == nil {
					v.runs[run.ID] = run
				}
			case agent.EventRequest:
				var rq agent.Request
				if json.Unmarshal(f.Event.Payload, &rq) == nil {
					v.reqs[rq.ID] = rq
				}
			case agent.EventThread:
				var th agent.Thread
				if json.Unmarshal(f.Event.Payload, &th) == nil {
					v.thread = th
				}
			}
		case agent.StreamFrame:
			v.streams = append(v.streams, f)
		}
	}
	return v
}

// waitView waits until cond holds for the subscription's view.
func (e *env) waitView(r *recorder, what string, cond func(v view) bool) view {
	e.t.Helper()
	deadline := time.After(waitTimeout)
	for {
		r.mu.Lock()
		wake, ended := r.wake, r.ended
		r.mu.Unlock()
		if v := r.view(); cond(v) {
			return v
		}
		if ended {
			e.t.Fatalf("the subscription ended while waiting for %s", what)
		}
		select {
		case <-wake:
		case <-deadline:
			e.t.Fatalf("timed out after %s waiting for %s", waitTimeout, what)
		}
	}
}

// waitRun waits until the run reaches a status that ends it.
func (e *env) waitRunEnded(r *recorder, runID string) agent.Run {
	e.t.Helper()
	v := e.waitView(r, "run "+runID+" to end", func(v view) bool {
		run, ok := v.runs[runID]
		return ok && runEnded(run.Status)
	})
	return v.runs[runID]
}

func runEnded(s agent.RunStatus) bool {
	return s == agent.RunCompleted || s == agent.RunFailed || s == agent.RunInterrupted || s == agent.RunCancelled
}

// waitPendingRequest waits for the run's first pending request.
func (e *env) waitPendingRequest(r *recorder, runID string) agent.Request {
	e.t.Helper()
	var found agent.Request
	e.waitView(r, "a pending request of run "+runID, func(v view) bool {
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

// eventually waits for a condition that is not announced to subscribers (an
// outbox state, a file on the machine, a process), checking it every few
// milliseconds until the deadline.
func (e *env) eventually(what string, cond func() (bool, string)) {
	e.t.Helper()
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
			e.t.Fatalf("timed out after %s waiting for %s (last: %s)", waitTimeout, what, last)
		}
		<-tick.C
	}
}

// ---- the store ----

func (e *env) outbox(threadID string) []store.OutboxEntry {
	e.t.Helper()
	rows, err := e.st.ListOutbox(e.ctx, threadID)
	require.NoError(e.t, err)
	return rows
}

func (e *env) outboxRow(threadID, id string) (store.OutboxEntry, bool) {
	e.t.Helper()
	for _, r := range e.outbox(threadID) {
		if r.ID == id {
			return r, true
		}
	}
	return store.OutboxEntry{}, false
}

func (e *env) allItems(threadID string) []agent.Item {
	e.t.Helper()
	var all []agent.Item
	cursor := ""
	for {
		items, next, err := e.st.ListItems(e.ctx, threadID, 200, cursor)
		require.NoError(e.t, err)
		all = append(all, items...)
		if next == "" {
			return all
		}
		cursor = next
	}
}

// agentItems are the items the adapter made from the agent's output: every
// item but the manager's own (messages, notices, interrupts).
func agentItems(items []agent.Item) []agent.Item {
	var out []agent.Item
	for _, it := range items {
		switch it.Type {
		case agent.ItemUserMessage, agent.ItemNotice, agent.ItemInterrupt:
			continue
		}
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pos < out[j].Pos })
	return out
}

// ---- the machine ----

// runnerLog reads the thread's runner log from its files on the machine, in
// sequence order.
func (e *env) runnerLog(threadID string) []runner.Line {
	e.t.Helper()
	lines, err := readRunnerLog(filepath.Join(e.stateDir, "threads", threadID))
	require.NoError(e.t, err)
	return lines
}

func readRunnerLog(dir string) ([]runner.Line, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "events.*.ndjson"))
	if err != nil {
		return nil, err
	}
	first := func(p string) int64 {
		n, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "events."), ".ndjson"), 10, 64)
		return n
	}
	sort.Slice(paths, func(i, j int) bool { return first(paths[i]) < first(paths[j]) })
	var out []runner.Line
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(bytes.NewReader(b))
		sc.Buffer(make([]byte, 64<<10), runner.MaxLineBytes)
		for sc.Scan() {
			raw := bytes.TrimSpace(sc.Bytes())
			if len(raw) == 0 {
				continue
			}
			var l runner.Line
			if err := json.Unmarshal(raw, &l); err != nil {
				// A line being appended right now: the rest of the file
				// is not there yet either.
				break
			}
			out = append(out, l)
		}
	}
	return out, nil
}

// runnerEvent decodes a runner record ("" when the line is not one).
func runnerEvent(l runner.Line) runner.Event {
	var ev runner.Event
	if l.Src == runner.SrcRunner {
		_ = json.Unmarshal(l.Line, &ev)
	}
	return ev
}

// procs lists the agent processes in the order the log shows them start.
func procs(lines []runner.Line) []string {
	var out []string
	for _, l := range lines {
		if ev := runnerEvent(l); ev.Event == runner.EventStart {
			out = append(out, ev.Proc)
		}
	}
	return out
}

// exitOf returns the exit record of proc, if the log has one.
func exitOf(lines []runner.Line, proc string) (runner.Event, bool) {
	for _, l := range lines {
		if ev := runnerEvent(l); ev.Event == runner.EventExit && ev.Proc == proc {
			return ev, true
		}
	}
	return runner.Event{}, false
}

// hubLines returns the hub lines logged with the write id.
func hubLines(lines []runner.Line, id string) []runner.Line {
	var out []runner.Line
	for _, l := range lines {
		if l.Src == runner.SrcHub && l.ID == id {
			out = append(out, l)
		}
	}
	return out
}

// writtenSeq is the sequence of the runner's "written" record of write id.
func writtenSeq(lines []runner.Line, id string) int64 {
	for _, l := range lines {
		if ev := runnerEvent(l); ev.Event == runner.EventWritten && ev.ID == id {
			return l.Seq
		}
	}
	return 0
}

type runnerMeta struct {
	Proc      string `json:"proc"`
	RunnerPID int    `json:"runnerPid"`
	AgentPID  int    `json:"agentPid"`
}

func (e *env) meta(threadID string) (runnerMeta, error) {
	var m runnerMeta
	b, err := os.ReadFile(filepath.Join(e.stateDir, "threads", threadID, "meta.json"))
	if err != nil {
		return m, err
	}
	return m, json.Unmarshal(b, &m)
}

// procStat reads the state and process group of pid from /proc.
func procStat(pid int) (state byte, pgid int, ok bool) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	// pid (comm) state ppid pgrp ...; comm may hold spaces and parentheses.
	i := bytes.LastIndexByte(b, ')')
	if i < 0 {
		return 0, 0, false
	}
	f := strings.Fields(string(b[i+1:]))
	if len(f) < 3 {
		return 0, 0, false
	}
	pg, err := strconv.Atoi(f[2])
	if err != nil {
		return 0, 0, false
	}
	return f[0][0], pg, true
}

// processAlive reports whether pid exists and is not a zombie.
func processAlive(pid int) bool {
	st, _, ok := procStat(pid)
	return ok && st != 'Z' && st != 'X'
}

// groupMembers lists the live processes in process group pgid.
func groupMembers(pgid int) []int {
	ents, _ := os.ReadDir("/proc")
	var out []int
	for _, d := range ents {
		pid, err := strconv.Atoi(d.Name())
		if err != nil {
			continue
		}
		if st, pg, ok := procStat(pid); ok && pg == pgid && st != 'Z' && st != 'X' {
			out = append(out, pid)
		}
	}
	return out
}

// ---- failure output ----

func (e *env) dump() {
	e.mu.Lock()
	recs, ids := e.recs, append([]string(nil), e.threads...)
	e.mu.Unlock()
	for _, r := range recs {
		r.mu.Lock()
		frames := r.frames
		r.mu.Unlock()
		from := max(0, len(frames)-40)
		e.t.Logf("last %d of %d subscription frames:", len(frames)-from, len(frames))
		for _, f := range frames[from:] {
			e.t.Logf("  %s", describeFrame(f))
		}
	}
	for _, id := range ids {
		lines, err := readRunnerLog(filepath.Join(e.stateDir, "threads", id))
		if err != nil {
			e.t.Logf("runner log of %s: %v", id, err)
			continue
		}
		from := max(0, len(lines)-40)
		e.t.Logf("runner log of %s, last %d of %d lines:", id, len(lines)-from, len(lines))
		for _, l := range lines[from:] {
			e.t.Logf("  %d %s proc=%s id=%s %s", l.Seq, l.Src, l.Proc, l.ID, clip(string(l.Line), 240))
		}
		if e.st != nil {
			if rows, err := e.st.ListOutbox(context.Background(), id); err == nil {
				for _, r := range rows {
					e.t.Logf("  outbox %s kind=%s state=%s seq=%d proc=%s reason=%q", r.ID, r.Kind, r.State, r.SentSeq, r.Proc, r.Reason)
				}
			}
		}
	}
}

func describeFrame(f any) string {
	switch f := f.(type) {
	case agent.SnapshotFrame:
		return fmt.Sprintf("snapshot seq=%d status=%s items=%d runs=%d requests=%d", f.Seq, f.Thread.Status, len(f.Items), len(f.Runs), len(f.Requests))
	case agent.EventFrame:
		var s struct {
			ID     string `json:"id"`
			Type   string `json:"type"`
			Status string `json:"status"`
		}
		_ = json.Unmarshal(f.Event.Payload, &s)
		return fmt.Sprintf("event seq=%d %s id=%s type=%s status=%s", f.Seq, f.Event.Kind, s.ID, s.Type, s.Status)
	case agent.StreamFrame:
		return fmt.Sprintf("stream item=%s rev=%d text=%q", f.ItemID, f.Rev, clip(f.Text, 60))
	}
	return fmt.Sprintf("%T", f)
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// mustPayload decodes an item's payload.
func mustPayload[T any](t *testing.T, it agent.Item) T {
	t.Helper()
	var v T
	require.NoErrorf(t, json.Unmarshal(it.Payload, &v), "payload of %s", it.ID)
	return v
}

var errNoFrame = errors.New("no such frame")

// nextFrame reads conn until a frame matches or the deadline passes.
func nextFrame(ctx context.Context, conn runner.Conn, match func(runner.RunnerFrame) bool) (runner.RunnerFrame, []runner.RunnerFrame, error) {
	var seen []runner.RunnerFrame
	for {
		f, err := conn.Next(ctx)
		if err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				err = errNoFrame
			}
			return runner.RunnerFrame{}, seen, err
		}
		seen = append(seen, f)
		if match(f) {
			return f, seen, nil
		}
	}
}
