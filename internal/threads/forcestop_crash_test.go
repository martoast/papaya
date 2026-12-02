package threads

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// ---- F2. a forced stop's command record is part of its decision ----
// (reviews/chat-core-b8-3126e22.md finding 1)

// crashAfterDecision lets the batch that decides a forced stop commit and
// then holds every later write until the test lifts it, as a hub that died
// right after that commit: nothing written after the decision lands, a
// receipt stored on its own included. A held write ends when its context
// does (the manager closing). (The classification after the decision has
// nothing to write when no row is pending, so there may be no later write.)
type crashAfterDecision struct {
	store.Store
	crashed atomic.Bool
	once    sync.Once
	decided chan struct{} // closed when the decision has committed
}

func newCrashAfterDecision(st store.Store) *crashAfterDecision {
	return &crashAfterDecision{Store: st, decided: make(chan struct{})}
}

// isForcedDecision reports whether b records a forced stop in flight.
func isForcedDecision(b store.Batch) bool {
	return slices.ContainsFunc(b.Items, func(it agent.Item) bool {
		return it.Type == agent.ItemInterrupt && it.Status == agent.ItemRunning && strings.Contains(it.ID, forcePrefix)
	})
}

// hold blocks a write made after the crash until ctx ends.
func (s *crashAfterDecision) hold(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func (s *crashAfterDecision) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if s.crashed.Load() {
		return nil, s.hold(ctx)
	}
	evs, err := s.Store.CommitBatch(ctx, threadID, b)
	if err == nil && isForcedDecision(b) {
		s.crashed.Store(true)
		s.once.Do(func() { close(s.decided) })
	}
	return evs, err
}

func (s *crashAfterDecision) PutReceipt(ctx context.Context, r store.Receipt) (store.Receipt, bool, error) {
	if s.crashed.Load() {
		return store.Receipt{}, false, s.hold(ctx)
	}
	return s.Store.PutReceipt(ctx, r)
}

// askEach is echoAgent, except that every turn asks for permission to run a
// command (native request id "r<n>" for turn n) and finishes once answered.
func askEach() scriptFunc {
	echo := echoAgent()
	var turns int // the fake runner calls scripts with its lock held
	var uuid string
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type string `json:"type"`
			UUID string `json:"uuid"`
		}
		_ = json.Unmarshal(line, &m)
		switch m.Type {
		case "user":
			turns++
			uuid = m.UUID
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				canUseTool(fmt.Sprintf("r%d", turns), fmt.Sprintf("tu%d", turns), "ls"),
			}
		case "control_response":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + uuid, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "done"}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": uuid}),
			}
		}
		return echo(line)
	}
}

// crashAfterAForcedStop runs a thread to a pending request in process
// run1.1, sends a forced stop with clientId "c-force" whose Stop the runner
// holds, and closes the manager once the decision is committed. It returns the thread, the stopped run, and the stored
// receipt: the record the decision itself carried.
func crashAfterAForcedStop(t *testing.T, h *harness) (agent.Thread, agent.Ack, agent.Ack) {
	t.Helper()
	cs := newCrashAfterDecision(h.mem)
	useStore(h, cs)
	th := h.create(askEach())
	a1 := h.send(th.ID, "work")
	h.pendingRequest(th.ID)
	gate := holdStopsAtGate(h)
	got := doAsync(h, alice, forceStop(th.ID, "c-force"))
	waitClosed(t, "the decision committed", cs.decided)
	h.m.Close()   // the crash: whatever the actor had in flight never lands
	ackOf(t, got) // whatever the client heard, if anything, before the crash
	close(gate)
	cs.crashed.Store(false)

	// What the decision records: the stop accepted for run1.1. Whether it is
	// stored is checked after the retry, so that a missing record shows as
	// what it causes (retryIsTheRecord).
	recorded := agent.Ack{Type: agent.FrameAck, ClientID: "c-force", OK: true, RunID: a1.RunID, ItemID: forcedItemID(th.ID, "run1.1")}
	return th, a1, recorded
}

// restart opens a fresh manager on the same store.
func restart(t *testing.T, h *harness) {
	t.Helper()
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
}

// replacementRunning sends a message and waits for its run to be running in
// the next process, with a request open, and returns the run's ack.
func replacementRunning(t *testing.T, h *harness, threadID string) (agent.Ack, agent.Request) {
	t.Helper()
	a2 := h.send(threadID, "next")
	var req agent.Request
	waitFor(t, "the replacement running a turn", func() bool {
		rs, err := h.st.ListPendingRequests(bg, threadID)
		if err != nil || len(rs) != 1 || rs[0].RunID != a2.RunID {
			return false
		}
		req = rs[0]
		return slices.Contains(h.r.writesTo(threadID, "run1.2"), msgOfItem(threadID, a2.ItemID))
	})
	return a2, req
}

// stopsNaming counts the Stop calls that named proc.
func stopsNaming(h *harness, proc string) int {
	n := 0
	for _, p := range h.r.stopsOf() {
		if p == proc {
			n++
		}
	}
	return n
}

// retryIsTheRecord retries "c-force" and checks the answer is the recorded
// one and that no Stop named the replacement; a different command under the
// same clientId is the usual conflict.
func retryIsTheRecord(t *testing.T, h *harness, threadID string, recorded agent.Ack) {
	t.Helper()
	stops := len(h.r.stopsOf())
	ack := h.do(alice, forceStop(threadID, "c-force"))
	if n := len(h.r.stopsOf()); n != stops || stopsNaming(h, "run1.2") != 0 {
		t.Fatalf("the retry asked for a stop: %v", h.r.stopsOf())
	}
	if _, err := h.st.GetItem(bg, forcedItemID(threadID, "run1.2")); err == nil {
		t.Fatalf("the retry was decided as a new forced stop of the replacement (answer %+v)", ack)
	}
	if ack != recorded {
		t.Fatalf("the retry: %+v, recorded %+v", ack, recorded)
	}
	if stored, ok := storedAck(t, h, "alice", "c-force"); !ok || stored != recorded {
		t.Fatalf("the stored record: %+v %v", stored, ok)
	}
	other := agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: threadID, ClientID: "c-force"}
	if ack := h.do(alice, other); ack.OK || ack.Code != CodeConflict {
		t.Fatalf("another command under the same clientId: %+v", ack)
	}
	if n := len(h.r.stopsOf()); n != stops || stopsNaming(h, "run1.2") != 0 {
		t.Fatalf("the retry asked for a stop: %v", h.r.stopsOf())
	}
}

// The reviewer's scenario: the hub dies right after a forced stop's decision
// commits, before anything else is written. While it is down the stopped
// process exits. The fresh hub replays that exit, a new message starts the
// replacement process, and the client retries its stop with the same
// clientId. The retry is answered from the record the decision carried (the
// stop accepted for run1.1), the replacement gets no Stop call, keeps running
// its turn, and finishes it.
func TestRetriedForcedStopAfterACrashLeavesTheReplacementRunning(t *testing.T) {
	h := newHarness(t)
	th, a1, recorded := crashAfterAForcedStop(t, h)
	h.r.exit(th.ID, "exit", 0) // the stopped process ends while the hub is down

	restart(t, h)
	waitFor(t, "the old process's exit replayed", func() bool {
		return !h.runs(th.ID)[0].Status.Active() && h.runs(th.ID)[0].Status != agent.RunQueued
	})
	if h.runs(th.ID)[0].ID != a1.RunID {
		t.Fatal("runs out of order")
	}
	_, req := replacementRunning(t, h, th.ID)

	retryIsTheRecord(t, h, th.ID, recorded)
	if hasExit(h, th.ID, "run1.2") || h.thread(th.ID).Status == agent.ThreadStopping {
		t.Fatalf("the replacement was stopped: exit %v, thread %s", hasExit(h, th.ID, "run1.2"), h.thread(th.ID).Status)
	}
	// It keeps running: the answer to its request reaches it, and its turn
	// completes.
	h.mustDo(alice, respond(req, agent.DecideAllow))
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
		t.Fatalf("the replacement's run: %+v", r)
	}
	if stopsNaming(h, "run1.2") != 0 || hasExit(h, th.ID, "run1.2") {
		t.Fatalf("stops %v", h.r.stopsOf())
	}
}

// The same crash, with the stopped process still alive when the hub comes
// back: the fresh hub completes the stop for that process only (asks the
// runner again, naming run1.1). A retry while it is in flight, and another
// once the replacement runs, are both answered from the record; no Stop ever
// names the replacement.
func TestRetriedForcedStopAfterACrashStopsOnlyTheOriginalProcess(t *testing.T) {
	h := newHarness(t)
	h.r.mu.Lock()
	h.r.holdStops = true // the runner accepts the stop; the process ends when the test says
	h.r.mu.Unlock()
	th, a1, recorded := crashAfterAForcedStop(t, h)
	before := stopsNaming(h, "run1.1")

	restart(t, h)
	waitFor(t, "the stop of run1.1 asked again", func() bool { return stopsNaming(h, "run1.1") == before+1 })
	retryIsTheRecord(t, h, th.ID, recorded)
	if r := h.runs(th.ID)[0]; r.ID != a1.RunID || !r.Status.Active() {
		t.Fatalf("the stopped run, its process alive: %+v", r)
	}

	h.r.exit(th.ID, "killed", 137) // the stop takes effect
	waitFor(t, "the run interrupted", func() bool { return h.runs(th.ID)[0].Status == agent.RunInterrupted })
	if it, _ := forcedItem(t, h, th.ID, "run1.1"); it.Status != agent.ItemCompleted {
		t.Fatalf("the stop's item: %+v", it)
	}
	_, req := replacementRunning(t, h, th.ID)
	retryIsTheRecord(t, h, th.ID, recorded)
	h.mustDo(alice, respond(req, agent.DecideAllow))
	h.waitIdle(th.ID, 2)
	for _, p := range h.r.stopsOf() {
		if p != "run1.1" {
			t.Fatalf("a stop named %q: %v", p, h.r.stopsOf())
		}
	}
}

// A forced stop refused at its commit, because the caller's session expired
// by the store's clock or because the hub's commit fence refuses, gets the
// same forbidden answers as any mutating command, and leaves no receipt, no
// stop item and no Stop: the retry is decided afresh.
func TestForcedStopRefusedAtTheCommitIsForbidden(t *testing.T) {
	cases := []struct {
		name string
		msg  string
		set  func(h *harness, refuse *atomic.Bool)
	}{
		{"the session expired", msgExpired, func(h *harness, refuse *atomic.Bool) {
			h.mem.SetNow(func() int64 {
				if refuse.Load() {
					return alice.SessionExpiresAt
				}
				return testNow
			})
		}},
		{"the commit fence refuses", msgPaused, func(h *harness, refuse *atomic.Bool) {
			h.commitGate = func(context.Context) (func(), bool) {
				if refuse.Load() {
					return nil, false
				}
				return func() {}, true
			}
			h.m.Close()
			h.m = h.newManager()
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			var refuse atomic.Bool
			tc.set(h, &refuse)
			th := h.create(askOnce())
			h.send(th.ID, "work")
			h.pendingRequest(th.ID)
			evs := len(h.events(th.ID))

			refuse.Store(true)
			ack := h.do(alice, forceStop(th.ID, "c-refused"))
			if ack.OK || ack.Code != CodeForbidden || ack.Error != tc.msg {
				t.Fatalf("a refused forced stop: %+v", ack)
			}
			if _, found, err := h.st.GetReceipt(bg, "alice", "c-refused"); err != nil || found {
				t.Fatalf("a receipt (found %v, %v)", found, err)
			}
			if _, err := h.st.GetItem(bg, forcedItemID(th.ID, "run1.1")); err == nil {
				t.Fatal("a stop item was stored")
			}
			if len(h.events(th.ID)) != evs || len(h.r.stopsOf()) != 0 || h.thread(th.ID).Status == agent.ThreadStopping {
				t.Fatal("a refused forced stop wrote something or reached the runner")
			}

			// Allowed again: the same command is decided afresh.
			refuse.Store(false)
			if ack := h.mustDo(alice, forceStop(th.ID, "c-refused")); ack.ItemID != forcedItemID(th.ID, "run1.1") {
				t.Fatalf("the retry: %+v", ack)
			}
			waitFor(t, "the run interrupted", func() bool { return h.runs(th.ID)[0].Status == agent.RunInterrupted })
		})
	}
}
