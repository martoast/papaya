package threads

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// settle sends thread.settle or thread.unsettle as alice.
func settle(h *harness, threadID string, on bool) agent.Ack {
	h.t.Helper()
	typ := agent.CmdThreadSettle
	if !on {
		typ = agent.CmdThreadUnsettle
	}
	return h.do(alice, agent.ClientCommand{Type: typ, ThreadID: threadID})
}

// A thread with nothing to do is settled, its idle agent closed at once
// (idle close turned off here, so the close is the settle's), and brought
// back by unsettle or by a new message. A thread with something working,
// queued or waiting is not settled.
func TestSettleAndUnsettle(t *testing.T) {
	h := newHarness(t)
	h.idleClose = -1
	h.m.Close()
	h.m = h.newManager()
	th := idleThread(t, h)

	if ack := settle(h, th.ID, true); !ack.OK {
		t.Fatalf("settle: %+v", ack)
	}
	if got := h.thread(th.ID); got.SettledAt == 0 || got.Status != agent.ThreadIdle {
		t.Fatalf("settled: %+v", got)
	}
	if hs := waitHints(t, h, th.ID, 1); !hs[0].honoured {
		t.Fatalf("the settled thread's agent was not hinted closed: %+v", hs[0])
	}
	if !h.r.idleClose(th.ID) {
		t.Fatal("not closed")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
	if ack := settle(h, th.ID, true); !ack.OK {
		t.Fatalf("settling a settled thread: %+v", ack)
	}

	if ack := settle(h, th.ID, false); !ack.OK || h.thread(th.ID).SettledAt != 0 {
		t.Fatalf("unsettle: %+v, %+v", ack, h.thread(th.ID))
	}
	if ack := settle(h, th.ID, true); !ack.OK || h.thread(th.ID).SettledAt == 0 {
		t.Fatalf("settle again: %+v", ack)
	}
	h.send(th.ID, "back to work")
	h.waitIdle(th.ID, 2)
	if got := h.thread(th.ID).SettledAt; got != 0 {
		t.Fatalf("a message left the thread settled (%d)", got)
	}
	audits, err := h.st.ListAudit(context.Background(), store.AuditFilter{ThreadID: th.ID})
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range audits {
		if e.Action == agent.CmdThreadSettle || e.Action == agent.CmdThreadUnsettle {
			n++
		}
	}
	if n != 4 {
		t.Fatalf("%d settle audit entries, want 4", n)
	}

	// Busy: a request waiting for an answer, then a queued message.
	busy := h.create(askOnce())
	h.send(busy.ID, "ls")
	h.pendingRequest(busy.ID)
	if ack := settle(h, busy.ID, true); ack.Code != CodeConflict || ack.Error != msgSettleBusy {
		t.Fatalf("settling a thread with a question open: %+v", ack)
	}
	h.send(busy.ID, "and then")
	waitFor(t, "a queued run", func() bool { return h.thread(busy.ID).QueuedCount == 1 })
	if ack := settle(h, busy.ID, true); ack.Code != CodeConflict {
		t.Fatalf("settling a thread with a queued message: %+v", ack)
	}
	if got := h.thread(busy.ID).SettledAt; got != 0 {
		t.Fatalf("a refused settle settled the thread (%d)", got)
	}
}

// storeIsEmptyOf checks that nothing of the thread is left in the memory
// store: the thread, its runs, items, requests, events, outbox rows and
// attachments.
func storeIsEmptyOf(t *testing.T, h *harness, threadID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := h.st.GetThread(ctx, threadID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("the thread is still stored: %v", err)
	}
	runs, _ := h.st.ListRuns(ctx, threadID)
	items, _, _ := h.st.ListItems(ctx, threadID, 0, "")
	reqs, _ := h.st.ListPendingRequests(ctx, threadID)
	evs, _, _ := h.st.ListEventsAfter(ctx, threadID, 0, 0, 0)
	rows, _ := h.st.ListOutbox(ctx, threadID)
	if len(runs)+len(items)+len(reqs)+len(evs)+len(rows) != 0 {
		t.Fatalf("left behind: %d runs, %d items, %d requests, %d events, %d outbox rows", len(runs), len(items), len(reqs), len(evs), len(rows))
	}
}

// deleteAudit lists the deletion's audit entries of the thread, as
// action/outcome/actor.
func deleteAudit(t *testing.T, h *harness, threadID string) []string {
	t.Helper()
	all, err := h.st.ListAudit(context.Background(), store.AuditFilter{ThreadID: threadID})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range all {
		switch e.Action {
		case auditDelete, auditDeleteRunner, auditDeleteStep, AuditDeleteForget:
			out = append(out, e.Action+"/"+e.Outcome+"/"+e.Actor)
		}
	}
	return out
}

// deleteNow asks for the deletion of threadID as c.
func deleteNow(h *harness, c agent.Caller, threadID string) (DeleteOutcome, error) {
	h.t.Helper()
	return h.m.DeleteThread(context.Background(), c, threadID)
}

// mustDelete deletes threadID as c and requires it to complete.
func mustDelete(h *harness, c agent.Caller, threadID string) {
	h.t.Helper()
	out, err := deleteNow(h, c, threadID)
	if err != nil {
		h.t.Fatal(err)
	}
	if !out.Done {
		h.t.Fatalf("the deletion did not complete: %+v", out)
	}
}

// deletions records the manager's Deleted calls and counts its claim
// releases (Config.Deleted, Config.ReleaseThread).
type deletions struct {
	mu       sync.Mutex
	deleted  []string
	releases int
	failRel  bool
}

func (d *deletions) wire(c *Config) {
	c.Deleted = func(id string) {
		d.mu.Lock()
		defer d.mu.Unlock()
		d.deleted = append(d.deleted, id)
	}
	c.ReleaseThread = func(context.Context, agent.Thread) error {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.failRel {
			return errors.New("the hub went down")
		}
		d.releases++
		return nil
	}
}

func (d *deletions) counts() (deleted []string, releases int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.deleted), d.releases
}

func (d *deletions) setFailRelease(v bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.failRel = v
}

// withDeletions rebuilds the harness's manager (a hub restart) with d's
// deletion hooks.
func withDeletions(h *harness, d *deletions) {
	h.m.Close()
	cfg := Config{
		Store: h.st, Adapters: map[string]agent.Adapter{agent.KindClaude: h.adapter}, Runners: h.r,
		Now: func() int64 { return testNow + h.clock.Load() }, NewID: h.newID,
		Backoff:      func(int) time.Duration { return h.backoff },
		NewTimer:     h.timers.newTimer,
		CommitGate:   h.commitGate,
		DispatchGate: h.dispatchGate,
		Machine:      h.machine,
	}
	d.wire(&cfg)
	m := New(cfg)
	h.t.Cleanup(m.Close)
	h.m = m
}

// An idle thread is deleted by its owner: its agent is stopped by name and
// the runner confirms the group drained, its runner state is removed and the
// removal confirmed, its subscribers ended, nothing of it is left in the
// store, and the audit trail records every transition and who asked; a
// second delete, a command and a subscription answer not found.
func TestDeleteAnIdleThread(t *testing.T) {
	h := newHarness(t)
	th := idleThread(t, h)
	ctx := context.Background()
	sub, err := h.m.Subscribe(ctx, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := deleteNow(h, bob, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another person deleted it: %v", err)
	}
	mustDelete(h, alice, th.ID)
	for range sub.Frames() { // ends: the channel closes
	}
	if got := h.r.stopsOf(); !slices.Equal(got, []string{"run1.1"}) {
		t.Fatalf("stops %q, want the running process by name", got)
	}
	if got := h.r.cliStopsOf(); !slices.Equal(got, []string{th.ID}) {
		t.Fatalf("runner stop confirmations %q, want one graceful", got)
	}
	if got := h.r.removedOf(); !slices.Equal(got, []string{th.ID}) {
		t.Fatalf("runner state removed for %q", got)
	}
	storeIsEmptyOf(t, h, th.ID)
	want := []string{"thread.delete/started/alice", "thread.delete.step/stop_requested/alice", "thread.delete.step/exit_confirmed/alice",
		"thread.delete.step/state_removed/alice", "thread.delete.step/claim_released/alice", "thread.delete/ok/alice"}
	if got := deleteAudit(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}

	if _, err := deleteNow(h, alice, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a second delete: %v", err)
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "hi"}); ack.Code != CodeNotFound {
		t.Fatalf("a message to the deleted thread: %+v", ack)
	}
	if _, err := h.m.Subscribe(ctx, alice, th.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a subscription to the deleted thread: %v", err)
	}
}

// A thread whose agent is working is deleted: the graceful stop is asked
// for, and when the process has not ended once the stop's time has passed,
// it is forced; the deletion completes when the process has ended.
func TestDeleteARunningThread(t *testing.T) {
	h := newHarness(t)
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		if hubKind(line) == "user/" {
			return nil // works on and on
		}
		return echoAgent()(line)
	}))
	h.send(th.ID, "work")
	waitFor(t, "the turn with the agent", func() bool { return h.r.running(th.ID) != "" && h.thread(th.ID).Status != agent.ThreadIdle })
	h.r.mu.Lock()
	h.r.holdStops = true // the agent ignores stops until the test ends it
	h.r.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		out, err := deleteNow(h, alice, th.ID)
		if err == nil && !out.Done {
			err = errors.New("not completed")
		}
		done <- err
	}()
	waitFor(t, "the graceful stop", func() bool { return len(h.r.stopsOf()) == 1 })
	waitFor(t, "the stop's deadline armed", func() bool { return h.timers.armed(defaultStopConfirmTimeout) == 1 })
	h.timers.fire(defaultStopConfirmTimeout)
	waitFor(t, "the forced stop", func() bool { return len(h.r.stopsOf()) == 2 })
	h.r.exit(th.ID, "killed", 137)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := h.r.stopsOf(); !slices.Equal(got, []string{"run1.1", "run1.1"}) {
		t.Fatalf("stops %q", got)
	}
	storeIsEmptyOf(t, h, th.ID)
}

// nothingChanged checks that a refused deletion stopped nothing, cleaned
// nothing and wrote nothing: the thread as it was, its events and audit
// trail as they were, no stop, no runner stop, no removal.
func nothingChanged(t *testing.T, h *harness, before agent.Thread, evs, audits int) {
	t.Helper()
	after := h.thread(before.ID)
	if after.DeletingAt != 0 || after.AttachGen != before.AttachGen || after.Attention != before.Attention || after.LastSeq != before.LastSeq {
		t.Fatalf("the thread changed: before %+v, after %+v", before, after)
	}
	if got := len(h.events(before.ID)); got != evs {
		t.Fatalf("%d events, want %d", got, evs)
	}
	all, err := h.st.ListAudit(context.Background(), store.AuditFilter{ThreadID: before.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != audits {
		t.Fatalf("%d audit entries, want %d", len(all), audits)
	}
	if n := len(h.r.stopsOf()) + len(h.r.cliStopsOf()) + len(h.r.removedOf()); n != 0 {
		t.Fatalf("a refused deletion stopped or cleaned something: stops %q, runner stops %q, removed %q",
			h.r.stopsOf(), h.r.cliStopsOf(), h.r.removedOf())
	}
	if h.r.running(before.ID) == "" {
		t.Fatal("the agent is no longer running")
	}
}

func auditCount(t *testing.T, h *harness, threadID string) int {
	t.Helper()
	all, err := h.st.ListAudit(context.Background(), store.AuditFilter{ThreadID: threadID})
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

// Deletion needs owner authority (reviews/chat-core-b11-921c8e5.md finding
// 1): an admin who can see a member's thread, an agent using the owner's
// login and another person are answered exactly as for a missing thread,
// with nothing stopped, cleaned or written.
func TestDeleteNeedsTheOwner(t *testing.T) {
	h := newHarness(t)
	th := idleThread(t, h)
	before, evs, audits := h.thread(th.ID), len(h.events(th.ID)), auditCount(t, h, th.ID)
	if _, err := h.m.Subscribe(context.Background(), admin, th.ID, nil); err != nil {
		t.Fatalf("the admin cannot see the thread (the case needs one who can): %v", err)
	}
	agentOf := alice
	agentOf.AgentOf = "t-other"
	for name, c := range map[string]agent.Caller{"admin": admin, "agent with the owner's login": agentOf, "another person": bob} {
		if _, err := deleteNow(h, c, th.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s: %v, want not found", name, err)
		}
	}
	nothingChanged(t, h, before, evs, audits)
	// The thread works on.
	h.send(th.ID, "still here")
	h.waitIdle(th.ID, 2)
}

// The marker is committed with the caller's authority (finding 1): held at
// its commit while the policy moves (hold the commit, revoke, release), it is
// refused, and nothing is stopped, cleaned or changed. The same with the
// hub's commit gate refusing, and with a person session that ended.
func TestDeleteRefusedWhenAuthorityMovesBeforeTheMarker(t *testing.T) {
	t.Run("policy moved", func(t *testing.T) {
		h := newHarness(t)
		held := newHeldStore(h.mem, func(b store.Batch) bool { return b.ThreadPatch != nil && b.ThreadPatch.DeletingAt != nil })
		h.useStore(held)
		th := idleThread(t, h)
		before, evs, audits := h.thread(th.ID), len(h.events(th.ID)), auditCount(t, h, th.ID)
		got := make(chan error, 1)
		go func() {
			_, err := deleteNow(h, alice, th.ID)
			got <- err
		}()
		<-held.entered
		if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
			t.Fatal(err)
		}
		close(held.release)
		if err := <-got; !errors.Is(err, ErrForbidden) {
			t.Fatalf("a deletion across a revocation: %v", err)
		}
		nothingChanged(t, h, before, evs, audits)
	})
	t.Run("commit gate refuses", func(t *testing.T) {
		h := newHarness(t)
		var mu sync.Mutex
		refuse := false
		h.commitGate = func(context.Context) (func(), bool) {
			mu.Lock()
			defer mu.Unlock()
			return func() {}, !refuse
		}
		h.m.Close()
		h.m = h.newManager()
		th := idleThread(t, h)
		before, evs, audits := h.thread(th.ID), len(h.events(th.ID)), auditCount(t, h, th.ID)
		mu.Lock()
		refuse = true
		mu.Unlock()
		if _, err := deleteNow(h, alice, th.ID); !errors.Is(err, ErrForbidden) {
			t.Fatalf("a deletion the gate refused: %v", err)
		}
		nothingChanged(t, h, before, evs, audits)
	})
	t.Run("session ended", func(t *testing.T) {
		h := newHarness(t)
		var mu sync.Mutex
		storeNow := int64(testNow)
		h.mem.SetNow(func() int64 { mu.Lock(); defer mu.Unlock(); return storeNow })
		held := newHeldStore(h.mem, func(b store.Batch) bool { return b.ThreadPatch != nil && b.ThreadPatch.DeletingAt != nil })
		h.useStore(held)
		th := idleThread(t, h)
		before, evs, audits := h.thread(th.ID), len(h.events(th.ID)), auditCount(t, h, th.ID)
		got := make(chan error, 1)
		go func() {
			_, err := deleteNow(h, alice, th.ID)
			got <- err
		}()
		<-held.entered // decided with person authority; not committed
		mu.Lock()
		storeNow = alice.SessionExpiresAt
		mu.Unlock()
		close(held.release)
		if err := <-got; !errors.Is(err, ErrForbidden) {
			t.Fatalf("a deletion after its session ended: %v", err)
		}
		nothingChanged(t, h, before, evs, audits)
	})
}

// setRunner changes the fake runner under its lock.
func setRunner(h *harness, f func(r *fakeRunner)) {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	f(h.r)
}

// isPending checks that the thread is still stored, marked deleting, shown
// as waiting for its machine, and takes no command or subscription.
func isPending(t *testing.T, h *harness, threadID string) {
	t.Helper()
	got := h.thread(threadID)
	if got.DeletingAt == 0 {
		t.Fatal("the thread is not marked deleting")
	}
	if want := (agent.Attention{Kind: agent.AttentionDeleting, Text: "Deleting: waiting for m1"}); got.Attention != want {
		t.Fatalf("attention %+v, want %+v", got.Attention, want)
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: threadID, Text: "hi"}); ack.Code != CodeNotFound {
		t.Fatalf("a message to a thread being deleted: %+v", ack)
	}
	if _, err := h.m.Subscribe(context.Background(), alice, threadID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a subscription to a thread being deleted: %v", err)
	}
}

// fireRetry fires the n-th retry wait of a deletion (1-based) once it is
// armed.
func fireRetry(t *testing.T, h *harness, n int) {
	t.Helper()
	d := deleteBackoff(n)
	waitFor(t, "the retry wait armed", func() bool { return h.timers.armed(d) == 1 })
	h.timers.fire(d)
}

// A machine that cannot be reached keeps the thread deleting (finding 2):
// accepted and pending, with its claim and its runner state, shown as
// waiting for the machine, the wait audited once; it is retried after the
// backoff and completes once the machine answers, and the open sidebars are
// told then.
func TestDeleteOnAnUnreachableMachine(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.unreachable = true })

	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Done || out.Machine != "m1" || out.Status != "Deleting: waiting for m1" {
		t.Fatalf("outcome %+v, want pending on m1", out)
	}
	isPending(t, h, th.ID)
	fireRetry(t, h, 1)
	waitFor(t, "the second attempt", func() bool { return h.timers.armed(deleteBackoff(2)) == 1 })
	if deleted, releases := d.counts(); len(deleted) != 0 || releases != 0 {
		t.Fatalf("deleted %q, %d claim releases while the machine is unreachable", deleted, releases)
	}
	if got := h.r.removedOf(); len(got) != 0 {
		t.Fatalf("runner state removed for %q", got)
	}
	if h.r.running(th.ID) == "" {
		t.Fatal("the agent was stopped somehow")
	}
	want := []string{"thread.delete/started/alice", "thread.delete.runner/unresolved/alice"}
	if got := deleteAudit(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q (the same wait audited once)", got, want)
	}

	setRunner(h, func(r *fakeRunner) { r.unreachable = false })
	fireRetry(t, h, 2)
	waitFor(t, "the deletion completed", func() bool {
		deleted, _ := d.counts()
		return len(deleted) == 1
	})
	storeIsEmptyOf(t, h, th.ID)
	if deleted, releases := d.counts(); !slices.Equal(deleted, []string{th.ID}) || releases != 1 {
		t.Fatalf("deleted %q, %d releases", deleted, releases)
	}
	if got := h.r.removedOf(); !slices.Equal(got, []string{th.ID}) {
		t.Fatalf("runner state removed for %q", got)
	}
	if got := deleteAudit(t, h, th.ID); got[len(got)-1] != "thread.delete/ok/alice" {
		t.Fatalf("audit %q", got)
	}
}

// A descendant of the agent that outlives it keeps the deletion pending
// (finding 2): the process's exit record is not enough; the runner must
// confirm the group drained. A forced stop that does not confirm leaves the
// thread deleting with its state and claim; once a forced stop is confirmed
// (asked again by a repeated DELETE), it completes.
func TestDeleteWaitsForASurvivingDescendant(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.survivor, r.stubborn = map[string]bool{th.ID: true}, true })

	out, err := deleteNow(h, alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	if out.Done || out.Machine != "m1" {
		t.Fatalf("outcome %+v, want pending", out)
	}
	if got := h.r.cliStopsOf(); !slices.Equal(got, []string{th.ID, th.ID + "/force"}) {
		t.Fatalf("runner stops %q, want graceful then forced", got)
	}
	isPending(t, h, th.ID)
	if got := h.r.removedOf(); len(got) != 0 {
		t.Fatalf("runner state removed for %q with a survivor", got)
	}
	if _, releases := d.counts(); releases != 0 {
		t.Fatal("the claim was released with a survivor")
	}
	if got := deleteAudit(t, h, th.ID); slices.Contains(got, "thread.delete.step/exit_confirmed/alice") {
		t.Fatalf("exit confirmed with a survivor: %q", got)
	}

	// The forced stop works now; the owner asks again.
	setRunner(h, func(r *fakeRunner) { r.stubborn = false })
	out, err = deleteNow(h, alice, th.ID)
	if err != nil || !out.Done {
		t.Fatalf("the repeated delete: %+v, %v", out, err)
	}
	if got := h.r.cliStopsOf(); !slices.Equal(got, []string{th.ID, th.ID + "/force", th.ID, th.ID + "/force"}) {
		t.Fatalf("runner stops %q", got)
	}
	storeIsEmptyOf(t, h, th.ID)
	if _, err := deleteNow(h, alice, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a delete after completion: %v", err)
	}
}

// A restart during cleanup resumes at the step after the last one recorded
// and repeats no completed step: here once after the exit was confirmed
// (the state's removal not confirmed), once after the state was removed (the
// hub's release failed).
func TestDeleteRestartResumesAtTheRightStep(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.keepState = true })

	out, err := deleteNow(h, alice, th.ID)
	if err != nil || out.Done {
		t.Fatalf("outcome %+v, %v; want pending (removal not confirmed)", out, err)
	}
	stops, cli, attaches := len(h.r.stopsOf()), len(h.r.cliStopsOf()), h.r.attachCount()
	if stops != 1 || cli != 1 {
		t.Fatalf("stops %d, runner stops %d", stops, cli)
	}

	// Restart 1: the stop is not asked again, the removal is.
	setRunner(h, func(r *fakeRunner) { r.keepState = false })
	d.setFailRelease(true)
	withDeletions(h, d)
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the state removed", func() bool { return len(h.r.removedOf()) == 2 })
	waitFor(t, "the release attempted and the retry armed", func() bool { return h.timers.armed(deleteBackoff(1)) >= 1 })
	if len(h.r.stopsOf()) != stops || len(h.r.cliStopsOf()) != cli || h.r.attachCount() != attaches {
		t.Fatalf("a confirmed stop was repeated: stops %q, runner stops %q, attaches %d (was %d)", h.r.stopsOf(), h.r.cliStopsOf(), h.r.attachCount(), attaches)
	}
	if got := h.thread(th.ID).Attention.Text; got != "Deleting: retrying" {
		t.Fatalf("attention %q", got)
	}

	// Restart 2: nothing is done on the machine again.
	d.setFailRelease(false)
	withDeletions(h, d)
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the deletion completed", func() bool {
		deleted, _ := d.counts()
		return len(deleted) == 1
	})
	if len(h.r.removedOf()) != 2 || len(h.r.stopsOf()) != stops || len(h.r.cliStopsOf()) != cli || h.r.attachCount() != attaches {
		t.Fatalf("a completed step was repeated: removed %q, stops %q, runner stops %q", h.r.removedOf(), h.r.stopsOf(), h.r.cliStopsOf())
	}
	storeIsEmptyOf(t, h, th.ID)
	got := deleteAudit(t, h, th.ID)
	for _, step := range []string{"exit_confirmed", "state_removed", "claim_released"} {
		n := 0
		for _, e := range got {
			if e == "thread.delete.step/"+step+"/alice" {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("step %s recorded %d times: %q", step, n, got)
		}
	}
}

// The operator's way out for a machine that never comes back: once
// "thread.delete.forget" is recorded (papaya chat-thread forget), the next
// attempt forgets the runner, releases the claim and deletes the records,
// without reaching the machine; the audit trail says so.
func TestDeleteForgottenByTheOperator(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.unreachable = true })
	if out, err := deleteNow(h, alice, th.ID); err != nil || out.Done {
		t.Fatalf("outcome %+v, %v; want pending", out, err)
	}
	if err := h.st.AppendAudit(context.Background(), store.AuditEntry{At: testNow, Actor: "operator", Role: "operator",
		Action: AuditDeleteForget, ThreadID: th.ID, Target: "m1", Outcome: OutcomeRequested}); err != nil {
		t.Fatal(err)
	}
	attaches := h.r.attachCount()
	fireRetry(t, h, 1)
	waitFor(t, "the deletion completed", func() bool {
		deleted, _ := d.counts()
		return len(deleted) == 1
	})
	storeIsEmptyOf(t, h, th.ID)
	if _, releases := d.counts(); releases != 1 {
		t.Fatalf("%d claim releases, want 1", releases)
	}
	if h.r.attachCount() != attaches {
		t.Fatal("the forgotten machine was reached again")
	}
	want := []string{"thread.delete/started/alice", "thread.delete.runner/unresolved/alice", "thread.delete.forget/requested/operator",
		"thread.delete.runner/forgotten/alice", "thread.delete.step/claim_released/alice", "thread.delete/ok/alice"}
	if got := deleteAudit(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}
}

// A repeated DELETE while the deletion waits is the same request: no second
// marker or "started" entry, an immediate retry, the same pending answer.
func TestDeleteRepeatedWhilePending(t *testing.T) {
	h := newHarness(t)
	d := &deletions{}
	withDeletions(h, d)
	th := idleThread(t, h)
	setRunner(h, func(r *fakeRunner) { r.unreachable = true })
	first, err := deleteNow(h, alice, th.ID)
	if err != nil || first.Done {
		t.Fatalf("%+v, %v", first, err)
	}
	marked := h.thread(th.ID).DeletingAt
	attaches := h.r.attachCount()
	again, err := deleteNow(h, alice, th.ID)
	if err != nil || again != first {
		t.Fatalf("repeated: %+v, %v; want %+v", again, err, first)
	}
	if h.r.attachCount() != attaches+1 {
		t.Fatalf("the repeat did not retry at once: %d attaches, was %d", h.r.attachCount(), attaches)
	}
	if got := h.thread(th.ID).DeletingAt; got != marked {
		t.Fatalf("marked again: %d, was %d", got, marked)
	}
	n := 0
	for _, e := range deleteAudit(t, h, th.ID) {
		if e == "thread.delete/started/alice" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d started entries", n)
	}
	// Another person still gets not found.
	if _, err := deleteNow(h, bob, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bob: %v", err)
	}
}
