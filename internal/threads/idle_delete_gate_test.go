package threads

import (
	"context"
	"slices"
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
// attach acquires with no gate held, so the quarantine it meets takes the
// gate's write side without a lock cycle. The machine's side cannot be
// confirmed, so the deletion stays pending (the thread marked, its runner
// state kept, the wait audited), nothing was acquired under the gate, and a
// policy transition completes promptly.
func TestDeleteMeetsAQuarantineOutsideTheGate(t *testing.T) {
	h := newHarness(t)
	g := &fakeDispatchGate{}
	rr := newRetargetRunner(h.r, g)
	managerOn(h, gateRunner{rr}, g)
	th := idleThread(t, h)

	rr.retarget()
	var out DeleteOutcome
	var err error
	within(t, 10*time.Second, "the deletion", func() { out, err = h.m.DeleteThread(context.Background(), alice, th.ID) })
	if err != nil {
		t.Fatal(err)
	}
	if out.Done {
		t.Fatal("the deletion completed without confirming the machine's side")
	}
	_, q, under, _ := rr.stats()
	if q != 1 || under != 0 {
		t.Fatalf("quarantines %d, acquisitions under the gate %d (want 1, 0)", q, under)
	}
	assertGateUsable(t, g)
	got := deleteAudit(t, h, th.ID)
	if !slices.Contains(got, "thread.delete.runner/unresolved/alice") || slices.Contains(got, "thread.delete/ok/alice") {
		t.Fatalf("audit %q", got)
	}
	if stored, err := h.st.GetThread(context.Background(), th.ID); err != nil || stored.DeletingAt == 0 {
		t.Fatalf("the thread is not kept marked: %+v, %v", stored, err)
	}
	if got := h.r.removedOf(); len(got) != 0 {
		t.Fatalf("runner state removed for %q", got)
	}
}
