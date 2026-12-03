package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// ---- no transport is acquired under the policy gate ----
// (reviews/chat-wire-d039b30.md, blocking 1)
//
// The hub quarantines a machine whose new connection answers as another
// endpoint, and the quarantine takes the policy gate's write side. These
// tests give the manager a runner whose every acquisition is modelled on the
// hub's: a connection to a retargeted machine quarantines it through the
// fake gate's write side (fakeDispatchGate.transition), synchronously, before
// the acquisition returns. An acquisition made while the same goroutine holds
// the read side would therefore deadlock, and every test bounds what it waits
// for with a deadline, so a deadlock fails the test instead of hanging it.

var errRetargetQuarantined = errors.New("retarget: the machine is quarantined")

// retargetRunner wraps the fake runner with the hub's acquisition rules.
type retargetRunner struct {
	*fakeRunner
	gate *fakeDispatchGate

	mu          sync.Mutex
	retargeted  bool // a new connection reaches another endpoint
	quarantined bool // the hub recorded the quarantine: no more dials
	dials       int  // connections made (verified or not)
	quarantines int  // quarantines recorded (each under the write side)
	underGate   int  // acquisitions refused for a context marked WithGateHeld
	leaseStarts int  // Lease.Start calls that returned
	// afterEnsure, when set, runs after a lease's EnsureBinary succeeded,
	// with the lease (the test retargets the machine there).
	afterEnsure func(l *retargetLease)
	// ensureFails, when set, makes a lease's EnsureBinary fail after
	// running it (the connection is lost during the install).
	ensureFails func() bool
	// writeAcquires: a Conn.Write on a retargeted machine tries to acquire
	// a transport (as a client that redials a lost one would).
	writeAcquires bool
}

func newRetargetRunner(r *fakeRunner, g *fakeDispatchGate) *retargetRunner {
	return &retargetRunner{fakeRunner: r, gate: g}
}

// acquire is the hub's DialTarget: refused under the gate (the marked
// context), refused for a quarantined machine without dialling, and a
// connection that reaches another endpoint quarantines the machine under the
// gate's write side before returning.
func (r *retargetRunner) acquire(ctx context.Context) error {
	if runner.GateHeld(ctx) {
		r.mu.Lock()
		r.underGate++
		r.mu.Unlock()
		return runner.ErrAcquireUnderGate
	}
	r.mu.Lock()
	if r.quarantined {
		r.mu.Unlock()
		return errRetargetQuarantined
	}
	r.dials++
	retargeted := r.retargeted
	r.mu.Unlock()
	if !retargeted {
		return nil
	}
	r.gate.transition(true, func() {
		r.mu.Lock()
		r.quarantined = true
		r.quarantines++
		r.mu.Unlock()
	})
	return errRetargetQuarantined
}

func (r *retargetRunner) retarget() {
	r.mu.Lock()
	r.retargeted = true
	r.mu.Unlock()
}

func (r *retargetRunner) stats() (dials, quarantines, underGate, leaseStarts int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dials, r.quarantines, r.underGate, r.leaseStarts
}

// The per-target methods acquire a transport of their own each, as the
// production client's do.

func (r *retargetRunner) EnsureBinary(ctx context.Context, t runner.Target) (string, error) {
	if err := r.acquire(ctx); err != nil {
		return "", err
	}
	v, err := r.fakeRunner.EnsureBinary(ctx, t)
	// The same retarget point for a manager that installs without a lease
	// (so a regression to per-call acquisition meets the retarget too).
	r.mu.Lock()
	after := r.afterEnsure
	r.mu.Unlock()
	if err == nil && after != nil {
		after(&retargetLease{r: r, t: t})
	}
	return v, err
}

func (r *retargetRunner) Start(ctx context.Context, t runner.Target, spec runner.Spec) error {
	if err := r.acquire(ctx); err != nil {
		return err
	}
	return r.fakeRunner.Start(ctx, t, spec)
}

func (r *retargetRunner) Attach(ctx context.Context, t runner.Target, threadID string, after, gen int64) (runner.Conn, error) {
	if err := r.acquire(ctx); err != nil {
		return nil, err
	}
	c, err := r.fakeRunner.Attach(ctx, t, threadID, after, gen)
	if err != nil {
		return nil, err
	}
	return &retargetConn{Conn: c, r: r, threadID: threadID}, nil
}

// Lease acquires once; the lease's operations use that connection only.
func (r *retargetRunner) Lease(ctx context.Context, t runner.Target) (runner.Lease, error) {
	if err := r.acquire(ctx); err != nil {
		return nil, err
	}
	return &retargetLease{r: r, t: t}, nil
}

type retargetLease struct {
	r    *retargetRunner
	t    runner.Target
	mu   sync.Mutex
	dead bool // the connection was lost
}

func (l *retargetLease) kill() {
	l.mu.Lock()
	l.dead = true
	l.mu.Unlock()
}

func (l *retargetLease) alive() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.dead
}

var errLeaseLost = errors.New("retarget: the leased connection was lost")

func (l *retargetLease) EnsureBinary(ctx context.Context) (string, error) {
	if !l.alive() {
		return "", errLeaseLost
	}
	v, err := l.r.fakeRunner.EnsureBinary(ctx, l.t)
	l.r.mu.Lock()
	after, fails := l.r.afterEnsure, l.r.ensureFails
	l.r.mu.Unlock()
	if fails != nil && fails() {
		l.kill()
		return "", errLeaseLost
	}
	if err == nil && after != nil {
		after(l)
	}
	return v, err
}

func (l *retargetLease) Start(ctx context.Context, spec runner.Spec) error {
	defer func() {
		l.r.mu.Lock()
		l.r.leaseStarts++
		l.r.mu.Unlock()
	}()
	if !l.alive() {
		return errLeaseLost
	}
	return l.r.fakeRunner.Start(ctx, l.t, spec)
}

func (l *retargetLease) Close() {}

// retargetConn is an attachment; with writeAcquires, a write on a
// retargeted machine tries to acquire a transport, then reports the
// connection lost.
type retargetConn struct {
	runner.Conn
	r        *retargetRunner
	threadID string
}

func (c *retargetConn) Write(ctx context.Context, proc, id string, line json.RawMessage, redact []string) (int64, error) {
	c.r.mu.Lock()
	try := c.r.writeAcquires && c.r.retargeted
	c.r.mu.Unlock()
	if try {
		err := c.r.acquire(ctx)
		c.r.fakeRunner.breakConns(c.threadID)
		return 0, fmt.Errorf("%w: transport lost (%v)", runner.ErrWriteOutcomeUnknown, err)
	}
	return c.Conn.Write(ctx, proc, id, line, redact)
}

// withRetargetRunner rebuilds the manager on rr and gate g, with real short
// timers for its retries (a quarantined machine keeps failing to attach).
func withRetargetRunner(h *harness, rr *retargetRunner, g *fakeDispatchGate) {
	h.rebuild(func(c *Config) {
		c.Runners = rr
		c.DispatchGate = g.admit
		c.Backoff = func(int) time.Duration { return 2 * time.Millisecond }
		c.NewTimer = nil
	})
}

// within runs fn and fails the test if it has not returned after d: the
// deadline of every wait that a deadlock would make endless.
func within(t *testing.T, d time.Duration, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s did not return within %v (a lock cycle)", what, d)
	}
}

// assertGateUsable proves a policy transition (the write side) is not
// blocked: the launch or write that met the retarget holds nothing.
func assertGateUsable(t *testing.T, g *fakeDispatchGate) {
	t.Helper()
	within(t, 5*time.Second, "a policy transition after the retarget", func() { g.transition(true, nil) })
}

// A fresh launch whose machine is retargeted after the install, in the two
// places the retarget can be met: after EnsureBinary succeeded (the Start
// connection would be a new one), and during EnsureBinary. The Start runs on
// the lease taken before either gate question, so it never acquires under
// the gate; the leased connection being lost, Start fails without starting
// anything; the next attempt dials outside the gate, meets the other
// endpoint and records the quarantine. Bounded: the launch returns, no Start
// reaches the machine, the quarantine is recorded once, nothing was
// acquired under the gate, and a policy transition then completes promptly.
func TestLaunchRetargetQuarantinesOutsideTheGate(t *testing.T) {
	for _, at := range []string{"after EnsureBinary", "at EnsureBinary"} {
		t.Run(at, func(t *testing.T) {
			h := newHarness(t)
			g := &fakeDispatchGate{}
			rr := newRetargetRunner(h.r, g)
			switch at {
			case "after EnsureBinary":
				rr.afterEnsure = func(l *retargetLease) {
					rr.retarget()
					l.kill()
				}
			case "at EnsureBinary":
				rr.ensureFails = func() bool {
					rr.retarget()
					return true
				}
			}
			withRetargetRunner(h, rr, g)
			th := h.create(echoAgent())
			h.send(th.ID, "go")

			// waitFor's own deadline bounds this: a launch stuck in a lock
			// cycle never records the quarantine.
			waitFor(t, "the quarantine recorded", func() bool {
				_, q, _, _ := rr.stats()
				return q > 0
			})
			dials, q, under, leaseStarts := rr.stats()
			if q != 1 {
				t.Fatalf("%d quarantines recorded, want 1", q)
			}
			if under != 0 {
				t.Fatalf("%d acquisitions attempted under the gate", under)
			}
			if at == "after EnsureBinary" && leaseStarts != 1 {
				t.Fatalf("%d lease Starts returned, want 1", leaseStarts)
			}
			if n := startCalls(h); n != 0 {
				t.Fatalf("%d Start calls reached the machine", n)
			}
			if l := h.r.logOf(th.ID); len(l) != 0 {
				t.Fatalf("the runner has a log: %+v", l)
			}
			if dials < 2 {
				t.Fatalf("%d dials: the retarget was never met by a new connection", dials)
			}
			assertGateUsable(t, g)
			waitFor(t, "the thread offline", func() bool { return h.thread(th.ID).Offline })
			if n := startCalls(h); n != 0 {
				t.Fatalf("%d Start calls after the quarantine", n)
			}
		})
	}
}

// A write on a live attachment whose machine is retargeted, the write's
// transport trying to acquire a new connection (as one that redials would)
// while the sender holds the dispatch gate's read side. The acquisition is
// refused before dialling (the context is marked), so the quarantine is not
// attempted under the read side; the write's outcome is unknown, the
// attachment is dropped, and the reattach, holding no gate, meets the other
// endpoint and records the quarantine. The turn never reaches the agent and
// a policy transition then completes promptly.
func TestDispatchRetargetQuarantinesOutsideTheGate(t *testing.T) {
	h := newHarness(t)
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(h.r, g)
	rr.writeAcquires = true
	withRetargetRunner(h, rr, g)
	th := h.create(echoAgent())
	first := h.send(th.ID, "first")
	waitFor(t, "the first run completed", func() bool {
		r, err := h.st.GetRun(bg, first.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	starts := startCalls(h)

	rr.retarget()
	second := h.send(th.ID, "second")
	waitFor(t, "the quarantine recorded", func() bool {
		_, q, _, _ := rr.stats()
		return q > 0
	})
	_, q, under, _ := rr.stats()
	if q != 1 {
		t.Fatalf("%d quarantines recorded, want 1", q)
	}
	if under < 1 {
		t.Fatal("the write's acquisition was not refused under the gate")
	}
	assertGateUsable(t, g)
	turn := msgOfItem(th.ID, second.ItemID)
	for _, id := range h.r.writeIDs(th.ID) {
		if id == turn {
			t.Fatal("the turn reached the agent after the retarget")
		}
	}
	if n := startCalls(h); n != starts {
		t.Fatalf("%d Start calls after the retarget, want %d", n, starts)
	}
}

// The production client's guard: an acquisition with a context marked by
// WithGateHeld is refused before the acquirer is called, so nothing is
// dialled (and so nothing verified or quarantined). LeaseOf refuses it too
// for a client without leases.
func TestNoLeaseUnderTheGate(t *testing.T) {
	ctx := runner.WithGateHeld(context.Background())
	if _, err := runner.LeaseOf(ctx, newFakeRunner(), runner.Target{Host: "m1", User: "dev"}); !errors.Is(err, runner.ErrAcquireUnderGate) {
		t.Fatalf("LeaseOf under the gate: %v", err)
	}
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(newFakeRunner(), g)
	if _, err := runner.LeaseOf(ctx, rr, runner.Target{Host: "m1", User: "dev"}); !errors.Is(err, runner.ErrAcquireUnderGate) {
		t.Fatalf("Lease under the gate: %v", err)
	}
	if d, _, _, _ := rr.stats(); d != 0 {
		t.Fatalf("%d dials under the gate", d)
	}
}
