package threads

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// ---- a runner the test can tap: failing provisioning, withheld and injected frames ----

// tapRunner wraps the fake runner. EnsureBinary fails as long as ensureErrs
// has errors left; every connection it attaches can have its frames withheld
// (hold) and extra frames injected (inject).
type tapRunner struct {
	*fakeRunner
	mu         sync.Mutex
	ensureErrs []error
	held       bool
	wake       chan struct{} // closed and replaced on every change of held or injected
	conns      []*tapConn
}

func newTapRunner(r *fakeRunner) *tapRunner {
	return &tapRunner{fakeRunner: r, wake: make(chan struct{})}
}

func (t *tapRunner) EnsureBinary(ctx context.Context, tg runner.Target) (string, error) {
	t.mu.Lock()
	if len(t.ensureErrs) > 0 {
		err := t.ensureErrs[0]
		t.ensureErrs = t.ensureErrs[1:]
		t.mu.Unlock()
		return "", err
	}
	t.mu.Unlock()
	return t.fakeRunner.EnsureBinary(ctx, tg)
}

func (t *tapRunner) Attach(ctx context.Context, tg runner.Target, threadID string, after, gen int64) (runner.Conn, error) {
	c, err := t.fakeRunner.Attach(ctx, tg, threadID, after, gen)
	if err != nil {
		return nil, err
	}
	tc := &tapConn{Conn: c, t: t, frames: make(chan tapFrame), done: make(chan struct{})}
	go tc.read()
	t.mu.Lock()
	t.conns = append(t.conns, tc)
	t.mu.Unlock()
	return tc, nil
}

func (t *tapRunner) signal() {
	close(t.wake)
	t.wake = make(chan struct{})
}

// hold withholds (on) or releases the frames of every connection. A frame
// the runner produces after hold(true) returns reaches the manager only after
// hold(false).
func (t *tapRunner) hold(on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.held = on
	t.signal()
}

// inject queues a frame on the newest connection, ahead of the runner's.
func (t *tapRunner) inject(f runner.RunnerFrame) {
	t.mu.Lock()
	defer t.mu.Unlock()
	c := t.conns[len(t.conns)-1]
	c.injected = append(c.injected, f)
	t.signal()
}

type tapFrame struct {
	f   runner.RunnerFrame
	err error
}

type tapConn struct {
	runner.Conn
	t        *tapRunner
	frames   chan tapFrame
	done     chan struct{}
	once     sync.Once
	injected []runner.RunnerFrame // guarded by t.mu
	stash    *tapFrame            // read while held; only Next touches it
}

func (c *tapConn) read() {
	for {
		f, err := c.Conn.Next(context.Background())
		select {
		case c.frames <- tapFrame{f: f, err: err}:
		case <-c.done:
			return
		}
		if err != nil {
			return
		}
	}
}

func (c *tapConn) Next(ctx context.Context) (runner.RunnerFrame, error) {
	for {
		c.t.mu.Lock()
		if len(c.injected) > 0 {
			f := c.injected[0]
			c.injected = c.injected[1:]
			c.t.mu.Unlock()
			return f, nil
		}
		held, wake := c.t.held, c.t.wake
		c.t.mu.Unlock()
		if !held && c.stash != nil {
			fr := *c.stash
			c.stash = nil
			return fr.f, fr.err
		}
		var src chan tapFrame
		if !held && c.stash == nil {
			src = c.frames
		}
		select {
		case fr := <-src:
			c.t.mu.Lock()
			held = c.t.held
			c.t.mu.Unlock()
			if !held {
				return fr.f, fr.err
			}
			c.stash = &fr // produced after the hold: kept until it is released
		case <-wake:
		case <-ctx.Done():
			return runner.RunnerFrame{}, ctx.Err()
		}
	}
}

func (c *tapConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// ---- harness additions ----

// rebuild replaces the harness's manager with one whose configuration edit
// has adjusted.
func (h *harness) rebuild(edit func(*Config)) {
	h.m.Close()
	cfg := Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: h.r,
		Now: func() int64 { return testNow }, NewID: h.newID,
		Backoff:  func(int) time.Duration { return h.backoff },
		NewTimer: h.timers.newTimer,
	}
	edit(&cfg)
	m := New(cfg)
	h.t.Cleanup(m.Close)
	h.m = m
}

// withBackoff rebuilds the manager on tr with the default backoff and a
// fixed jitter draw of one half (each wait is 0.9 of the nominal one).
func withBackoff(h *harness, tr *tapRunner) {
	h.rebuild(func(c *Config) {
		c.Runners = tr
		c.Backoff = nil
		c.Rand = func() float64 { return 0.5 }
	})
}

// retryWaits lists, in order, the durations of every timer the manager made
// that is not one of its other deadlines.
func retryWaits(h *harness) []time.Duration {
	h.timers.mu.Lock()
	defer h.timers.mu.Unlock()
	var out []time.Duration
	for _, t := range h.timers.timers {
		switch t.d {
		case quietFlushWait, 30 * time.Second, defaultStopConfirmTimeout, defaultIdleCloseAfter:
		default:
			out = append(out, t.d)
		}
	}
	return out
}

// noticesOf returns the thread's notices whose id has the given kind.
func noticesOf(h *harness, threadID, kind string) []agent.Item {
	var out []agent.Item
	for _, it := range h.items(threadID) {
		if strings.HasPrefix(it.ID, threadID+"/notice:"+kind+":") {
			out = append(out, it)
		}
	}
	return out
}

// itemEvents counts the events that announced item id.
func itemEvents(h *harness, threadID, id string) int {
	n := 0
	for _, ev := range h.events(threadID) {
		if ev.Kind == agent.EventItem && strings.Contains(string(ev.Payload), `"id":"`+id+`"`) {
			n++
		}
	}
	return n
}

func attachCount(h *harness) int {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	return len(h.r.attaches)
}

const ms = time.Millisecond

// ---- B. retries wait, longer and longer ----

// Repeated attach failures wait 250 ms doubling to 30 s, each wait shortened
// by the jitter (here a fixed tenth), the thread says once why it is not
// connected, and a connection that catches up resets the schedule.
func TestReconnectBacksOffAndResets(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	withBackoff(h, tr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	if got := retryWaits(h); len(got) != 0 {
		t.Fatalf("waits before any failure: %v", got)
	}
	h.r.mu.Lock()
	h.r.failAtt = 9
	h.r.mu.Unlock()
	before := attachCount(h)
	h.r.breakConns(th.ID)

	want := []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms, 3600 * ms, 7200 * ms, 14400 * ms, 27 * time.Second, 27 * time.Second, 27 * time.Second}
	for i, d := range want {
		waitFor(t, fmt.Sprintf("wait %d (%s) armed", i+1, d), func() bool { return h.timers.armed(d) == 1 })
		if got := retryWaits(h); !slices.Equal(got, want[:i+1]) {
			t.Fatalf("waits %v, want %v", got, want[:i+1])
		}
		if n := attachCount(h) - before; n != i {
			t.Fatalf("%d attaches during wait %d", n, i+1)
		}
		h.timers.fire(d)
	}
	waitFor(t, "the thread online again", func() bool { return !h.thread(th.ID).Offline })
	if n := attachCount(h) - before; n != 10 {
		t.Fatalf("%d attaches, want 10", n)
	}
	// One notice for the outage, shown once, then cleared when the
	// connection caught up (2 events: never one per attempt).
	notes := noticesOf(h, th.ID, "offline")
	if len(notes) != 1 || !strings.Contains(string(notes[0].Payload), `"level":"cleared"`) {
		t.Fatalf("offline notices: %+v", notes)
	}
	if n := itemEvents(h, th.ID, notes[0].ID); n != 2 {
		t.Fatalf("the notice was announced %d times, want shown once and cleared once", n)
	}

	// Caught up: the next failure waits the first wait again.
	h.r.breakConns(th.ID)
	waitFor(t, "the first wait again", func() bool { return h.timers.armed(225*ms) == 1 })
	if got := retryWaits(h); !slices.Equal(got, append(want, 225*ms)) {
		t.Fatalf("waits after a success: %v", got)
	}
	h.timers.fire(225 * ms)
	waitFor(t, "the thread online again", func() bool { return !h.thread(th.ID).Offline })
	if n := len(noticesOf(h, th.ID, "offline")); n != 1 {
		t.Fatalf("%d offline notices after a reattach that worked at once", n)
	}
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
}

// A command that needs the runner cuts the wait short, once per wait; a
// second one in the same wait does not, and the wait after a timer-driven
// retry can be cut short again.
func TestCommandRetriesAtOnceOncePerWait(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	withBackoff(h, tr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.mu.Lock()
	h.r.failAtt = 100
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "the first wait", func() bool { return h.timers.armed(225*ms) == 1 })

	gen := func() int64 { return h.thread(th.ID).AttachGen }
	model := func(name string) {
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &name})
		// A command with no line for the agent does not retry; when it is
		// answered, the actor has finished with the command before it.
		title := "barrier " + name
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	}
	g0 := gen()
	model("m2")
	if g := gen(); g != g0+1 {
		t.Fatalf("attach generations %d -> %d: the command did not retry at once", g0, g)
	}
	waitFor(t, "the next wait", func() bool { return h.timers.armed(450*ms) == 1 })
	if n := h.timers.armed(225 * ms); n != 0 {
		t.Fatalf("the wait the command cut short is still armed (%d)", n)
	}
	model("m3")
	if g := gen(); g != g0+1 {
		t.Fatalf("a second command in the same wait retried again (generation %d)", g)
	}
	h.timers.fire(450 * ms)
	waitFor(t, "the timer's retry", func() bool { return gen() == g0+2 && h.timers.armed(900*ms) == 1 })
	model("m4")
	if g := gen(); g != g0+3 {
		t.Fatalf("a command in the next wait did not retry at once (generation %d)", g)
	}
	waitFor(t, "the wait after it", func() bool { return h.timers.armed(1800*ms) == 1 })
	if got := retryWaits(h); !slices.Equal(got, []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms}) {
		t.Fatalf("waits %v", got)
	}
}

// No runner for the thread is not a failure: the first message provisions
// one and attaches, with no wait and no notice.
func TestNotFoundProvisionsWithoutBackoff(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	withBackoff(h, tr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	specs, ensured, _ := h.r.counts()
	if specs != 1 || ensured != 1 {
		t.Fatalf("%d starts, %d binaries ensured", specs, ensured)
	}
	if got := retryWaits(h); len(got) != 0 {
		t.Fatalf("waits: %v", got)
	}
	if n := len(noticesOf(h, th.ID, "offline")); n != 0 || h.thread(th.ID).Offline {
		t.Fatalf("%d offline notices, offline %v", n, h.thread(th.ID).Offline)
	}
	if n := attachCount(h); n != 2 {
		t.Fatalf("%d attaches, want 2 (not found, then the started runner)", n)
	}
}

// A provisioning that fails waits like any other failure, and the thread
// says why.
func TestProvisioningFailureBacksOff(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	withBackoff(h, tr)
	cause := errors.New("no space left on the machine")
	tr.ensureErrs = []error{cause, cause}
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	waitFor(t, "the first wait", func() bool { return h.timers.armed(225*ms) == 1 })
	notes := noticesOf(h, th.ID, "offline")
	if len(notes) != 1 || !strings.Contains(string(notes[0].Payload), "prepare runner: "+cause.Error()) {
		t.Fatalf("notices: %+v", notes)
	}
	h.timers.fire(225 * ms)
	waitFor(t, "the second wait", func() bool { return h.timers.armed(450*ms) == 1 })
	h.timers.fire(450 * ms)
	h.waitIdle(th.ID, 1)
	if got := retryWaits(h); !slices.Equal(got, []time.Duration{225 * ms, 450 * ms}) {
		t.Fatalf("waits %v", got)
	}
	specs, ensured, _ := h.r.counts()
	if specs != 1 || ensured != 1 {
		t.Fatalf("%d starts, %d binaries ensured", specs, ensured)
	}
	if n := itemEvents(h, th.ID, notes[0].ID); n != 2 {
		t.Fatalf("the notice was announced %d times, want shown once and cleared once", n)
	}
	if got := noticesOf(h, th.ID, "offline"); len(got) != 1 || !strings.Contains(string(got[0].Payload), `"level":"cleared"`) {
		t.Fatalf("after the start succeeded: %+v", got)
	}
}

// An outage shorter than OutageNoticeAfter (a hub restart while machines are
// verified again) shows no notice at all; one that lasts longer shows one,
// and a later outage reuses that one notice instead of adding another.
func TestShortOutageShowsNoNotice(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	h.rebuild(func(c *Config) {
		c.Runners, c.Backoff, c.Rand = tr, nil, func() float64 { return 0.5 }
		c.OutageNoticeAfter = time.Hour // the test clock stands still: never reached
	})
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.mu.Lock()
	h.r.failAtt = 3
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	for _, d := range []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms} { // 3 failures, then the 4th attach works
		waitFor(t, "wait "+d.String(), func() bool { return h.timers.armed(d) == 1 })
		h.timers.fire(d)
	}
	waitFor(t, "online again", func() bool { return !h.thread(th.ID).Offline })
	if notes := noticesOf(h, th.ID, "offline"); len(notes) != 0 {
		t.Fatalf("a short outage left notices: %+v", notes)
	}
}

// ---- E. an error frame no request claimed ----

// An unmatched error that does not make the connection unusable (here a stop
// refused as stale, as an older client reports it) is logged and shown once
// and the connection is kept; a terminal one still drops it.
func TestUnmatchedErrorFrameKeepsTheConnection(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	var mu sync.Mutex
	var logs []string
	h.rebuild(func(c *Config) {
		c.Runners = tr
		c.Logf = func(format string, args ...any) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, fmt.Sprintf(format, args...))
		}
	})
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	attaches, lastSeq := attachCount(h), h.thread(th.ID).LastSeq

	stale := runner.RunnerFrame{Kind: "err", Msg: runner.ErrStaleProcess.Error()}
	tr.inject(stale)
	tr.inject(stale)
	h.send(th.ID, "two") // its lines come after the injected frames on the same connection
	h.waitIdle(th.ID, 2)

	if n := attachCount(h); n != attaches {
		t.Fatalf("%d attaches after the error, want %d: the connection was dropped", n, attaches)
	}
	for _, ev := range h.events(th.ID) {
		if ev.Kind == agent.EventThread && ev.Seq > lastSeq && strings.Contains(string(ev.Payload), `"offline":true`) {
			t.Fatal("the thread went offline")
		}
	}
	notes := noticesOf(h, th.ID, "runner-error")
	if len(notes) != 1 || !strings.Contains(string(notes[0].Payload), runner.ErrStaleProcess.Error()) {
		t.Fatalf("notices: %+v", notes)
	}
	mu.Lock()
	got := slices.Clone(logs)
	mu.Unlock()
	if len(got) != 1 || !strings.Contains(got[0], runner.ErrStaleProcess.Error()) {
		t.Fatalf("logged %q", got)
	}

	for i, e := range terminalRunnerErrs {
		attaches := attachCount(h)
		tr.inject(runner.RunnerFrame{Kind: "err", Msg: e.Error()})
		waitFor(t, "a fresh attach after "+e.Error(), func() bool { return attachCount(h) == attaches+1 })
		h.send(th.ID, fmt.Sprintf("after %d", i))
		h.waitIdle(th.ID, 3+i)
	}
	if n := len(noticesOf(h, th.ID, "runner-error")); n != 1 {
		t.Fatalf("%d runner-error notices: terminal errors are not reported as unmatched", n)
	}
}
