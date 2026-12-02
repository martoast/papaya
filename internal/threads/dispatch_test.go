package threads

import (
	"context"
	"encoding/json"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// ---- D. the dispatch gate at the last runner send boundary ----
// (12 T7; reviews/chat-wire-a727517.md finding 1)

// fakeDispatchGate is a hub's dispatch gate: the read side of a policy lock
// for each dispatch, refused while the machine is not trusted; a transition
// takes the write side.
type fakeDispatchGate struct {
	rw       sync.RWMutex
	refuse   atomic.Bool
	mu       sync.Mutex
	machines []string // the machine of every dispatch asked about
}

func (g *fakeDispatchGate) admit(_ context.Context, machine string) (func(), bool) {
	g.mu.Lock()
	g.machines = append(g.machines, machine)
	g.mu.Unlock()
	g.rw.RLock()
	if g.refuse.Load() {
		g.rw.RUnlock()
		return nil, false
	}
	return g.rw.RUnlock, true
}

// transition changes whether the machine is trusted, under the write side,
// as a quarantine (or an acceptance) does; during runs under it.
func (g *fakeDispatchGate) transition(refuse bool, during func()) {
	g.rw.Lock()
	defer g.rw.Unlock()
	if during != nil {
		during()
	}
	g.refuse.Store(refuse)
}

func withDispatchGate(h *harness) *fakeDispatchGate {
	g := &fakeDispatchGate{}
	h.dispatchGate = g.admit
	h.m.Close()
	h.m = h.newManager()
	return g
}

// An answer queued on a live connection, its sender paused just before the
// dispatch; the machine stops being trusted (a transition under the write
// side); the sender goes on. The answer is never handed to Conn.Write, its
// row is durably undeliverable with the reason, the request is
// undeliverable (answered, never delivered) and the thread says why. Once
// the machine is trusted again, a new command is delivered and the refused
// row stays as it was.
func TestDispatchGateRefusesAQueuedAnswerAfterATransition(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	var mu sync.Mutex
	target := ""
	hh := holdHandoff(t, h, func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return id != "" && id == target
	}, false)
	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp := "resp:" + req.ID
	mu.Lock()
	target = resp
	mu.Unlock()
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer paused just before its dispatch", hh.reached)

	g.transition(true, nil) // the sender holds nothing the transition needs
	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the refused answer was reserved")
	}
	waitFor(t, "the answer recorded undeliverable", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable
	})
	if r := h.outboxByID(th.ID)[resp]; r.Reason != reasonUntrusted || writeCalls(h, resp) != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("the refused row: %+v, %d Write calls", r, writeCalls(h, resp))
	}
	stored, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != agent.ReqUndeliverable || stored.AnsweredBy != "alice" {
		t.Fatalf("the request: %+v", stored)
	}
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "untrusted", resp)); err != nil {
		t.Fatalf("no notice: %v", err)
	}
	if h.thread(th.ID).PendingRequestID == req.ID {
		t.Fatal("the thread still shows the request pending")
	}
	g.mu.Lock()
	for _, m := range g.machines {
		if m != "m1" {
			t.Fatalf("the gate was asked about %q", m)
		}
	}
	g.mu.Unlock()

	// Trusted again: a new command goes through; the refused row stays.
	g.transition(false, nil)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "more", Mode: agent.SendSteer})
	steer := lastRowOfKind(h, th.ID, kindSteer).ID
	waitFor(t, "the new command delivered", func() bool { return h.outboxByID(th.ID)[steer].State == store.OutboxSent })
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxUndeliverable || writeCalls(h, resp) != 0 {
		t.Fatalf("the refused row came back: %+v, %d Write calls", r, writeCalls(h, resp))
	}
}

// A write admitted by the gate holds it until Conn.Write returned: a
// transition asked for meanwhile waits, and when it gets the write side the
// line is already in the runner's log. The next row is refused.
func TestDispatchGateHoldsATransitionUntilTheWriteReturned(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp := "resp:" + req.ID
	held := h.r.addHook(&writeHook{match: func(id string, _ json.RawMessage) bool { return id == resp },
		beforeLog: make(chan struct{}), once: true})
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer inside Conn.Write", held.reached)

	if g.rw.TryLock() {
		g.rw.Unlock()
		t.Fatal("the write side was free while a write was inside the gate")
	}
	loggedWhenTaken := make(chan bool, 1)
	go g.transition(true, func() { loggedWhenTaken <- loggedAt(h, th.ID, resp) != 0 })
	close(held.beforeLog)
	if !<-loggedWhenTaken {
		t.Fatal("the transition got the write side before the admitted write returned")
	}
	waitFor(t, "the answer acknowledged", func() bool { return h.outboxByID(th.ID)[resp].State == store.OutboxSent })

	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "more", Mode: agent.SendSteer})
	steer := lastRowOfKind(h, th.ID, kindSteer).ID
	if steer == "" {
		t.Fatal("no steer row")
	}
	waitFor(t, "the next row refused", func() bool {
		r := h.outboxByID(th.ID)[steer]
		return r.State == store.OutboxUndeliverable && r.Reason == reasonUntrusted
	})
	if writeCalls(h, steer) != 0 {
		t.Fatal("a refused row was written")
	}
}
