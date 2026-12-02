package threads

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/store"
)

// ---- N. retirement fences the manager's own send queue ----

// An answer that is still in the manager's hands, paused just before
// Conn.Write, when a Fatal commits, is never written, even when the sender is
// released before the stop of the retired process has completed.
func TestRetirementWithholdsARowStillQueuedInTheManager(t *testing.T) {
	h := newHarness(t)
	stopGate := make(chan struct{})
	h.r.mu.Lock()
	h.r.stopGate = stopGate
	h.r.mu.Unlock()

	var mu sync.Mutex
	target := ""
	isTarget := func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return id != "" && id == target
	}
	reached, release := make(chan struct{}), make(chan struct{})
	decided := make(chan bool, 1)
	// Cleanups run last-in first-out: this one frees a paused sender before
	// the harness closes the manager, should the test fail on the way.
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	h.m.beforeHandoff = func(id string) {
		if isTarget(id) {
			close(reached)
			select {
			case <-release:
			case <-ended:
			}
		}
	}
	h.m.afterHandoff = func(id string, handed bool) {
		if isTarget(id) {
			decided <- handed
		}
	}

	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp := "resp:" + req.ID
	mu.Lock()
	target = resp
	mu.Unlock()
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer with the sender, before its last check", reached)

	h.r.emit(th.ID, violation)
	waitFor(t, "the retirement committed", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable && strings.HasPrefix(r.Reason, reasonRetired(""))
	})
	waitFor(t, "the stop sent and held", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	close(release)
	var handed bool
	select {
	case handed = <-decided:
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the sender's last check")
	}
	if handed {
		t.Fatal("the sender handed the answer to the transport after the retirement")
	}
	h.r.mu.Lock()
	stopped := h.r.stopsDone
	h.r.mu.Unlock()
	if stopped != 0 {
		t.Fatal("setup: the stop completed before the sender was released")
	}

	close(stopGate)
	waitFor(t, "the first run failed", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again") // the sender writes in order: this proves the answer's job is done
	h.waitIdle(th.ID, 2)
	h.r.mu.Lock()
	var calls int
	for _, w := range h.r.writes {
		if w.id == resp {
			calls++
		}
	}
	h.r.mu.Unlock()
	if calls != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("%d Write calls for the answer", calls)
	}
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxUndeliverable || !strings.Contains(r.Reason, "reused a request id") {
		t.Fatalf("answer row %+v", r)
	}
}

// waitClosed fails the test if ch is not closed within the deadline, rather
// than hanging it.
func waitClosed(t *testing.T, what string, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(15 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// ---- O. reconnect looks at what runs before starting anything ----

// holdNextTurn holds the next turn's write before the runner logs it, and
// stops the hub: the turn is a pending row in the store.
func holdNextTurn(t *testing.T, h *harness, threadID, text string) string {
	t.Helper()
	gate := h.r.addHook(&writeHook{match: func(_ string, line json.RawMessage) bool { return hubKind(line) == "user/" },
		beforeLog: make(chan struct{}), once: true})
	ack := h.send(threadID, text)
	waitClosed(t, "the held turn", gate.reached)
	h.m.Close()
	id := msgOfItem(threadID, ack.ItemID)
	if r := h.outboxByID(threadID)[id]; r.State != store.OutboxPending {
		t.Fatalf("setup: held row %+v", r)
	}
	return id
}

func (r *fakeRunner) counts() (specs, ensured, refusals int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.specs), r.ensured, r.startRefusals
}

func TestReconnectToALiveAgentDoesNotStartIt(t *testing.T) {
	h := newHarness(t)
	rec := newRecAdapter(claude.Adapter{})
	h.adapter = rec
	h.m.Close()
	h.m = h.newManager()
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.mu.Lock()
	procSeq := h.r.threads[th.ID].procSeq
	h.r.mu.Unlock()
	turn := holdNextTurn(t, h, th.ID, "two")
	specs, ensured, _ := h.r.counts()

	rec.reset()
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	h.waitIdle(th.ID, 2)
	if s, e, refused := h.r.counts(); s != specs || e != ensured || refused != 0 {
		t.Fatalf("Start called %d times (%d refused as already running), EnsureBinary %d times", s-specs, refused, e-ensured)
	}
	if !slices.Contains(rec.fed(), procSeq) {
		t.Fatalf("the log was not replayed from the running process's start (%d): fed %v", procSeq, rec.fed())
	}
	n := 0
	for _, l := range h.r.logOf(th.ID) {
		if l.ID == turn {
			n++
		}
	}
	if n != 1 || len(h.r.writesTo(th.ID, "run1.1")) != 3 {
		t.Fatalf("the pending turn was delivered %d times; writes %v", n, h.r.writesTo(th.ID, "run1.1"))
	}
	if r := h.outboxByID(th.ID)[turn]; r.State != store.OutboxSent {
		t.Fatalf("turn row %+v", r)
	}
}

func TestForeignLogIsRefusedBeforeAnyStart(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	turn := holdNextTurn(t, h, th.ID, "two")
	// The machine's runner state was lost and recreated; nothing runs in it.
	h.r.replaceLog(th.ID)
	h.r.exit(th.ID, "exit", 0)
	specs, ensured, _ := h.r.counts()

	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the thread failed as replaced", func() bool {
		got := h.thread(th.ID)
		return got.Status == agent.ThreadFailed && got.LastError == msgLogReplaced
	})
	if s, e, refused := h.r.counts(); s != specs || e != ensured || refused != 0 {
		t.Fatalf("provisioned against a foreign log: %d starts, %d binary checks", s-specs, e-ensured)
	}
	if loggedAt(h, th.ID, turn) != 0 {
		t.Fatal("the pending turn was written into the foreign log")
	}
}

// ---- P. quiet lines advance the stored cursor ----

var keepAlive = jsonLine(map[string]any{"type": "keep_alive"})

// quietSetup runs one turn and returns the harness, the thread and its stored
// sequences after it.
func quietSetup(t *testing.T) (*harness, recAdapter, agent.Thread) {
	t.Helper()
	h := newHarness(t)
	rec := newRecAdapter(claude.Adapter{})
	h.adapter = rec
	h.m.Close()
	h.m = h.newManager()
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	got := h.thread(th.ID)
	if end := int64(len(h.r.logOf(th.ID))); got.RunnerSeq != end {
		t.Fatalf("setup: runner_seq %d after the turn, log ends at %d", got.RunnerSeq, end)
	}
	return h, rec, got
}

// emitQuiet logs n lines that change nothing and waits until the session has
// applied them; it returns the sequence of the last.
func emitQuiet(t *testing.T, h *harness, rec recAdapter, threadID string, n int) int64 {
	t.Helper()
	for range n {
		h.r.emit(threadID, keepAlive)
	}
	last := int64(len(h.r.logOf(threadID)))
	waitFor(t, "the quiet lines applied", func() bool { return slices.Contains(rec.fed(), last) })
	return last
}

func TestQuietLinesAdvanceTheStoredCursor(t *testing.T) {
	t.Run("stored before the hub stops", func(t *testing.T) {
		h, rec, before := quietSetup(t)
		last := emitQuiet(t, h, rec, before.ID, 5)
		if got := h.thread(before.ID); got.RunnerSeq != before.RunnerSeq || got.LastSeq != before.LastSeq {
			t.Fatalf("five quiet lines were stored one by one or made visible: runner_seq %d, last_seq %d", got.RunnerSeq, got.LastSeq)
		}
		h.r.mu.Lock()
		attaches := len(h.r.attaches)
		h.r.mu.Unlock()
		h.m.Close()
		if got := h.thread(before.ID).RunnerSeq; got != last {
			t.Fatalf("runner_seq %d after the hub stopped, want %d", got, last)
		}
		h.m = h.newManager()
		snapshotOf(t, h, before.ID)
		waitFor(t, "the new hub's attach", func() bool {
			h.r.mu.Lock()
			defer h.r.mu.Unlock()
			return len(h.r.attaches) > attaches
		})
		h.r.mu.Lock()
		after := h.r.attaches[attaches]
		h.r.mu.Unlock()
		if after != last {
			t.Fatalf("the next attach starts after %d, want %d (the last quiet line)", after, last)
		}
		if got := h.thread(before.ID).LastSeq; got != before.LastSeq {
			t.Fatalf("quiet lines produced events: last_seq %d, was %d", got, before.LastSeq)
		}
	})

	t.Run("stored after at most 64 lines", func(t *testing.T) {
		h, rec, before := quietSetup(t)
		emitQuiet(t, h, rec, before.ID, maxQuietLines-1)
		if got := h.thread(before.ID).RunnerSeq; got != before.RunnerSeq {
			t.Fatalf("runner_seq %d after %d quiet lines, want it still at %d", got, maxQuietLines-1, before.RunnerSeq)
		}
		last := emitQuiet(t, h, rec, before.ID, 1)
		waitFor(t, "the progress stored", func() bool { return h.thread(before.ID).RunnerSeq == last })
		if got := h.thread(before.ID).LastSeq; got != before.LastSeq {
			t.Fatalf("a visible change was committed: last_seq %d, was %d", got, before.LastSeq)
		}
	})

	t.Run("stored after the wait", func(t *testing.T) {
		h, rec, before := quietSetup(t)
		last := emitQuiet(t, h, rec, before.ID, 1)
		waitFor(t, "the wait armed", func() bool { return h.timers.armed(quietFlushWait) == 1 })
		if got := h.thread(before.ID).RunnerSeq; got != before.RunnerSeq {
			t.Fatalf("runner_seq %d before the wait", got)
		}
		h.timers.fire(quietFlushWait)
		waitFor(t, "the progress stored", func() bool { return h.thread(before.ID).RunnerSeq == last })
	})
}

// ---- Q. a thread is created whole or not at all ----

// announceFails fails the batch that announces a new thread.
type announceFails struct {
	store.Store
	fail atomic.Bool
}

func (s *announceFails) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if len(b.Audit) == 1 && b.Audit[0].Action == "thread.create" && s.fail.CompareAndSwap(true, false) {
		return nil, errors.New("disk full")
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

func TestCreateThreadLeavesNothingWhenTheAnnouncementFails(t *testing.T) {
	h := newHarness(t)
	fs := &announceFails{Store: h.mem}
	fs.fail.Store(true)
	h.st = fs
	h.m.Close()
	h.m = h.newManager()
	spec := ThreadSpec{Machine: "m1", Cwd: "/p", Agent: agent.KindClaude, Name: "builder"}
	if _, err := h.m.CreateThread(bg, alice, spec); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("create with a failing announcement: %v", err)
	}
	ts, err := h.mem.ListThreads(bg, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	if err != nil || len(ts) != 0 {
		t.Fatalf("threads left behind: %+v (%v)", ts, err)
	}
	if _, err := h.mem.GetThreadByName(bg, "alice", "builder"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the name is still taken: %v", err)
	}
	th, err := h.m.CreateThread(bg, alice, spec)
	if err != nil {
		t.Fatalf("a retry with the same spec: %v", err)
	}
	if evs := h.events(th.ID); len(evs) != 1 || evs[0].Seq != th.LastSeq {
		t.Fatalf("events of the retried thread: %+v", evs)
	}
}
