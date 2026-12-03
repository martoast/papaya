package threads

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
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
	machines []string       // the machine of every dispatch asked about
	asked    []DispatchInfo // every question, in order
	// decide, when set, refuses a row under the read side with a reason
	// ("" admits), as the hub's check of a row's authorisation does.
	decide func(DispatchInfo) string
	// hold, when set, runs before the read side is taken (a sender waiting
	// for a transition).
	hold func(context.Context, DispatchInfo)
}

func (g *fakeDispatchGate) admit(ctx context.Context, d DispatchInfo) (func(), bool, string) {
	g.mu.Lock()
	g.machines = append(g.machines, d.Machine)
	g.asked = append(g.asked, d)
	decide, hold := g.decide, g.hold
	g.mu.Unlock()
	if hold != nil {
		hold(ctx, d)
	}
	g.rw.RLock()
	if g.refuse.Load() {
		g.rw.RUnlock()
		return nil, false, ""
	}
	if decide != nil {
		if why := decide(d); why != "" {
			g.rw.RUnlock()
			return nil, false, why
		}
	}
	return g.rw.RUnlock, true, ""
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

// ---- the row's authorisation at the dequeue ----
// (12 T7; reviews/chat-wire-e151221.md finding 1)

// aliceDeadline is the session deadline a decision of alice carries: one
// millisecond before her session ends (notAfterOf).
const aliceDeadline = testNow + 3_600_000 - 1

// wantAuth is a row's expected authorisation.
type wantAuth struct {
	authority   string
	policy      int64
	login, node string
	notAfter    int64
}

func authOf(d DispatchInfo) wantAuth {
	return wantAuth{d.Authority, d.Policy, d.Login, d.Node, d.NotAfter}
}

// The gate is asked about every row with the authorisation stored with it:
// an answer and a message from alice's enrolled phone carry her person
// authority (policy, principal, session deadline); a message from her
// worker machine carries her login and node and the policy, but no
// authority; a control line (an interrupt) carries the decider's; the
// initialize line the manager writes on its own carries none.
func TestDispatchGateGetsTheRowsStoredAuthorisation(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	person := wantAuth{store.AuthorityPerson, 1, "alice", "n-phone", aliceDeadline}
	worker := wantAuth{store.AuthorityNone, 1, "alice", "n-desk", 0}
	manager := wantAuth{store.AuthorityNone, 0, "", "", 0}

	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	h.mustDo(alice, respond(req, agent.DecideAllow))
	resp := "resp:" + req.ID
	waitFor(t, "the answer sent", func() bool { return h.outboxByID(th.ID)[resp].State == store.OutboxSent })
	// An idle thread: the worker's message starts at once, so its line is
	// written in the worker's own command batch.
	th3 := h.create(echoAgent())
	h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th3.ID, Text: "from the desk"})
	steer := lastRowOfKind(h, th3.ID, kindTurn).ID
	waitFor(t, "the worker's message sent", func() bool { return h.outboxByID(th3.ID)[steer].State == store.OutboxSent })

	th2 := h.create(askOnce())
	h.send(th2.ID, "work")
	h.pendingRequest(th2.ID)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th2.ID})
	stop := lastRowOfKind(h, th2.ID, kindInterrupt).ID
	if stop == "" {
		t.Fatal("no interrupt row")
	}
	waitFor(t, "the interrupt sent", func() bool { return h.outboxByID(th2.ID)[stop].State == store.OutboxSent })

	g.mu.Lock()
	asked := slices.Clone(g.asked)
	g.mu.Unlock()
	got := map[string]DispatchInfo{}
	for _, d := range asked {
		rows := h.outboxByID(d.ThreadID)
		row, ok := rows[d.RowID]
		if !ok {
			t.Fatalf("the gate was asked about a row that is not stored: %+v", d)
		}
		if d.Machine != "m1" || d.Kind != row.Kind {
			t.Fatalf("the question %+v for the row %+v", d, row)
		}
		if authOf(d) != (wantAuth{row.Authority, row.Policy, row.Login, row.Node, row.NotAfter}) {
			t.Fatalf("the gate got %+v, the row stores %+v", d, row)
		}
		got[d.RowID] = d
	}
	turn := ""
	for _, r := range h.outbox(th.ID) {
		if r.Kind == kindTurn && turn == "" {
			turn = r.ID
		}
	}
	init := lastRowOfKind(h, th.ID, kindInit).ID
	for _, c := range []struct {
		what, id string
		want     wantAuth
	}{
		{"alice's message", turn, person},
		{"alice's answer", resp, person},
		{"the message from the worker machine", steer, worker},
		{"alice's interrupt", stop, person},
		{"the initialize line", init, manager},
	} {
		d, ok := got[c.id]
		if c.id == "" || !ok {
			t.Fatalf("%s (%q) was never offered to the gate", c.what, c.id)
		}
		if authOf(d) != c.want {
			t.Fatalf("%s: the gate got %+v, want %+v", c.what, authOf(d), c.want)
		}
	}
}

// A row the gate refuses for its authorisation (an answer whose approval
// was withdrawn since) is never written: it is durably undeliverable with
// the gate's reason, the request is undeliverable, the thread says why in
// those words. A later row the gate admits is delivered.
func TestDispatchGateRefusalByReason(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	g.mu.Lock()
	g.decide = func(d DispatchInfo) string {
		if d.Kind == kindRespond {
			return WithdrawnReason(d.Kind)
		}
		return ""
	}
	g.mu.Unlock()
	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	h.mustDo(alice, respond(req, agent.DecideAllow))
	resp := "resp:" + req.ID
	waitFor(t, "the answer recorded undeliverable", func() bool {
		return h.outboxByID(th.ID)[resp].State == store.OutboxUndeliverable
	})
	if r := h.outboxByID(th.ID)[resp]; r.Reason != ReasonApprovalWithdrawn || writeCalls(h, resp) != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("the refused row: %+v, %d Write calls", r, writeCalls(h, resp))
	}
	stored, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != agent.ReqUndeliverable {
		t.Fatalf("the request: %+v", stored)
	}
	n, err := h.st.GetItem(bg, noticeID(th.ID, "untrusted", resp))
	if err != nil {
		t.Fatalf("no notice: %v", err)
	}
	if !strings.Contains(string(n.Payload), ReasonApprovalWithdrawn) {
		t.Fatalf("the notice does not give the reason: %s", n.Payload)
	}

	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "more", Mode: agent.SendSteer})
	steer := lastRowOfKind(h, th.ID, kindSteer).ID
	waitFor(t, "the next command delivered", func() bool { return h.outboxByID(th.ID)[steer].State == store.OutboxSent })
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxUndeliverable || writeCalls(h, resp) != 0 {
		t.Fatalf("the refused row came back: %+v", r)
	}
}

// After a restart, a row still pending in the outbox is offered to the gate
// with the authorisation read back from the store, and a refusal then ends
// it undeliverable as before. The answer is committed, its sender is caught
// inside the gate of the first manager, which closes (nothing is written);
// the second manager resumes the thread and asks the gate about the same row
// with the same principal, policy and deadline.
func TestDispatchGateAfterARestartGetsThePersistedAuthorisation(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp := "resp:" + req.ID

	// The first manager's sender waits inside the gate until the manager
	// closes; it is then admitted on a cancelled connection, which writes
	// nothing (dispatch: live false).
	caught := make(chan struct{})
	var once sync.Once
	g.mu.Lock()
	g.hold = func(ctx context.Context, d DispatchInfo) {
		if d.RowID == resp {
			once.Do(func() { close(caught) })
			<-ctx.Done()
		}
	}
	g.mu.Unlock()
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer inside the first manager's gate", caught)
	h.m.Close()
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxPending || writeCalls(h, resp) != 0 {
		t.Fatalf("the answer before the restart: %+v, %d Write calls", r, writeCalls(h, resp))
	}

	g.mu.Lock()
	g.hold = nil
	g.asked = nil
	g.decide = func(d DispatchInfo) string {
		if d.RowID == resp {
			return WithdrawnReason(d.Kind)
		}
		return ""
	}
	g.mu.Unlock()
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the answer refused after the restart", func() bool {
		return h.outboxByID(th.ID)[resp].State == store.OutboxUndeliverable
	})
	g.mu.Lock()
	var d DispatchInfo
	for _, q := range g.asked {
		if q.RowID == resp {
			d = q
		}
	}
	g.mu.Unlock()
	want := wantAuth{store.AuthorityPerson, 1, "alice", "n-phone", aliceDeadline}
	if d.RowID != resp || d.Kind != kindRespond || d.ThreadID != th.ID || authOf(d) != want {
		t.Fatalf("after the restart the gate got %+v, want %+v", d, want)
	}
	if r := h.outboxByID(th.ID)[resp]; r.Reason != ReasonApprovalWithdrawn || writeCalls(h, resp) != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("the refused row: %+v", r)
	}
	if stored, err := h.st.GetRequest(bg, req.ID); err != nil || stored.Status != agent.ReqUndeliverable {
		t.Fatalf("the request: %+v, %v", stored, err)
	}
}
