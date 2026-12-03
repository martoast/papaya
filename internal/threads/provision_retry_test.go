package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// ---- a runner whose agent cannot be started ----

// failRunner wraps the fake runner the way the first real run behaved
// (16-cutover.md F4): EnsureBinary and Start can fail on every call, and a
// Start that fails still leaves the thread's state directory behind, as the
// real papaya-runner does (it creates the directory before it execs the
// agent). An attach to such a thread does not get runner.ErrNotFound: it
// replays an empty stopped log (hello, synced) and the stream ends.
type failRunner struct {
	*fakeRunner
	mu        sync.Mutex
	ensureErr func(n int) error // nil: EnsureBinary succeeds; n counts calls from 1
	startErr  func(n int) error // nil: Start succeeds
	ensures   int
	starts    int
	dirs      map[string]bool // threads whose state directory exists
	open      int             // stopped connections not yet closed
}

func newFailRunner(r *fakeRunner) *failRunner {
	return &failRunner{fakeRunner: r, dirs: map[string]bool{}}
}

func (f *failRunner) EnsureBinary(ctx context.Context, t runner.Target) (string, error) {
	f.mu.Lock()
	f.ensures++
	n, fn := f.ensures, f.ensureErr
	f.mu.Unlock()
	if fn != nil {
		if err := fn(n); err != nil {
			return "", err
		}
	}
	return f.fakeRunner.EnsureBinary(ctx, t)
}

func (f *failRunner) Start(ctx context.Context, t runner.Target, spec runner.Spec) error {
	f.mu.Lock()
	f.starts++
	n, fn := f.starts, f.startErr
	f.dirs[spec.Thread] = true
	f.mu.Unlock()
	if fn != nil {
		if err := fn(n); err != nil {
			return err
		}
	}
	return f.fakeRunner.Start(ctx, t, spec)
}

func (f *failRunner) Attach(ctx context.Context, t runner.Target, threadID string, after, gen int64) (runner.Conn, error) {
	c, err := f.fakeRunner.Attach(ctx, t, threadID, after, gen)
	if !errors.Is(err, runner.ErrNotFound) {
		return c, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.dirs[threadID] {
		return nil, err
	}
	f.open++
	return &stoppedConn{f: f, thread: threadID}, nil
}

func (f *failRunner) setStartErr(fn func(int) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.startErr = fn
}

func (f *failRunner) counts() (ensures, starts, open int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ensures, f.starts, f.open
}

// stoppedConn is papaya-runner's attachStopped on a directory with an empty
// log: hello says stopped, the replay is empty, synced, then end of stream.
type stoppedConn struct {
	runner.Conn // nil: nothing else may be called on it
	f           *failRunner
	thread      string
	synced      bool
	once        sync.Once
}

func (c *stoppedConn) Hello() runner.RunnerFrame {
	return runner.RunnerFrame{Kind: "hello", Thread: c.thread, State: runner.StateStopped}
}

func (c *stoppedConn) Next(ctx context.Context) (runner.RunnerFrame, error) {
	if !c.synced {
		c.synced = true
		return runner.RunnerFrame{Kind: "synced"}, nil
	}
	return runner.RunnerFrame{}, io.EOF
}

func (c *stoppedConn) Write(context.Context, string, string, json.RawMessage, []string) (int64, error) {
	return 0, errors.New("stopped runner: nothing to write to")
}

func (c *stoppedConn) Stop(context.Context, string, bool) error { return runner.ErrStaleProcess }

func (c *stoppedConn) Close() error {
	c.once.Do(func() {
		c.f.mu.Lock()
		c.f.open--
		c.f.mu.Unlock()
	})
	return nil
}

func withFailRunner(h *harness, fr *failRunner) {
	h.rebuild(func(c *Config) {
		c.Runners = fr
		c.Backoff = nil
		c.Rand = func() float64 { return 0.5 }
	})
}

var errNoClaude = errors.New(`papaya-runner: start agent: exec: "claude": executable file not found in $PATH`)

// lastRun returns the thread's newest run.
func lastRun(h *harness, threadID string) agent.Run {
	rs := h.runs(threadID)
	if len(rs) == 0 {
		h.t.Fatal("no runs")
	}
	return rs[len(rs)-1]
}

// driveOutage fires the waits want in order. Before each it waits until the
// wait is armed and the actor has dropped every stopped connection, so the
// next attempt always starts from the same place.
func driveOutage(t *testing.T, h *harness, fr *failRunner, want []time.Duration) {
	t.Helper()
	for i, d := range want {
		waitFor(t, fmt.Sprintf("wait %d (%s) armed", i+1, d), func() bool {
			_, _, open := fr.counts()
			return h.timers.armed(d) == 1 && open == 0
		})
		if got := retryWaits(h); !slices.Equal(got, want[:i+1]) {
			t.Fatalf("waits %v, want %v", got, want[:i+1])
		}
		h.timers.fire(d)
	}
}

// settleFiring waits for cond, firing every wait of duration d armed
// meanwhile. When a start succeeds while the stopped runner's connection is
// still up, that connection's end schedules a reattach (detach), which only
// its timer makes; a test that does not care when it fires uses this.
func settleFiring(t *testing.T, h *harness, d time.Duration, what string, cond func() bool) {
	t.Helper()
	waitFor(t, what, func() bool {
		h.timers.fire(d)
		return cond()
	})
}

// checkOneNotice asserts one offline notice, announced once, that contains
// what.
func checkOneNotice(t *testing.T, h *harness, threadID, what string) agent.Item {
	t.Helper()
	notes := noticesOf(h, threadID, "offline")
	if len(notes) != 1 {
		t.Fatalf("%d offline notices, want 1: %+v", len(notes), notes)
	}
	if !strings.Contains(string(notes[0].Payload), what) {
		t.Fatalf("the notice says %s, want it to contain %q", notes[0].Payload, what)
	}
	return notes[0]
}

// The exact sequence of the first real run: the binary is installed, the agent
// is not found, one message waits. The waits follow the schedule, the thread
// says once why, the machine is dialled a bounded number of times, and after
// startFailLimit failures with the same reason the run fails with it; the
// thread then takes the next message, which starts the agent once it can.
func TestStartFailureBacksOffAndFailsTheRun(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	fr.startErr = func(int) error { return errNoClaude }
	withFailRunner(h, fr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")

	// One wait per failed start, startFailLimit-1 of them: the last failure
	// ends the run instead of waiting.
	want := []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms}
	driveOutage(t, h, fr, want)
	waitFor(t, "the run failed", func() bool { return lastRun(h, th.ID).Status == agent.RunFailed })

	ensures, starts, _ := fr.counts()
	if starts != startFailLimit || ensures != startFailLimit {
		t.Fatalf("%d starts, %d binaries ensured, want %d each", starts, ensures, startFailLimit)
	}
	// The first attempt attaches twice (no runner, then after the start);
	// every later one once. Far from one per second for two minutes.
	if attachCount(h) != startFailLimit+1 {
		t.Fatalf("%d attaches in all, want %d", attachCount(h), startFailLimit+1)
	}
	// The stopped runner's connection may end after the run failed; the
	// reattach it schedules finds nothing to do and dials nothing.
	waitFor(t, "the stopped connection dropped", func() bool { _, _, open := fr.counts(); return open == 0 })
	if got := retryWaits(h); len(got) > len(want) {
		if !slices.Equal(got, append(want, 225*ms)) {
			t.Fatalf("waits %v after the run failed", got)
		}
		h.timers.fire(225 * ms)
		title := "barrier"
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	}
	if n := attachCount(h); n != startFailLimit+1 {
		t.Fatalf("%d attaches after the run failed", n)
	}

	run := lastRun(h, th.ID)
	if run.Failure == nil || run.Failure.Class != agent.FailStartup ||
		!strings.Contains(run.Failure.Message, errNoClaude.Error()) ||
		!strings.Contains(run.Failure.Message, "send the message again") {
		t.Fatalf("run failure %+v", run.Failure)
	}
	tt := h.thread(th.ID)
	if tt.Status != agent.ThreadFailed || tt.ActiveRunID != "" || tt.LastError != run.Failure.Message {
		t.Fatalf("thread %s active %q last error %q", tt.Status, tt.ActiveRunID, tt.LastError)
	}
	note := checkOneNotice(t, h, th.ID, "stopped trying")
	// Written once while it kept trying, rewritten in place once when it
	// stopped: never once per attempt.
	if n := itemEvents(h, th.ID, note.ID); n != 2 {
		t.Fatalf("the notice was announced %d times, want 2", n)
	}
	// The failed run's turn is settled when the actor next looks at the
	// outbox, right after the run's batch (connect: a row of an ended run
	// starts no agent): the queue is not left holding it.
	waitFor(t, "the failed run's turn settled", func() bool {
		for _, r := range h.outbox(th.ID) {
			if r.State == store.OutboxPending {
				return false
			}
		}
		return true
	})

	// Fixed on the machine: the next message starts the agent and completes.
	fr.setStartErr(nil)
	h.send(th.ID, "two")
	settleFiring(t, h, 225*ms, "the second run done", func() bool {
		rs := h.runs(th.ID)
		return h.thread(th.ID).Status == agent.ThreadIdle && len(rs) == 2 && rs[1].Status == agent.RunCompleted
	})
	if n := len(noticesOf(h, th.ID, "offline")); n != 1 {
		t.Fatalf("%d offline notices after the run that worked", n)
	}
}

// The same with a binary upload that is refused every time.
func TestUploadFailureBacksOffAndFailsTheRun(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	refused := errors.New("refusing to install into /home/dev/.local/share/papaya/bin: parent /home/dev is writable by group or others")
	fr.ensureErr = func(int) error { return refused }
	withFailRunner(h, fr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")

	want := []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms}
	driveOutage(t, h, fr, want)
	waitFor(t, "the run failed", func() bool { return lastRun(h, th.ID).Status == agent.RunFailed })
	ensures, starts, _ := fr.counts()
	if ensures != startFailLimit || starts != 0 {
		t.Fatalf("%d binaries ensured, %d starts", ensures, starts)
	}
	// No state directory: every attempt attaches, provisions, and attaches
	// again to see whether a start raced it.
	if n := attachCount(h); n != 2*startFailLimit {
		t.Fatalf("%d attaches, want %d", n, startFailLimit)
	}
	if f := lastRun(h, th.ID).Failure; f == nil || !strings.Contains(f.Message, refused.Error()) {
		t.Fatalf("run failure %+v", f)
	}
	checkOneNotice(t, h, th.ID, "stopped trying")
}

// A machine that cannot be reached is not a failure to start: the run keeps
// waiting for it, the waits grow to the cap, one notice says why, and in two
// minutes of simulated time the machine is dialled about a dozen times, not
// a hundred.
func TestAttachFailureBacksOffWithOneNotice(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	withFailRunner(h, fr)
	h.r.mu.Lock()
	h.r.failAtt = 1000
	h.r.mu.Unlock()
	th := h.create(echoAgent())
	h.send(th.ID, "one")

	var want []time.Duration
	var simulated time.Duration
	for d := retryBase; simulated < 2*time.Minute; d = min(2*d, retryCap) {
		w := d - d/10 // the fixed jitter draw takes a tenth off
		want = append(want, w)
		simulated += w
	}
	driveOutage(t, h, fr, want)
	// The first attempt, then one per wait: the attempt after the last wait
	// is made at once.
	waitFor(t, "the attempt after the last wait", func() bool { return attachCount(h) == len(want)+1 })
	if len(want) > 12 {
		t.Fatalf("%d waits in two minutes", len(want))
	}

	if r := lastRun(h, th.ID); r.Status.Active() == false && r.Status != agent.RunQueued {
		t.Fatalf("the run ended (%s) while the machine was only unreachable", r.Status)
	}
	note := checkOneNotice(t, h, th.ID, "machine unreachable")
	if n := itemEvents(h, th.ID, note.ID); n != 1 {
		t.Fatalf("the notice was announced %d times for one unchanged reason", n)
	}
	if _, starts, _ := fr.counts(); starts != 0 {
		t.Fatalf("%d starts on an unreachable machine", starts)
	}
}

// An error whose text differs only by an embedded id, counter or duration is
// the same reason: no new notice, no rewrite, and it counts towards the limit.
func TestChangingIDInErrorIsTheSameReason(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	fr.startErr = func(n int) error {
		return fmt.Errorf("papaya-runner: start agent (request 7f3a%04x, attempt %d, after %dms): exec: \"claude\": executable file not found in $PATH", n*977, n, n*130)
	}
	withFailRunner(h, fr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	want := []time.Duration{225 * ms, 450 * ms}
	driveOutage(t, h, fr, want[:1])
	note := checkOneNotice(t, h, th.ID, "attempt 1,")
	waitFor(t, "wait 2 armed", func() bool {
		_, _, open := fr.counts()
		return h.timers.armed(want[1]) == 1 && open == 0
	})
	if n := itemEvents(h, th.ID, note.ID); n != 1 {
		t.Fatalf("the notice was rewritten (%d events) for a changed id only", n)
	}
	checkOneNotice(t, h, th.ID, "attempt 1,")

	// A reason that really changes rewrites the same notice in place.
	fr.setStartErr(func(int) error { return errors.New("papaya-runner: start agent: permission denied") })
	h.timers.fire(want[1])
	waitFor(t, "the notice rewritten", func() bool { return itemEvents(h, th.ID, note.ID) == 2 })
	checkOneNotice(t, h, th.ID, "permission denied")
}

// A message sent while the agent cannot be started is queued behind the
// waiting run: it leaves no line for the agent, so it does not cut the wait
// short and adds no attempt (the immediate retry of a command that needs the
// runner, retry.go kick, fires at most once per wait; that is pinned by
// TestCommandRetriesAtOnceOncePerWait). When the waiting run fails, the
// queued one is next and gets attempts of its own.
func TestStartFailureQueuedMessageAddsNoAttempt(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	fr.startErr = func(int) error { return errNoClaude }
	withFailRunner(h, fr)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	waitFor(t, "the first wait", func() bool {
		_, _, open := fr.counts()
		return h.timers.armed(225*ms) == 1 && open == 0
	})
	_, s0, _ := fr.counts()
	h.send(th.ID, "two")
	h.send(th.ID, "three")
	if _, s, _ := fr.counts(); s != s0 {
		t.Fatalf("queued messages started %d more attempts", s-s0)
	}
	if got := retryWaits(h); !slices.Equal(got, []time.Duration{225 * ms}) {
		t.Fatalf("waits %v", got)
	}
	// The first run fails after its attempts; "two" is next, judged afresh.
	driveOutage(t, h, fr, []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms})
	waitFor(t, "the first run failed and the second attempted", func() bool {
		rs := h.runs(th.ID)
		_, s, _ := fr.counts()
		return len(rs) == 3 && rs[0].Status == agent.RunFailed && s == startFailLimit+1
	})
	fr.setStartErr(nil)
	waitFor(t, "the second wait of the second run", func() bool {
		_, _, open := fr.counts()
		return h.timers.armed(225*ms) == 1 && open == 0
	})
	settleFiring(t, h, 225*ms, "both queued runs done", func() bool {
		rs := h.runs(th.ID)
		return rs[1].Status == agent.RunCompleted && rs[2].Status == agent.RunCompleted
	})
}
