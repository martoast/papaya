package threads

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// ---- J. a stop names the process it is for ----

// A stop of a retired process that is still on its way when that process has
// ended, and a new message has started another, must not stop the new one.
func TestStaleStopDoesNotReachTheNewProcess(t *testing.T) {
	h := newHarness(t)
	stopGate := make(chan struct{})
	h.r.mu.Lock()
	h.r.stopGate = stopGate
	h.r.mu.Unlock()
	th, _, gate, _, _, _ := queueBehindAHeldWrite(t, h)
	h.r.emit(th.ID, violation)
	waitFor(t, "the stop of the retired process sent and held", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })

	// The retired process ends by itself while its stop is held; the held
	// write then meets no process.
	h.r.exit(th.ID, "exit", 1)
	close(gate.beforeLog)
	waitFor(t, "the first run failed", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)

	close(stopGate)
	waitFor(t, "the held stop answered", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return h.r.stopsDone == 1
	})
	ack := h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	h.r.mu.Lock()
	proc := h.r.threads[th.ID].proc
	h.r.mu.Unlock()
	if proc != "run1.2" {
		t.Fatalf("running process %q after the stale stop, want run1.2", proc)
	}
	for _, l := range h.r.logOf(th.ID) {
		var ev runner.Event
		if l.Src == runner.SrcRunner && json.Unmarshal(l.Line, &ev) == nil && ev.Event == runner.EventExit && ev.Proc == "run1.2" {
			t.Fatalf("the new process was stopped: %s", l.Line)
		}
	}
	if got := h.r.stopsOf(); !slices.Equal(got, []string{"run1.1"}) {
		t.Fatalf("stops %v: every stop names the retired process, and only one is sent", got)
	}
	if w := h.r.writesTo(th.ID, "run1.2"); len(w) == 0 || w[len(w)-1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the new process: %v", w)
	}
}

// ---- K. an outbox row says why it was not delivered ----

func TestOutboxRowsCarryTheirReason(t *testing.T) {
	t.Run("process retired", func(t *testing.T) {
		h := newHarness(t)
		th, _, _, s1, resp, model := queueBehindAHeldWrite(t, h)
		h.r.emit(th.ID, violation)
		waitFor(t, "the outbox settled", func() bool {
			rows := h.outboxByID(th.ID)
			return rows[resp].State == store.OutboxUndeliverable && rows[model].State == store.OutboxUndeliverable &&
				rows[s1].State == store.OutboxUnknown
		})
		rows := h.outboxByID(th.ID)
		want := "the agent process was retired: the agent reused a request id that was still open"
		for _, id := range []string{resp, model} {
			if rows[id].Reason != want {
				t.Errorf("%s: reason %q, want %q", id, rows[id].Reason, want)
			}
		}
		if rows[s1].Reason != "logged but never confirmed written" {
			t.Errorf("held row: reason %q", rows[s1].Reason)
		}
	})

	t.Run("process ended", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(newPlayer(t, "02-approve"))
		h.send(th.ID, "touch d.txt")
		req := h.pendingRequest(th.ID)
		// The answer is logged, then the agent dies before it is written; a
		// settings change waits behind it.
		gate := h.r.addHook(&writeHook{
			match:     func(id string, _ json.RawMessage) bool { return id == "resp:"+req.ID },
			beforeLog: make(chan struct{}), dieBeforeWr: true, once: true,
		})
		h.mustDo(alice, respond(req, agent.DecideAllow))
		<-gate.reached
		model := "sonnet"
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &model})
		var set string
		for _, r := range h.outbox(th.ID) {
			if r.Kind == kindSet {
				set = r.ID
			}
		}
		close(gate.beforeLog)
		waitFor(t, "the outbox settled", func() bool {
			rows := h.outboxByID(th.ID)
			return rows["resp:"+req.ID].State == store.OutboxUnknown && rows[set].State == store.OutboxUndeliverable
		})
		rows := h.outboxByID(th.ID)
		if r := rows["resp:"+req.ID].Reason; r != "logged but never confirmed written" {
			t.Errorf("answer: reason %q", r)
		}
		if r := rows[set].Reason; r != "the agent process ended" {
			t.Errorf("settings change: reason %q", r)
		}
		// A row that becomes sent carries no reason.
		for _, r := range h.outbox(th.ID) {
			if r.State == store.OutboxSent && r.Reason != "" {
				t.Errorf("sent row %s has reason %q", r.ID, r.Reason)
			}
		}
	})

	t.Run("runner refused the line for an earlier process", func(t *testing.T) {
		// The runner's refusal reaches the actor after the log has shown the
		// process change but before anything settled the row. The actor is
		// driven directly: no goroutine of it runs.
		h := newHarness(t)
		th := h.create(nil)
		row := store.OutboxEntry{ID: "o-set", Kind: kindSet, Line: json.RawMessage(`{}`), Proc: "run1.1", CreatedAt: testNow}
		if _, err := h.mem.CommitBatch(bg, th.ID, store.Batch{Outbox: []store.OutboxEntry{row}}); err != nil {
			t.Fatal(err)
		}
		a := newActor(h.m, h.thread(th.ID), h.adapter)
		defer a.cancel()
		a.proc, a.link = "run1.2", &link{id: 1}
		a.handleSendResult(sendResult{link: 1, row: row, proc: "run1.1", err: runner.ErrStaleProcess})
		got := h.outboxByID(th.ID)["o-set"]
		if got.State != store.OutboxUndeliverable || got.Reason != "the runner refused the line for an earlier process" {
			t.Fatalf("row %+v", got)
		}
	})
}

// ---- L. the resume point comes from hello ----

// A log with three processes, where the stored runner_seq falls in the middle
// of the second, which has since ended: a hub with no memory resumes from the
// second process's start record, never feeds the first process's lines to the
// session, and applies the second's result and exit, which come after the
// cursor.
func TestResumeFromTheProcessOfTheFirstUncommittedLine(t *testing.T) {
	h := newHarness(t)
	rec := newRecAdapter(claude.Adapter{})
	h.adapter = rec
	h.m.Close()
	h.m = h.newManager()
	echo := echoAgent()
	turns := 0
	var heldResult json.RawMessage // guarded by h.r.mu: the script runs under it
	script := scriptFunc(func(line json.RawMessage) []json.RawMessage {
		out := echo(line)
		if hubKind(line) != "user/" {
			return out
		}
		if turns++; turns != 2 {
			return out
		}
		heldResult = out[len(out)-1] // the second turn works, but its result waits
		return out[:len(out)-1]
	})
	th := h.create(script)
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	h.r.exit(th.ID, "idle", 0)
	h.send(th.ID, "two")
	waitFor(t, "the second turn committed up to the end of the log", func() bool {
		return h.runs(th.ID)[1].Status == agent.RunRunning && h.thread(th.ID).RunnerSeq == int64(len(h.r.logOf(th.ID)))
	})
	h.r.mu.Lock()
	secondStart, result := h.r.threads[th.ID].procSeq, heldResult
	attaches := len(h.r.attaches)
	h.r.mu.Unlock()
	before := h.thread(th.ID)
	if before.RunnerSeq <= secondStart {
		t.Fatalf("setup: runner_seq %d is not inside the second process (start %d)", before.RunnerSeq, secondStart)
	}
	h.m.Close()

	// While the hub is down the second process finishes its turn and exits,
	// and a third starts.
	h.r.emit(th.ID, result)
	h.r.exit(th.ID, "idle", 0)
	if err := h.r.Start(bg, runner.Target{}, runner.Spec{Thread: th.ID, Agent: agent.KindClaude}); err != nil {
		t.Fatal(err)
	}
	rec.reset()
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	snapshotOf(t, h, th.ID)
	waitFor(t, "the second run completed and the third process initialised", func() bool {
		return h.runs(th.ID)[1].Status == agent.RunCompleted && len(h.r.writesTo(th.ID, "run1.3")) == 1
	})
	h.r.mu.Lock()
	got := slices.Clone(h.r.attaches[attaches:])
	h.r.mu.Unlock()
	if len(got) < 2 || got[0] != before.RunnerSeq || got[1] != secondStart-1 {
		t.Fatalf("attaches %v, want [%d %d ...]", got, before.RunnerSeq, secondStart-1)
	}
	fed := rec.fed()
	if len(fed) == 0 || fed[0] != secondStart {
		t.Fatalf("fed %v, want it to start at the second process's start %d", fed, secondStart)
	}
	for _, seq := range fed {
		if seq < secondStart {
			t.Fatalf("line %d of the first process was fed to the session", seq)
		}
	}
	// Lines at or below runner_seq were committed before the restart and only
	// rebuilt the session: no event since repeats an item exactly as it was
	// last announced before the restart.
	last := map[string]string{}
	for _, ev := range h.events(th.ID) {
		if ev.Kind != agent.EventItem {
			continue
		}
		var it agent.Item
		if err := json.Unmarshal(ev.Payload, &it); err != nil {
			t.Fatal(err)
		}
		if ev.Seq > before.LastSeq && last[it.ID] == string(ev.Payload) {
			t.Fatalf("item %s was committed again unchanged", it.ID)
		}
		if ev.Seq <= before.LastSeq {
			last[it.ID] = string(ev.Payload)
		}
	}
	// The second process's exit was applied: the next message goes to the
	// third.
	ack := h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if w := h.r.writesTo(th.ID, "run1.3"); len(w) != 2 || w[1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the third process: %v", w)
	}
}

// ---- M. a decision uses the store's checks ----

// spyStore records every batch that carries a decision check.
type spyStore struct {
	store.Store
	mu        sync.Mutex
	decisions []store.Batch
}

func (s *spyStore) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if len(b.ExpectPending) > 0 {
		s.mu.Lock()
		s.decisions = append(s.decisions, b)
		s.mu.Unlock()
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

func TestDecisionBatchChecksPendingAndProcess(t *testing.T) {
	h := newHarness(t)
	spy := &spyStore{Store: h.mem}
	h.st = spy
	h.m.Close()
	h.m = h.newManager()
	th := h.create(newPlayer(t, "02-approve"))
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	h.mustDo(alice, respond(req, agent.DecideAllow))
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.decisions) != 1 {
		t.Fatalf("%d decision batches", len(spy.decisions))
	}
	b := spy.decisions[0]
	if !slices.Equal(b.ExpectPending, []string{req.ID}) || b.ExpectProc != "run1.1" || req.Proc != "run1.1" || b.ExpectPolicy != alice.Policy {
		t.Fatalf("checks: pending %v proc %q policy %d (request proc %q)", b.ExpectPending, b.ExpectProc, b.ExpectPolicy, req.Proc)
	}
	if len(b.Requests) != 1 {
		t.Fatalf("requests in the decision: %+v", b.Requests)
	}
	up := b.Requests[0]
	if up.Kind != req.Kind || up.NativeID != req.NativeID || up.Proc != req.Proc || up.RunID != req.RunID ||
		up.ItemID != req.ItemID || up.CreatedAt != req.CreatedAt || !bytes.Equal(up.Payload, req.Payload) ||
		up.Status != agent.ReqPending || up.AnsweredBy != "alice" {
		t.Fatalf("decided request %+v\nstored %+v", up, req)
	}
}

// The adapter's "resolved" update carries no answerer and its own shape of
// the answer; the decision's attribution survives it, in the store and in
// what subscribers are told.
func TestAdapterResolvedUpdateKeepsTheDecision(t *testing.T) {
	h := newHarness(t)
	th := h.create(newPlayer(t, "02-approve"))
	h.send(th.ID, "touch d.txt")
	req := h.pendingRequest(th.ID)
	h.mustDo(alice, respond(req, agent.DecideAllow))
	decided, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if decided.AnsweredBy != "alice" || !strings.Contains(string(decided.Answer), `"by":"alice"`) {
		t.Fatalf("decision: %+v (answer %s)", decided, decided.Answer)
	}
	h.waitIdle(th.ID, 1)
	got, err := h.st.GetRequest(bg, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != agent.ReqResolved || got.ResolvedAt == 0 || got.AnsweredBy != "alice" || !bytes.Equal(got.Answer, decided.Answer) {
		t.Fatalf("after the adapter's update: %+v (answer %s), decided answer %s", got, got.Answer, decided.Answer)
	}
	var last agent.Request
	for _, ev := range h.events(th.ID) {
		var r agent.Request
		if ev.Kind == agent.EventRequest && json.Unmarshal(ev.Payload, &r) == nil && r.ID == req.ID {
			last = r
		}
	}
	if last.Status != agent.ReqResolved || last.AnsweredBy != "alice" || !bytes.Equal(last.Answer, decided.Answer) {
		t.Fatalf("the last announcement of the request: %+v (answer %s)", last, last.Answer)
	}
}

// A withdrawal the adapter reports for a request the store already holds as
// final changes nothing: the batch neither writes nor announces a status the
// store would refuse to take (it keeps the stored one).
func TestCancelLeavesAFinalRequest(t *testing.T) {
	h := newHarness(t)
	th := h.create(nil)
	req := agent.Request{ID: "q1", Kind: agent.ReqCommand, Status: agent.ReqResolved, Proc: "run1.1", ResolvedAt: 5,
		Answer: json.RawMessage(`{"decision":"allow","by":"alice"}`), AnsweredBy: "alice"}
	if _, err := h.mem.CommitBatch(bg, th.ID, store.Batch{Requests: []agent.Request{req}}); err != nil {
		t.Fatal(err)
	}
	a := newActor(h.m, h.thread(th.ID), h.adapter)
	defer a.cancel()
	b := a.newBatch()
	if err := b.cancelRequest("q1", 9); err != nil {
		t.Fatal(err)
	}
	if len(b.reqs) != 0 || len(b.order) != 0 {
		t.Fatalf("the batch changes the request: %+v", b.reqs)
	}
	// The adapter's later update of a final request is announced as stored.
	up := req
	up.Status, up.ResolvedAt, up.Answer, up.AnsweredBy = agent.ReqCancelled, 9, nil, ""
	if err := b.agentRequest(up); err != nil {
		t.Fatal(err)
	}
	if got := b.reqs["q1"]; got.Status != agent.ReqResolved || got.ResolvedAt != 5 || got.AnsweredBy != "alice" {
		t.Fatalf("announced as %+v", got)
	}
	if err := a.commit(b); err != nil {
		t.Fatal(err)
	}
	stored, err := h.st.GetRequest(bg, "q1")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Status != agent.ReqResolved || stored.ResolvedAt != 5 || stored.AnsweredBy != "alice" || string(stored.Answer) != string(req.Answer) {
		t.Fatalf("stored %+v", stored)
	}
}
