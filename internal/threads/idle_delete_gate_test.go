package threads

import (
	"context"
	"errors"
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

// ---- idle close and deletion against the policy gate ----
// (release-0.4: the idle close, settle and delete paths of chat-core-b11
// meeting the lock order of chat-wire-r5)
//
// Idle close sends its hint on the thread's live attachment and deletion
// attaches and removes the runner's state with no gate held, so neither may
// ever acquire a transport under the gate; the launch that resumes a thread
// after an idle close is an ordinary launch: it runs on a lease and passes
// the launch gate with the stored authorisation of the row it is for.

// gateRunner is the retargeting runner whose RemoveState acquires a
// transport too, as the production client's does.
type gateRunner struct{ *retargetRunner }

func (r gateRunner) RemoveState(ctx context.Context, t runner.Target, threadID string) error {
	if err := r.acquire(ctx); err != nil {
		return err
	}
	return r.retargetRunner.RemoveState(ctx, t, threadID)
}

// managerOn rebuilds the harness's manager (its timers, idle time and
// clock) on runner rc and dispatch gate g.
func managerOn(h *harness, rc runner.Client, g *fakeDispatchGate) {
	h.m.Close()
	h.dispatchGate = g.admit
	m := New(Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: rc,
		Now: func() int64 { return testNow + h.clock.Load() }, NewID: h.newID,
		Backoff:        func(int) time.Duration { return h.backoff },
		NewTimer:       h.timers.newTimer,
		CommitGate:     h.commitGate,
		DispatchGate:   h.dispatchGate,
		IdleCloseAfter: h.idleClose,
		Machine:        h.machine,
	})
	h.t.Cleanup(m.Close)
	h.m = m
}

// closeIdle fires the idle timer, waits for the n-th hint and lets the
// runner close the process.
func closeIdle(t *testing.T, h *harness, threadID string, n int) {
	t.Helper()
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	if hs := waitHints(t, h, threadID, n); !hs[n-1].honoured {
		t.Fatalf("hint not honoured: %+v", hs[n-1])
	}
	if !h.r.idleClose(threadID) {
		t.Fatal("the runner did not close the process on the hint")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(threadID).RunnerProc == "" })
}

func askedSoFar(g *fakeDispatchGate) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.asked)
}

// After an idle close, the next message starts process N+1 on a lease taken
// outside the gate, asking the launch gate about that message's row with the
// authorisation stored with it; no acquisition is ever attempted under the
// gate (the hints travel on the attachment). When the gate refuses the row
// at the resume, nothing is started and the row is undeliverable, as for any
// launch.
func TestIdleCloseResumeIsAnOrdinaryGatedLaunch(t *testing.T) {
	h := idleHarness(t)
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(h.r, g)
	managerOn(h, gateRunner{rr}, g)
	th := idleThread(t, h)
	closeIdle(t, h, th.ID, 1)

	from := askedSoFar(g)
	second := h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	launches := launchQuestions(g, from)
	if len(launches) != 2 {
		t.Fatalf("%d launch questions for the resume, want 2: %+v", len(launches), launches)
	}
	turn := msgOfItem(th.ID, second.ItemID)
	for _, d := range launches {
		if d.RowID != turn || d.Kind != kindTurn || d.Authority != store.AuthorityPerson || d.Login != "alice" || d.Machine != "m1" {
			t.Fatalf("a launch question that is not the resumed turn as stored: %+v", d)
		}
	}
	if _, _, under, leaseStarts := rr.stats(); under != 0 || leaseStarts != 2 {
		t.Fatalf("acquisitions under the gate %d, lease Starts %d (want 0, 2)", under, leaseStarts)
	}
	if n := startCalls(h); n != 2 {
		t.Fatalf("%d Start calls, want 2", n)
	}

	// Closed again; this time the sender's authority is gone at the resume.
	closeIdle(t, h, th.ID, 2)
	g.refuse.Store(true)
	third := h.send(th.ID, "once more")
	turn = msgOfItem(th.ID, third.ItemID)
	waitFor(t, "the resumed turn refused", func() bool {
		return h.outboxByID(th.ID)[turn].State == store.OutboxUndeliverable
	})
	if n := startCalls(h); n != 2 {
		t.Fatalf("%d Start calls after a refused resume, want 2", n)
	}
	if _, _, under, _ := rr.stats(); under != 0 {
		t.Fatalf("%d acquisitions under the gate", under)
	}
}

// A deletion whose machine now answers as another endpoint: the deletion's
// attach (and its state removal) acquire with no gate held, so the
// quarantine they meet takes the gate's write side without a lock cycle. The
// deletion completes with the runner recorded unresolved, nothing was
// acquired under the gate, and a policy transition completes promptly.
func TestDeleteMeetsAQuarantineOutsideTheGate(t *testing.T) {
	h := newHarness(t)
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(h.r, g)
	managerOn(h, gateRunner{rr}, g)
	th := idleThread(t, h)

	rr.retarget()
	var err error
	within(t, 10*time.Second, "the deletion", func() { err = h.m.DeleteThread(context.Background(), alice, th.ID) })
	if err != nil {
		t.Fatal(err)
	}
	_, q, under, _ := rr.stats()
	if q != 1 || under != 0 {
		t.Fatalf("quarantines %d, acquisitions under the gate %d (want 1, 0)", q, under)
	}
	assertGateUsable(t, g)
	storeIsEmptyOf(t, h, th.ID)
	got := deleteAudit(t, h, th.ID)
	if !slices.Contains(got, "thread.delete.runner/unresolved/alice") || got[len(got)-1] != "thread.delete/ok/alice" {
		t.Fatalf("audit %q", got)
	}
	if _, err := h.st.GetThread(context.Background(), th.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the thread is still stored: %v", err)
	}
}

// fakeAttachDir is an Attachments with only the machine's directory: what a
// launch asks of it. The directory call records whether it was made with a
// context marked as holding the gate.
type fakeAttachDir struct {
	mu        sync.Mutex
	dirs      int
	underGate int
}

func (f *fakeAttachDir) Open(string) (io.ReadCloser, error) { return nil, errors.New("no files here") }

func (f *fakeAttachDir) RemoteDir(ctx context.Context, _ runner.Target, threadID string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dirs++
	if runner.GateHeld(ctx) {
		f.underGate++
		return "", runner.ErrAcquireUnderGate
	}
	return "/state/attachments/" + threadID, nil
}

func (f *fakeAttachDir) Place(context.Context, runner.Target, string, string, int64, io.Reader) error {
	return errors.New("no files here")
}

func (f *fakeAttachDir) Unplace(context.Context, runner.Target, string, string) error { return nil }

// The thread's attachments directory is added to every launch, the one that
// resumes the thread after an idle close included, and the launch spec
// rebuilt with it keeps the idle grace the hub gives the runner (release
// 0.4: chat-core-b12's launch flag on chat-core-b11's idle close). The
// directory is made with no gate held.
func TestEveryLaunchGetsTheAttachmentsDirAndTheIdleGrace(t *testing.T) {
	h := idleHarness(t)
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(h.r, g)
	att := &fakeAttachDir{}
	h.m.Close()
	h.dispatchGate = g.admit
	m := New(Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: gateRunner{rr},
		Now: func() int64 { return testNow + h.clock.Load() }, NewID: h.newID,
		Backoff:        func(int) time.Duration { return h.backoff },
		NewTimer:       h.timers.newTimer,
		DispatchGate:   h.dispatchGate,
		IdleCloseAfter: h.idleClose,
		Attachments:    att,
	})
	h.t.Cleanup(m.Close)
	h.m = m

	th := idleThread(t, h)
	closeIdle(t, h, th.ID, 1)
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)

	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 {
		t.Fatalf("%d launches, want 2 (the first and the resume)", len(specs))
	}
	want := "--add-dir /state/attachments/" + th.ID
	for i, sp := range specs {
		if !strings.Contains(strings.Join(sp.Argv, " "), want) {
			t.Fatalf("launch %d has no %q: %q", i+1, want, sp.Argv)
		}
		if sp.IdleCloseSec != idleGraceSec {
			t.Fatalf("launch %d: idle grace %d s, want %d s", i+1, sp.IdleCloseSec, idleGraceSec)
		}
	}
	att.mu.Lock()
	defer att.mu.Unlock()
	if att.dirs != 2 || att.underGate != 0 {
		t.Fatalf("directory made %d times (%d under the gate), want 2 (0)", att.dirs, att.underGate)
	}
}
