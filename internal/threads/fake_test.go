package threads

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads/memstore"
)

// ---- a fake runner: an in-memory log per thread ----

const fakeRunnerID = "run1"

func lineTime(seq int64) int64 { return 1_700_000_000_000 + seq*10 }

// agentScript decides what the "agent" writes after a hub line was written to
// it. It is called with the runner's lock held.
type agentScript interface {
	onHub(line json.RawMessage) []json.RawMessage
}

type fakeWrite struct {
	thread, id, proc string
	deduped          bool
	refused          bool // runner.ErrClosing: never logged or written
}

type fakeThread struct {
	// inject holds frames the next Next returns before following the log
	// (an mcp_call, injectMCP).
	inject     []runner.RunnerFrame
	log        []runner.Line
	logID      string // the log's identity, as hello reports it
	proc       string
	procSeq    int64 // seq of the running process's start record
	starts     int
	written    map[string]int64  // write id -> seq of its hub line, once written
	loggedProc map[string]string // write id -> process it was logged for
	changed    chan struct{}     // closed and replaced on every change
	script     agentScript
	conns      []*fakeConn
	// The runner's idle close (12 R6): eligible once it honoured an idle
	// hint, cleared by anything appended to the log; closing from the
	// moment it decided to close until the exit is logged, during which a
	// write is refused with runner.ErrClosing.
	eligible bool
	closing  bool
}

func (t *fakeThread) notify() {
	close(t.changed)
	t.changed = make(chan struct{})
}

func (t *fakeThread) append(l runner.Line) int64 {
	t.eligible = false // any write or line clears the idle hint, as the runner does
	l.Seq = int64(len(t.log)) + 1
	l.Time = lineTime(l.Seq)
	t.log = append(t.log, l)
	t.notify()
	return l.Seq
}

func (t *fakeThread) event(ev runner.Event) int64 {
	b, _ := json.Marshal(ev)
	return t.append(runner.Line{Src: runner.SrcRunner, Line: b, Proc: ev.Proc})
}

// writeHook lets a test hold a write (before or after it is logged) or make
// the agent process die in the middle of it.
type writeHook struct {
	match       func(id string, line json.RawMessage) bool
	beforeLog   chan struct{} // closed by the test to let the write proceed
	afterLog    chan struct{} // closed by the test to let the ack return
	reached     chan struct{} // closed by the fake when the write reaches the hook
	dieBeforeWr bool          // log the line, then the process exits without "written"
	exitFirst   bool          // the process exits (an idle close) just before the write arrives
	once        bool
	used        bool
}

type fakeRunner struct {
	mu sync.Mutex
	// mcpResults records every MCPResult; onMCPResult, when set, is called
	// with it (outside the lock) and its error returned.
	mcpResults  []fakeMCPResult
	onMCPResult func(id string, payload json.RawMessage) error
	// holdable: the runner offers Hold (runner.SSHClient.Hold); events
	// records "hold", "attach" and "release" in order.
	holdable bool
	events   []string
	threads  map[string]*fakeThread
	specs    []runner.Spec
	ensured  int
	writes   []fakeWrite
	attaches []int64 // afterSeq of every attach
	gens     []int64
	failAtt  int // the next n attaches fail with a network error
	hooks    []*writeHook
	stops    []string // the process each Conn.Stop named
	// holdStops: Conn.Stop is recorded but the process keeps running until
	// the test ends it with exit.
	holdStops bool
	// stopGate, when set, holds every Conn.Stop after it is recorded until the
	// test closes it; only then does the stop act, on whatever runs by then.
	stopGate chan struct{}
	// stopsDone counts the stops that have returned, after the gate.
	stopsDone int
	// onAttach, when set, is called (without the lock) with the generation of
	// every attach before it is served.
	onAttach func(threadID string, gen int64)
	// startRefusals counts the starts refused because the agent was running.
	startRefusals int
	// hints records every idle hint received; onHint, when set, is called
	// (without the lock) before a hint is judged.
	hints  []fakeHint
	onHint func(threadID string)
	// unreachable: the machine cannot be reached at all (Attach and
	// RemoveState fail). removed lists the threads whose state was removed.
	unreachable bool
	removed     []string
	// The runner's own stop (Client.Stop: papaya-runner stop), which
	// answers only once the agent's whole process group has drained.
	// survivor: a descendant of the agent outlives it, so a graceful stop is
	// not confirmed; a forced one kills it, unless stubborn. cliStops lists
	// every call as "<thread>" or "<thread>/force".
	survivor map[string]bool
	stubborn bool
	cliStops []string
	// keepState: the runner refuses RemoveState (its removal is not
	// confirmed) and the state stays.
	keepState bool
	// binMissing: the papaya-runner executable is missing on the machine:
	// every runner command fails with runner.ErrRunnerMissing, until
	// EnsureBinary installs it again, which it does unless reinstallFails.
	binMissing, reinstallFails bool
	// uninspectable: the runner runs but cannot look at the thread's state
	// (runner.ErrUninspectable).
	uninspectable bool
	// endOnExit: as the real runner does, a connection ends once it has
	// delivered everything and no process runs: the daemon exits with its
	// agent process, closing every connection after the exit record, and an
	// attach to a stopped runner ends after its replay.
	endOnExit bool
	// credCap: hello advertises the credential channel (runner.CapCred).
	// creds records every SetCredential; credErr, when set, refuses the next
	// ones with it.
	credCap bool
	creds   []fakeCred
	credErr error
}

// fakeCred is one credential hand-over as the runner received it: writes is
// how many writes the runner had received before it.
type fakeCred struct {
	thread, proc, token string
	expires             int64
	writes              int
}

// fakeHint is one idle hint as the runner received it, and whether it was
// honoured.
type fakeHint struct {
	thread, proc string
	seq          int64
	ok, honoured bool
}

func newFakeRunner() *fakeRunner { return &fakeRunner{threads: map[string]*fakeThread{}} }

func (r *fakeRunner) thread(id string) *fakeThread {
	t, ok := r.threads[id]
	if !ok {
		t = &fakeThread{logID: "log-" + id, written: map[string]int64{}, loggedProc: map[string]string{}, changed: make(chan struct{})}
		r.threads[id] = t
	}
	return t
}

func (r *fakeRunner) setScript(threadID string, s agentScript) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.thread(threadID).script = s
}

func (r *fakeRunner) addHook(h *writeHook) *writeHook {
	h.reached = make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks = append(r.hooks, h)
	return h
}

func (r *fakeRunner) hookFor(id string, line json.RawMessage) *writeHook {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, h := range r.hooks {
		if (!h.once || !h.used) && h.match(id, line) {
			h.used = true
			return h
		}
	}
	return nil
}

func (r *fakeRunner) EnsureBinary(context.Context, runner.Target) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ensured++
	if r.unreachable {
		return "", errors.New("fake: machine unreachable")
	}
	if r.binMissing && r.reinstallFails {
		return "", errors.New("fake: the install folder cannot be written")
	}
	r.binMissing = false
	return "fake", nil
}

// cliErr is the answer every runner command gets before it reaches the
// thread's state: the machine unreachable, the executable missing, the state
// uninspectable. The caller holds r.mu.
func (r *fakeRunner) cliErr() error {
	switch {
	case r.unreachable:
		return errors.New("fake: machine unreachable")
	case r.binMissing:
		return fmt.Errorf("fake: exit status 127: %w", runner.ErrRunnerMissing)
	case r.uninspectable:
		return fmt.Errorf("%w: permission denied", runner.ErrUninspectable)
	}
	return nil
}

// errAlreadyRunning is what the fake's Start returns for a thread whose agent
// is running. The real runner does not promise a typed outcome there (it
// refuses, or changes nothing), so the manager must never rely on Start to
// tell it what runs: it looks at hello first.
var errAlreadyRunning = errors.New("fake: the agent is already running")

// Start starts the agent. It refuses when the agent is already running, so a
// manager that calls Start without first looking at what runs fails here.
func (r *fakeRunner) Start(_ context.Context, _ runner.Target, spec runner.Spec) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.specs = append(r.specs, spec)
	t := r.thread(spec.Thread)
	if t.proc != "" {
		r.startRefusals++
		return errAlreadyRunning
	}
	t.starts++
	t.proc = fmt.Sprintf("%s.%d", fakeRunnerID, t.starts)
	t.procSeq = t.event(runner.Event{Event: runner.EventStart, Proc: t.proc})
	return nil
}

// Hold is runner.SSHClient.Hold: one transport held until release.
func (r *fakeRunner) Hold(context.Context, runner.Target) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.holdable {
		return nil, errors.New("no hold")
	}
	r.events = append(r.events, "hold")
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			r.events = append(r.events, "release")
			r.mu.Unlock()
		})
	}, nil
}

func (r *fakeRunner) Attach(_ context.Context, _ runner.Target, threadID string, afterSeq, gen int64) (runner.Conn, error) {
	r.mu.Lock()
	r.events = append(r.events, "attach")
	hook := r.onAttach
	r.mu.Unlock()
	if hook != nil {
		hook(threadID, gen)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attaches = append(r.attaches, afterSeq)
	r.gens = append(r.gens, gen)
	if err := r.cliErr(); err != nil {
		return nil, err
	}
	if r.failAtt > 0 {
		r.failAtt--
		return nil, errors.New("fake: machine unreachable")
	}
	t, ok := r.threads[threadID]
	if !ok || len(t.log) == 0 {
		return nil, runner.ErrNotFound
	}
	c := &fakeConn{r: r, threadID: threadID, after: afterSeq, pos: afterSeq, closed: make(chan struct{})}
	t.conns = append(t.conns, c)
	return c, nil
}

// List lists the threads that have runner state.
func (r *fakeRunner) List(context.Context, runner.Target) ([]runner.ThreadInfo, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unreachable || r.binMissing {
		return nil, r.cliErr()
	}
	var out []runner.ThreadInfo
	for id, t := range r.threads {
		if len(t.log) == 0 {
			continue
		}
		info := runner.ThreadInfo{Thread: id, State: runner.StateStopped, LastSeq: int64(len(t.log))}
		if t.proc != "" {
			info.State = runner.StateRunning
		}
		out = append(out, info)
	}
	return out, nil
}

// Stop is the runner's own stop: it stops what runs and answers success
// only once nothing of the agent is left (survivor, stubborn).
func (r *fakeRunner) Stop(_ context.Context, _ runner.Target, threadID string, force bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.cliErr(); err != nil {
		return err
	}
	t, ok := r.threads[threadID]
	if !ok || len(t.log) == 0 {
		return runner.ErrNotFound
	}
	call := threadID
	if force {
		call += "/force"
	}
	r.cliStops = append(r.cliStops, call)
	if t.proc != "" {
		if r.holdStops {
			return errors.New("fake: stop unconfirmed: the agent is still running")
		}
		reason := "exit"
		if force {
			reason = "killed"
		}
		t.exit(reason, 0)
	}
	if r.survivor[threadID] {
		if !force || r.stubborn {
			return errors.New("fake: stop unconfirmed: process group still active")
		}
		delete(r.survivor, threadID)
	}
	return nil
}

func (r *fakeRunner) cliStopsOf() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.cliStops)
}

func (r *fakeRunner) removedOf() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.removed)
}

func (r *fakeRunner) attachCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.attaches)
}

// RemoveState is `papaya-runner remove`: it removes the thread's runner
// state (its log and process records) only when nothing of it runs (no
// process, no surviving descendant), and answers ErrNotFound for a thread
// with no state. removed lists every call that reached the runner.
func (r *fakeRunner) RemoveState(_ context.Context, _ runner.Target, threadID string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.cliErr(); err != nil {
		return err
	}
	r.removed = append(r.removed, threadID)
	t, ok := r.threads[threadID]
	switch {
	case !ok || len(t.log) == 0:
		return runner.ErrNotFound
	case r.keepState:
		return errors.New("fake: remove refused: the removal could not be confirmed")
	case t.proc != "" || r.survivor[threadID]:
		return errors.New("fake: remove refused: the agent's process group has not drained")
	}
	delete(r.threads, threadID)
	return nil
}

// exit ends the thread's agent process.
func (r *fakeRunner) exit(threadID, reason string, code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	if t.proc == "" {
		return
	}
	t.exit(reason, code)
}

func (t *fakeThread) exit(reason string, code int) {
	t.event(runner.Event{Event: runner.EventExit, Proc: t.proc, Reason: reason, Code: code})
	t.proc, t.procSeq, t.closing = "", 0, false
}

// beginIdleClose is the runner's idle timer firing: if the hint still
// holds, the runner starts closing the process and reports true. Writes are
// refused from then on until endIdleClose logs the exit.
func (r *fakeRunner) beginIdleClose(threadID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	if !t.eligible || t.proc == "" {
		return false
	}
	t.eligible, t.closing = false, true
	return true
}

// endIdleClose logs the exit of the process being closed.
func (r *fakeRunner) endIdleClose(threadID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	if t.closing && t.proc != "" {
		t.exit("idle", 0)
	}
}

// idleClose is beginIdleClose then endIdleClose.
func (r *fakeRunner) idleClose(threadID string) bool {
	if !r.beginIdleClose(threadID) {
		return false
	}
	r.endIdleClose(threadID)
	return true
}

// hintsOf returns the idle hints the thread's runner received.
func (r *fakeRunner) hintsOf(threadID string) []fakeHint {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []fakeHint
	for _, h := range r.hints {
		if h.thread == threadID {
			out = append(out, h)
		}
	}
	return out
}

// running reports the thread's running process ("" when none).
func (r *fakeRunner) running(threadID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.thread(threadID).proc
}

// replaceLog gives the thread a new log with another identity, as a runner
// whose state directory was lost and recreated would, and drops every
// connection. The new log holds a process that says something.
func (r *fakeRunner) replaceLog(threadID string, lines ...json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	for _, c := range t.conns {
		c.broken = true
	}
	t.conns = nil
	t.log, t.logID = nil, "log-replaced-"+threadID
	t.written, t.loggedProc = map[string]int64{}, map[string]string{}
	t.starts++
	t.proc = fmt.Sprintf("%s.%d", "other", t.starts)
	t.procSeq = t.event(runner.Event{Event: runner.EventStart, Proc: t.proc})
	for _, l := range lines {
		t.append(runner.Line{Src: runner.SrcAgent, Line: l, Proc: t.proc})
	}
}

// deliver does on the runner's side what a write does, with no hub connected:
// log the hub line, write it to the agent, let the script answer. It stands
// for a write the hub handed over just before it went down.
func (r *fakeRunner) deliver(threadID, id string, line json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	seq := t.append(runner.Line{Src: runner.SrcHub, Line: bytes.Clone(line), ID: id, Proc: t.proc})
	t.loggedProc[id] = t.proc
	t.event(runner.Event{Event: runner.EventWritten, ID: id, Proc: t.proc})
	t.written[id] = seq
	if t.script != nil {
		for _, out := range t.script.onHub(line) {
			t.append(runner.Line{Src: runner.SrcAgent, Line: out, Proc: t.proc})
		}
	}
}

// logOnly logs a hub line the way the runner does before writing it, and
// nothing more: the write never completes.
func (r *fakeRunner) logOnly(threadID, id string, line json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	t.append(runner.Line{Src: runner.SrcHub, Line: bytes.Clone(line), ID: id, Proc: t.proc})
	t.loggedProc[id] = t.proc
}

func (r *fakeRunner) stopsOf() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.stops)
}

// writesTo returns the write ids that reached the agent process proc.
func (r *fakeRunner) writesTo(threadID, proc string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.writes {
		if w.thread == threadID && w.proc == proc && !w.deduped && !w.refused {
			out = append(out, w.id)
		}
	}
	return out
}

// refusedWrites returns the write ids the runner refused while it closed the
// thread's process.
func (r *fakeRunner) refusedWrites(threadID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.writes {
		if w.thread == threadID && w.refused {
			out = append(out, w.id)
		}
	}
	return out
}

// emit logs a line from the agent, as if it had written it on its own.
func (r *fakeRunner) emit(threadID string, line json.RawMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	t.append(runner.Line{Src: runner.SrcAgent, Line: line, Proc: t.proc})
}

// breakConns makes every open connection of the thread fail, as a dropped
// SSH channel would.
func (r *fakeRunner) breakConns(threadID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t := r.thread(threadID)
	for _, c := range t.conns {
		c.broken = true
	}
	t.conns = nil
	t.notify()
}

func (r *fakeRunner) logOf(threadID string) []runner.Line {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.thread(threadID).log)
}

func (r *fakeRunner) writeIDs(threadID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, w := range r.writes {
		if w.thread == threadID {
			out = append(out, w.id)
		}
	}
	return out
}

type fakeConn struct {
	r        *fakeRunner
	threadID string
	after    int64 // the cursor the attach asked for
	pos      int64 // seq of the last line sent
	synced   bool
	broken   bool
	closed   chan struct{}
	once     sync.Once
}

func (c *fakeConn) Hello() runner.RunnerFrame {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	t := c.r.thread(c.threadID)
	hello := runner.RunnerFrame{Kind: "hello", Thread: c.threadID, LastSeq: int64(len(t.log)), Proc: t.proc, LogID: t.logID,
		ProcSeq: t.procSeq, ResumeSeq: t.resumeSeq(c.after)}
	if c.r.credCap {
		hello.Caps = []string{runner.CapCred}
	}
	return hello
}

// SetCredential is runner.CredentialConn: held for the running process only.
func (c *fakeConn) SetCredential(_ context.Context, proc, _, token string, expiresAt int64) error {
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	if !c.r.credCap {
		return runner.ErrCredUnsupported
	}
	if c.r.credErr != nil {
		return c.r.credErr
	}
	t := c.r.thread(c.threadID)
	if t.proc == "" || proc != t.proc {
		return runner.ErrStaleProcess
	}
	n := 0
	for _, w := range c.r.writes {
		if w.thread == c.threadID && !w.refused {
			n++
		}
	}
	c.r.creds = append(c.r.creds, fakeCred{thread: c.threadID, proc: proc, token: token, expires: expiresAt, writes: n})
	return nil
}

// resumeSeq is hello's ResumeSeq for an attach after the cursor: the sequence
// of the start record of the process the first line after it belongs to, or
// 0 when there is no such line or it belongs to no process.
func (t *fakeThread) resumeSeq(after int64) int64 {
	if after < 0 || after >= int64(len(t.log)) || t.log[after].Proc == "" {
		return 0
	}
	proc := t.log[after].Proc
	for _, l := range t.log[:after+1] {
		var ev runner.Event
		if l.Src == runner.SrcRunner && json.Unmarshal(l.Line, &ev) == nil && ev.Event == runner.EventStart && ev.Proc == proc {
			return l.Seq
		}
	}
	return 0
}

// Next replays the log after the attach point, sends "synced", then follows.
func (c *fakeConn) Next(ctx context.Context) (runner.RunnerFrame, error) {
	for {
		c.r.mu.Lock()
		if c.broken {
			c.r.mu.Unlock()
			return runner.RunnerFrame{}, errors.New("fake: connection lost")
		}
		t := c.r.thread(c.threadID)
		if c.pos < int64(len(t.log)) {
			l := t.log[c.pos]
			c.pos++
			c.r.mu.Unlock()
			return runner.RunnerFrame{Kind: "line", Seq: l.Seq, Time: l.Time, Src: l.Src, Line: l.Line, ID: l.ID, Proc: l.Proc}, nil
		}
		if !c.synced {
			c.synced = true
			c.r.mu.Unlock()
			return runner.RunnerFrame{Kind: "synced", Seq: c.pos}, nil
		}
		if len(t.inject) > 0 {
			fr := t.inject[0]
			t.inject = t.inject[1:]
			c.r.mu.Unlock()
			return fr, nil
		}
		if c.r.endOnExit && t.proc == "" {
			c.broken = true
			c.r.mu.Unlock()
			return runner.RunnerFrame{}, io.EOF
		}
		ch := t.changed
		c.r.mu.Unlock()
		select {
		case <-ch:
		case <-c.closed:
			return runner.RunnerFrame{}, errors.New("fake: closed")
		case <-ctx.Done():
			return runner.RunnerFrame{}, ctx.Err()
		}
	}
}

// Write logs the hub line, writes it to the "agent" (its "written" record),
// lets the script answer, and returns the hub line's sequence. A write id
// already written is acknowledged again without being applied.
func (c *fakeConn) Write(ctx context.Context, proc, id string, line json.RawMessage, redact []string) (int64, error) {
	h := c.r.hookFor(id, line)
	if h != nil {
		close(h.reached)
		if h.beforeLog != nil {
			select {
			case <-h.beforeLog:
			case <-ctx.Done():
				return 0, ctx.Err()
			}
		}
	}
	c.r.mu.Lock()
	t := c.r.thread(c.threadID)
	if h != nil && h.exitFirst && t.proc != "" {
		t.exit("idle", 0)
	}
	if t.closing {
		// The runner refuses a write while it closes the process, before
		// logging anything (12 R6).
		c.r.writes = append(c.r.writes, fakeWrite{thread: c.threadID, id: id, proc: proc, refused: true})
		c.r.mu.Unlock()
		return 0, runner.ErrClosing
	}
	if seq, ok := t.written[id]; ok {
		c.r.writes = append(c.r.writes, fakeWrite{thread: c.threadID, id: id, proc: proc, deduped: true})
		c.r.mu.Unlock()
		return seq, nil
	}
	if lp, ok := t.loggedProc[id]; ok && lp != t.proc {
		c.r.mu.Unlock()
		return 0, runner.ErrStaleProcess // logged for a process that is gone; never written
	}
	if t.proc == "" || proc != t.proc {
		c.r.mu.Unlock()
		return 0, runner.ErrStaleProcess
	}
	c.r.writes = append(c.r.writes, fakeWrite{thread: c.threadID, id: id, proc: proc})
	seq := t.append(runner.Line{Src: runner.SrcHub, Line: bytes.Clone(line), ID: id, Proc: proc})
	t.loggedProc[id] = proc
	if h != nil && h.dieBeforeWr {
		t.exit("exit", 1)
		c.r.mu.Unlock()
		return 0, runner.ErrStopped
	}
	t.event(runner.Event{Event: runner.EventWritten, ID: id, Proc: proc})
	t.written[id] = seq
	if t.script != nil {
		for _, out := range t.script.onHub(line) {
			t.append(runner.Line{Src: runner.SrcAgent, Line: out, Proc: proc})
		}
	}
	c.r.mu.Unlock()
	if h != nil && h.afterLog != nil {
		select {
		case <-h.afterLog:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	return seq, nil
}

// SetIdleOK judges an idle hint as the runner does: true is honoured only for
// the running process, with the log still ending at seq, and while nothing
// is being closed; false clears it.
func (c *fakeConn) SetIdleOK(_ context.Context, ok bool, proc string, seq int64) error {
	c.r.mu.Lock()
	hook := c.r.onHint
	c.r.mu.Unlock()
	if hook != nil {
		hook(c.threadID)
	}
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	t := c.r.thread(c.threadID)
	honoured := ok && !t.closing && t.proc != "" && proc == t.proc && seq == int64(len(t.log))
	if ok {
		t.eligible = honoured
	} else {
		t.eligible = false
	}
	c.r.hints = append(c.r.hints, fakeHint{thread: c.threadID, proc: proc, seq: seq, ok: ok, honoured: honoured})
	return nil
}

func (c *fakeConn) Tail(context.Context, string, string, int64) error { return nil }

func (c *fakeConn) Untail(context.Context, string) error { return nil }

func (c *fakeConn) MCPResult(_ context.Context, id string, payload json.RawMessage) error {
	c.r.mu.Lock()
	c.r.mcpResults = append(c.r.mcpResults, fakeMCPResult{id: id, payload: append(json.RawMessage(nil), payload...)})
	hook := c.r.onMCPResult
	c.r.mu.Unlock()
	if hook != nil {
		return hook(id, payload)
	}
	return nil
}

type fakeMCPResult struct {
	id      string
	payload json.RawMessage
}

// injectMCP makes thread id's attached connection deliver an mcp_call.
func (r *fakeRunner) injectMCP(threadID, callID string, payload json.RawMessage) {
	r.mu.Lock()
	t := r.thread(threadID)
	t.inject = append(t.inject, runner.RunnerFrame{Kind: "mcp_call", ID: callID, Payload: payload})
	close(t.changed)
	t.changed = make(chan struct{})
	r.mu.Unlock()
}

func (r *fakeRunner) results() []fakeMCPResult {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]fakeMCPResult(nil), r.mcpResults...)
}

// Stop records the process it names, waits for the stop gate if there is
// one, and then, as the real runner does, refuses a stop that names a process
// other than the running one (runner.ErrStaleProcess) and stops nothing. An
// empty proc means whatever runs. Unless the runner holds stops, it kills the
// process: the runner logs its exit.
func (c *fakeConn) Stop(ctx context.Context, proc string, _ bool) error {
	c.r.mu.Lock()
	c.r.stops = append(c.r.stops, proc)
	gate := c.r.stopGate
	c.r.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.r.mu.Lock()
	defer c.r.mu.Unlock()
	c.r.stopsDone++
	t := c.r.thread(c.threadID)
	if t.proc == "" || (proc != "" && proc != t.proc) {
		return runner.ErrStaleProcess
	}
	if !c.r.holdStops {
		t.exit("killed", 137)
	}
	return nil
}

func (c *fakeConn) Close() error {
	c.once.Do(func() { close(c.closed) })
	return nil
}

// ---- the agent side, played from real recordings ----

type recLine struct {
	Dir  string          `json:"dir"`
	Line json.RawMessage `json:"line"`
}

const recordings = "../agent/claude/testdata"

func loadRecording(t *testing.T, name string) []recLine {
	t.Helper()
	f, err := os.Open(filepath.Join(recordings, name+".ndjson"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []recLine
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 32<<20)
	for sc.Scan() {
		var r recLine
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// hubKind names a host line's shape, to match it with the recording's.
func hubKind(line json.RawMessage) string {
	var m struct {
		Type     string `json:"type"`
		Priority string `json:"priority"`
		Request  struct {
			Subtype string `json:"subtype"`
		} `json:"request"`
	}
	_ = json.Unmarshal(line, &m)
	switch m.Type {
	case "user":
		return "user/" + m.Priority
	case "control_request":
		return "control_request/" + m.Request.Subtype
	}
	return m.Type
}

// player plays a recording as the agent: each hub line the manager sends is
// matched with the next host line of the recording, and the agent lines that
// followed it there are logged, with the recording's message uuids and our
// control request ids replaced by the ones the manager actually used. Where
// the recording waits for a host line (an answer, a steer), the player waits
// for the manager to send it.
type player struct {
	recs   []recLine
	pos    int
	ids    map[string]string
	misses []string
	loop   int // index of the first user line, to replay turns when the recording runs out
}

func newPlayer(t *testing.T, name string) *player {
	p := &player{recs: loadRecording(t, name), ids: map[string]string{}, loop: -1}
	for i, r := range p.recs {
		if r.Dir == "in" && hubKind(r.Line) == "user/" {
			p.loop = i
			break
		}
	}
	return p
}

func (p *player) onHub(line json.RawMessage) []json.RawMessage {
	if p.pos >= len(p.recs) && hubKind(line) == "user/" && p.loop >= 0 {
		p.pos = p.loop // another turn: play the first turn again
	}
	if p.pos >= len(p.recs) || p.recs[p.pos].Dir != "in" || hubKind(p.recs[p.pos].Line) != hubKind(line) {
		p.misses = append(p.misses, fmt.Sprintf("unexpected hub line %s at recording line %d", hubKind(line), p.pos))
		return nil
	}
	var rec, got struct {
		UUID      string `json:"uuid"`
		RequestID string `json:"request_id"`
	}
	_ = json.Unmarshal(p.recs[p.pos].Line, &rec)
	_ = json.Unmarshal(line, &got)
	if rec.UUID != "" {
		p.ids[rec.UUID] = got.UUID
	}
	if rec.RequestID != "" {
		p.ids[rec.RequestID] = got.RequestID
	}
	p.pos++
	var out []json.RawMessage
	for p.pos < len(p.recs) && p.recs[p.pos].Dir == "out" {
		out = append(out, rewrite(p.recs[p.pos].Line, p.ids))
		p.pos++
	}
	return out
}

// rewrite replaces every string value equal to a key of ids.
func rewrite(line json.RawMessage, ids map[string]string) json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		panic(err)
	}
	var walk func(any) any
	walk = func(x any) any {
		switch t := x.(type) {
		case string:
			if r, ok := ids[t]; ok {
				return r
			}
		case []any:
			for i := range t {
				t[i] = walk(t[i])
			}
		case map[string]any:
			for k := range t {
				t[k] = walk(t[k])
			}
		}
		return x
	}
	out, err := json.Marshal(walk(v))
	if err != nil {
		panic(err)
	}
	return out
}

// hostAnswer returns a field of the recording's host answer (the first
// control_response it sent), to answer exactly as the recording did.
func hostAnswer(t *testing.T, name string) (message string, answers map[string]string) {
	t.Helper()
	for _, r := range loadRecording(t, name) {
		if r.Dir != "in" || hubKind(r.Line) != "control_response" {
			continue
		}
		var m struct {
			Response struct {
				Response struct {
					Message      string `json:"message"`
					UpdatedInput struct {
						Answers map[string]string `json:"answers"`
					} `json:"updatedInput"`
				} `json:"response"`
			} `json:"response"`
		}
		if err := json.Unmarshal(r.Line, &m); err != nil {
			t.Fatal(err)
		}
		return m.Response.Response.Message, m.Response.Response.UpdatedInput.Answers
	}
	t.Fatalf("%s has no host answer", name)
	return "", nil
}

// scriptFunc is an agent written in the test.
type scriptFunc func(line json.RawMessage) []json.RawMessage

func (f scriptFunc) onHub(line json.RawMessage) []json.RawMessage { return f(line) }

func jsonLine(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// ---- harness ----

const testNow = 1_800_000_000_000

var (
	alice       = agent.Caller{Login: "alice", Node: "n-phone", NodeRole: agent.NodePerson, SessionExpiresAt: testNow + 3_600_000, Policy: 1}
	aliceWorker = agent.Caller{Login: "alice", Node: "n-desk", NodeRole: agent.NodeWorker, Policy: 1}
	bob         = agent.Caller{Login: "bob", Node: "n-bob", NodeRole: agent.NodePerson, SessionExpiresAt: testNow + 3_600_000, Policy: 1}
	admin       = agent.Caller{Login: "root", Admin: true, Node: "n-admin", NodeRole: agent.NodePerson, SessionExpiresAt: testNow + 3_600_000, Policy: 1}
)

type harness struct {
	t       *testing.T
	st      store.Store
	mem     *memstore.Store
	r       *fakeRunner
	m       *Manager
	n       *atomic.Int64
	adapter agent.Adapter
	backoff time.Duration // wait before every reconnect attempt
	timers  *fakeTimers   // the manager's deadlines: they fire only when the test says
	// commitGate is the manager's Config.CommitGate (nil: none).
	commitGate func(context.Context) (func(), bool)
	// dispatchGate is the manager's Config.DispatchGate (nil: none).
	dispatchGate func(context.Context, DispatchInfo) (func(), bool, string)
	// clock is how far, in milliseconds, the manager's clock has moved on
	// from testNow.
	clock atomic.Int64
	// idleClose is the manager's Config.IdleCloseAfter (0: its default).
	idleClose time.Duration
	// machine is the manager's Config.Machine (nil: none).
	machine func(string) MachineState
	// creds is the manager's Config.Credentials (nil: none).
	creds Credentials
	// adapters, when set, are the manager's adapters (default: Claude's
	// alone); switchCheck is its Config.SwitchCheck.
	adapters    map[string]agent.Adapter
	switchCheck func(context.Context, agent.Caller, agent.Thread, string, string) string
	// driverCheck is its Config.DriverCheck.
	driverCheck func(context.Context, agent.Caller, agent.Thread, agent.Driver) (string, string)
	// visible is its Config.Visible (nil: none).
	visible func(agent.Caller, agent.Thread) bool
	// rotationSeed is the manager's Config.RotationSeed (nil: none).
	rotationSeed func(context.Context, agent.Thread) string
	// mcp answers the agents' Papaya tool calls (Config.MCP).
	mcp MCPHandler
}

func newHarness(t *testing.T) *harness {
	mem := memstore.New()
	h := &harness{t: t, st: mem, mem: mem, r: newFakeRunner(), n: &atomic.Int64{}, adapter: claude.Adapter{}, timers: &fakeTimers{}}
	h.m = h.newManager()
	return h
}

func (h *harness) newID(prefix string) string {
	return fmt.Sprintf("%s-%06d", prefix, h.n.Add(1))
}

// newManager builds a manager on the harness's store and runner. Ids come
// from one counter for the whole test, so a second manager (a hub restart)
// never repeats an id.
func (h *harness) newManager() *Manager {
	adapters := h.adapters
	if adapters == nil {
		adapters = map[string]agent.Adapter{agent.KindClaude: h.adapter}
	}
	m := New(Config{
		Store: h.st, Adapters: adapters, Runners: h.r, SwitchCheck: h.switchCheck, DriverCheck: h.driverCheck, Visible: h.visible,
		Now: func() int64 { return testNow + h.clock.Load() }, NewID: h.newID,
		Backoff:        func(int) time.Duration { return h.backoff },
		NewTimer:       h.timers.newTimer,
		CommitGate:     h.commitGate,
		DispatchGate:   h.dispatchGate,
		IdleCloseAfter: h.idleClose,
		Machine:        h.machine,
		Credentials:    h.creds,
		RotationSeed:   h.rotationSeed,
		MCP:            h.mcp,
	})
	h.t.Cleanup(m.Close)
	return m
}

func (h *harness) create(script agentScript) agent.Thread {
	h.t.Helper()
	th, err := h.m.CreateThread(context.Background(), alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude})
	if err != nil {
		h.t.Fatal(err)
	}
	if script != nil {
		h.r.setScript(th.ID, script)
	}
	return th
}

func (h *harness) do(c agent.Caller, cmd agent.ClientCommand) agent.Ack {
	h.t.Helper()
	if cmd.ClientID == "" {
		cmd.ClientID = h.newID("c")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return h.m.Do(ctx, c, cmd)
}

func (h *harness) mustDo(c agent.Caller, cmd agent.ClientCommand) agent.Ack {
	h.t.Helper()
	ack := h.do(c, cmd)
	if !ack.OK {
		h.t.Fatalf("%s: %+v", cmd.Type, ack)
	}
	return ack
}

func (h *harness) send(threadID, text string) agent.Ack {
	h.t.Helper()
	return h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: threadID, Text: text})
}

func (h *harness) thread(id string) agent.Thread {
	h.t.Helper()
	th, err := h.st.GetThread(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return th
}

func (h *harness) runs(id string) []agent.Run {
	h.t.Helper()
	rs, err := h.st.ListRuns(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return rs
}

func (h *harness) items(id string) []agent.Item {
	h.t.Helper()
	its, _, err := h.st.ListItems(context.Background(), id, 0, "")
	if err != nil {
		h.t.Fatal(err)
	}
	return its
}

func (h *harness) item(id string) agent.Item {
	h.t.Helper()
	it, err := h.st.GetItem(context.Background(), id)
	if err != nil {
		h.t.Fatal(err)
	}
	return it
}

func (h *harness) events(id string) []agent.Event {
	h.t.Helper()
	evs, _, err := h.st.ListEventsAfter(context.Background(), id, 0, 0, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return evs
}

func (h *harness) pendingRequest(id string) agent.Request {
	h.t.Helper()
	var req agent.Request
	waitFor(h.t, "a pending request", func() bool {
		rs, err := h.st.ListPendingRequests(context.Background(), id)
		if err != nil || len(rs) == 0 {
			return false
		}
		req = rs[0]
		return true
	})
	return req
}

func (h *harness) waitIdle(id string, runs int) {
	h.t.Helper()
	waitFor(h.t, fmt.Sprintf("thread idle after %d runs", runs), func() bool {
		th := h.thread(id)
		rs := h.runs(id)
		return th.Status == agent.ThreadIdle && len(rs) == runs && !rs[len(rs)-1].Status.Active() && rs[len(rs)-1].Status != agent.RunQueued
	})
}

func (h *harness) outbox(threadID string) []store.OutboxEntry {
	h.t.Helper()
	rows, err := h.mem.ListOutbox(context.Background(), threadID)
	if err != nil {
		h.t.Fatal(err)
	}
	return rows
}

func (h *harness) outboxByID(threadID string) map[string]store.OutboxEntry {
	out := map[string]store.OutboxEntry{}
	for _, r := range h.outbox(threadID) {
		out[r.ID] = r
	}
	return out
}

// ---- timers the test fires ----

// fakeTimers makes the manager's timers. None fires by itself: a test fires
// the ones of a given duration, so nothing depends on how fast the machine is.
type fakeTimers struct {
	mu     sync.Mutex
	timers []*fakeTimer
}

type fakeTimer struct {
	d       time.Duration
	c       chan time.Time
	stopped bool
	fired   bool
	ts      *fakeTimers
}

func (ts *fakeTimers) newTimer(d time.Duration) Timer {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t := &fakeTimer{d: d, c: make(chan time.Time, 1), ts: ts}
	ts.timers = append(ts.timers, t)
	return t
}

func (t *fakeTimer) C() <-chan time.Time { return t.c }

func (t *fakeTimer) Stop() bool {
	t.ts.mu.Lock()
	defer t.ts.mu.Unlock()
	active := !t.stopped && !t.fired
	t.stopped = true
	return active
}

// armed counts the timers of duration d that are neither stopped nor fired.
func (ts *fakeTimers) armed(d time.Duration) int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	n := 0
	for _, t := range ts.timers {
		if t.d == d && !t.stopped && !t.fired {
			n++
		}
	}
	return n
}

// fire fires every armed timer of duration d and returns how many it fired.
func (ts *fakeTimers) fire(d time.Duration) int {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	n := 0
	for _, t := range ts.timers {
		if t.d == d && !t.stopped && !t.fired {
			t.fired = true
			t.c <- time.Unix(0, testNow*int64(time.Millisecond))
			n++
		}
	}
	return n
}

// ---- an adapter that records what its sessions are fed ----

// recAdapter wraps an adapter and records the sequence of every runner line
// given to a session it made.
type recAdapter struct {
	agent.Adapter
	mu   *sync.Mutex
	seqs *[]int64
}

func newRecAdapter(inner agent.Adapter) recAdapter {
	return recAdapter{Adapter: inner, mu: &sync.Mutex{}, seqs: &[]int64{}}
}

func (a recAdapter) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return recSession{Session: a.Adapter.NewSession(t, w), a: a}
}

func (a recAdapter) reset() {
	a.mu.Lock()
	defer a.mu.Unlock()
	*a.seqs = nil
}

func (a recAdapter) fed() []int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(*a.seqs)
}

type recSession struct {
	agent.Session
	a recAdapter
}

func (s recSession) Apply(l runner.Line) ([]agent.Update, error) {
	s.a.mu.Lock()
	*s.a.seqs = append(*s.a.seqs, l.Seq)
	s.a.mu.Unlock()
	return s.Session.Apply(l)
}

func (h *harness) misses(p *player) []string {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	return slices.Clone(p.misses)
}

// waitFor polls cond until it holds, failing the test after a deadline.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		<-tick.C
	}
}

// ---- comparing with the adapter's golden replay ----

type golden struct {
	Items    []agent.Item    `json:"items"`
	Requests []agent.Request `json:"requests"`
}

func compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	if len(raw) == 0 {
		return ""
	}
	var b bytes.Buffer
	if err := json.Compact(&b, raw); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// managerItem reports whether the manager, not the adapter, made the item.
func managerItem(threadID, id string) bool {
	return strings.HasPrefix(id, threadID+"/user:") || strings.HasPrefix(id, threadID+"/interrupt:") ||
		strings.HasPrefix(id, threadID+"/notice:")
}

// checkGolden compares the stored agent items and requests with the golden
// file of the adapter's own replay of the recording. The fake runner logs the
// recording exactly as the adapter's replay test lays it out, so positions,
// ids and times must agree; only the run and the answerer are the manager's.
func (h *harness) checkGolden(name, threadID string) {
	t := h.t
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(recordings, name+".golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.ReplaceAll(raw, []byte("t_test"), []byte(threadID))
	var g golden
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	var got []agent.Item
	for _, it := range h.items(threadID) {
		if !managerItem(threadID, it.ID) {
			got = append(got, it)
		}
	}
	if len(got) != len(g.Items) {
		t.Fatalf("%s: %d agent items stored, the recording implies %d", name, len(got), len(g.Items))
	}
	for i, want := range g.Items {
		have := got[i]
		if have.RunID == "" {
			t.Errorf("%s: item %s has no run", name, have.ID)
		}
		if compact(t, have.Payload) != compact(t, want.Payload) {
			t.Errorf("%s: item %s payload\n got %s\nwant %s", name, have.ID, have.Payload, want.Payload)
		}
		have.RunID, have.Payload, want.Payload = "", nil, nil
		if fmt.Sprintf("%+v", have) != fmt.Sprintf("%+v", want) {
			t.Errorf("%s: item differs\n got %+v\nwant %+v", name, have, want)
		}
	}
	for _, want := range g.Requests {
		have, err := h.st.GetRequest(context.Background(), want.ID)
		if err != nil {
			t.Fatalf("%s: request %s: %v", name, want.ID, err)
		}
		var ans agent.Response
		if len(have.Answer) > 0 {
			if err := json.Unmarshal(have.Answer, &ans); err != nil {
				t.Fatal(err)
			}
			ans.By = ""
			have.Answer = jsonLine(ans)
		}
		if compact(t, have.Answer) != compact(t, want.Answer) || compact(t, have.Payload) != compact(t, want.Payload) {
			t.Errorf("%s: request %s answer/payload\n got %s %s\nwant %s %s", name, want.ID, have.Answer, have.Payload, want.Answer, want.Payload)
		}
		if have.Status != want.Status || have.Kind != want.Kind || have.ItemID != want.ItemID || have.ResolvedAt != want.ResolvedAt {
			t.Errorf("%s: request %s: got %s/%s, want %s/%s", name, want.ID, have.Kind, have.Status, want.Kind, want.Status)
		}
	}
}

// ---- scripted agents ----

// echoAgent answers every control request with success and finishes every
// turn at once with one line of text.
func echoAgent() scriptFunc {
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Mode    string `json:"mode"`
			} `json:"request"`
		}
		_ = json.Unmarshal(line, &m)
		switch m.Type {
		case "control_request":
			resp := map[string]any{}
			if m.Request.Subtype == "set_permission_mode" {
				resp["mode"] = m.Request.Mode
			}
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": resp}})}
		case "user":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + m.UUID, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "done: " + m.UUID}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": m.UUID}),
			}
		}
		return nil
	}
}

// askOnce is echoAgent, except that the first turn it gets asks for
// permission to run a command (native request id "r1") and waits.
func askOnce() scriptFunc {
	echo := echoAgent()
	var turns int // the fake runner calls scripts with its lock held
	return func(line json.RawMessage) []json.RawMessage {
		if hubKind(line) != "user/" {
			return echo(line)
		}
		if turns++; turns > 1 {
			return echo(line)
		}
		var m struct {
			UUID string `json:"uuid"`
		}
		_ = json.Unmarshal(line, &m)
		return []json.RawMessage{
			jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
			canUseTool("r1", "tu1", "ls"),
		}
	}
}

func canUseTool(requestID, toolUseID, command string) json.RawMessage {
	return jsonLine(map[string]any{"type": "control_request", "request_id": requestID, "request": map[string]any{
		"subtype": "can_use_tool", "tool_name": "Bash", "input": map[string]any{"command": command}, "tool_use_id": toolUseID}})
}
