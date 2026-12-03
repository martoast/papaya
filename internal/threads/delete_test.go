package threads

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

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
// action/outcome.
func deleteAudit(t *testing.T, h *harness, threadID string) []string {
	t.Helper()
	all, err := h.st.ListAudit(context.Background(), store.AuditFilter{ThreadID: threadID})
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range all {
		if e.Action == auditDelete || e.Action == auditDeleteRunner {
			out = append(out, e.Action+"/"+e.Outcome+"/"+e.Actor)
		}
	}
	return out
}

// An idle thread is deleted: its agent is stopped by name, its runner state
// removed, its subscribers ended, nothing of it is left in the store, the
// audit trail says who did it; a second delete, a command and a
// subscription answer not found.
func TestDeleteAnIdleThread(t *testing.T) {
	h := newHarness(t)
	th := idleThread(t, h)
	ctx := context.Background()
	sub, err := h.m.Subscribe(ctx, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.m.DeleteThread(ctx, bob, th.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another person deleted it: %v", err)
	}
	if err := h.m.DeleteThread(ctx, alice, th.ID); err != nil {
		t.Fatal(err)
	}
	for range sub.Frames() { // ends: the channel closes
	}
	if got := h.r.stopsOf(); !slices.Equal(got, []string{"run1.1"}) {
		t.Fatalf("stops %q, want the running process by name", got)
	}
	h.r.mu.Lock()
	removed := slices.Clone(h.r.removed)
	h.r.mu.Unlock()
	if !slices.Equal(removed, []string{th.ID}) {
		t.Fatalf("runner state removed for %q", removed)
	}
	storeIsEmptyOf(t, h, th.ID)
	if got, want := deleteAudit(t, h, th.ID), []string{"thread.delete/started/alice", "thread.delete/ok/alice"}; !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}

	if err := h.m.DeleteThread(ctx, alice, th.ID); !errors.Is(err, ErrNotFound) {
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
	go func() { done <- h.m.DeleteThread(context.Background(), alice, th.ID) }()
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

// A machine that cannot be reached does not keep a thread from being
// deleted: the audit trail records the runner as unresolved.
func TestDeleteOnAnUnreachableMachine(t *testing.T) {
	h := newHarness(t)
	th := idleThread(t, h)
	h.m.Close() // the hub goes down while the machine does
	h.r.mu.Lock()
	h.r.unreachable = true
	h.r.mu.Unlock()
	h.m = h.newManager()
	if err := h.m.DeleteThread(context.Background(), alice, th.ID); err != nil {
		t.Fatal(err)
	}
	storeIsEmptyOf(t, h, th.ID)
	want := []string{"thread.delete/started/alice", "thread.delete.runner/unresolved/alice", "thread.delete.runner/unresolved/alice", "thread.delete/ok/alice"}
	if got := deleteAudit(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("audit %q, want %q", got, want)
	}
}

// A deletion interrupted after the thread was marked (here: the hub could
// not release its claim) leaves the thread taking nothing, and the next
// start completes it.
func TestDeleteResumesAtStart(t *testing.T) {
	h := newHarness(t)
	th := idleThread(t, h)
	failRelease := true
	rebuild := func() {
		h.rebuild(func(c *Config) {
			c.ReleaseThread = func(context.Context, agent.Thread) error {
				if failRelease {
					return errors.New("the hub went down")
				}
				return nil
			}
		})
	}
	rebuild()
	ctx := context.Background()
	if err := h.m.DeleteThread(ctx, alice, th.ID); err == nil {
		t.Fatal("the deletion did not stop where the hub did")
	}
	if got := h.thread(th.ID).DeletingAt; got == 0 {
		t.Fatal("the thread is not marked deleting")
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "hi"}); ack.Code != CodeNotFound {
		t.Fatalf("a message to a thread being deleted: %+v", ack)
	}
	if _, err := h.m.Subscribe(ctx, alice, th.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a subscription to a thread being deleted: %v", err)
	}

	failRelease = false
	rebuild()
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the deletion completed", func() bool {
		_, err := h.st.GetThread(ctx, th.ID)
		return errors.Is(err, store.ErrNotFound)
	})
	storeIsEmptyOf(t, h, th.ID)
	if got := deleteAudit(t, h, th.ID); len(got) != 2 || got[1] != "thread.delete/ok/papaya" {
		t.Fatalf("audit %q", got)
	}
}
