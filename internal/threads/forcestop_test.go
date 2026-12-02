package threads

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// ---- F. forced stop ----

// askOpened is askOnce whose first turn also opens the agent's session
// ("sess-1"), so a later process is launched with resume.
func askOpened() scriptFunc {
	ask := askOnce()
	first := true
	return func(line json.RawMessage) []json.RawMessage {
		out := ask(line)
		if hubKind(line) == "user/" && first {
			first = false
			init := jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "sess-1", "permissionMode": "default"})
			out = append([]json.RawMessage{out[0], init}, out[1:]...)
		}
		return out
	}
}

func forceStop(threadID, clientID string) agent.ClientCommand {
	return agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: threadID, Force: true, ClientID: clientID}
}

// doAsync carries out cmd on its own goroutine, for a command that may be
// held on its way (a commit or a write the test holds).
func doAsync(h *harness, c agent.Caller, cmd agent.ClientCommand) <-chan agent.Ack {
	got := make(chan agent.Ack, 1)
	go func() { got <- h.do(c, cmd) }()
	return got
}

func ackOf(t *testing.T, got <-chan agent.Ack) agent.Ack {
	t.Helper()
	select {
	case ack := <-got:
		return ack
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the answer")
		return agent.Ack{}
	}
}

func forcedItem(t *testing.T, h *harness, threadID, proc string) (agent.Item, agent.Interrupt) {
	t.Helper()
	it := h.item(forcedItemID(threadID, proc))
	var in agent.Interrupt
	if err := json.Unmarshal(it.Payload, &in); err != nil {
		t.Fatal(err)
	}
	return it, in
}

func hasExit(h *harness, threadID, proc string) bool {
	for _, l := range h.r.logOf(threadID) {
		var ev runner.Event
		if l.Src == runner.SrcRunner && json.Unmarshal(l.Line, &ev) == nil && ev.Event == runner.EventExit && ev.Proc == proc {
			return true
		}
	}
	return false
}

// terminalEvents counts the run events that announced run id in a final
// status.
func terminalEvents(h *harness, threadID, runID string) []agent.RunStatus {
	var out []agent.RunStatus
	for _, ev := range h.events(threadID) {
		var r agent.Run
		if ev.Kind == agent.EventRun && json.Unmarshal(ev.Payload, &r) == nil && r.ID == runID &&
			!r.Status.Active() && r.Status != agent.RunQueued {
			out = append(out, r.Status)
		}
	}
	return out
}

// The stop is fenced before Stop is called: with Stop stalled, a row of the
// process that the sender had not reserved is undeliverable ("stopped") and
// never written, while the one it had reserved is unknown until its
// acknowledgement. The command is answered at its decision, its receipt
// stored with it. The exit then ends the run interrupted, says who stopped
// it, and the next message starts the next process with resume.
func TestForcedStopFencesBeforeStopping(t *testing.T) {
	h := newHarness(t)
	th := h.create(askOpened())
	a1 := h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp := "resp:" + req.ID
	held := h.r.addHook(&writeHook{match: func(id string, _ json.RawMessage) bool { return id == resp },
		beforeLog: make(chan struct{}), once: true})
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer reserved and with the runner", held.reached)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID})
	intr := lastRowOfKind(h, th.ID, kindInterrupt).ID // queued behind the answer: never reserved

	gate := holdStopsAtGate(h)
	ack := h.mustDo(alice, forceStop(th.ID, "c-force"))
	if ack.RunID != a1.RunID || ack.ItemID != forcedItemID(th.ID, "run1.1") {
		t.Fatalf("forced stop: %+v", ack)
	}
	waitFor(t, "the stop sent and stalled", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	waitFor(t, "the rows classified", func() bool {
		rows := h.outboxByID(th.ID)
		return rows[intr].State == store.OutboxUndeliverable && rows[resp].State == store.OutboxUnknown
	})
	if r := h.outboxByID(th.ID)[intr]; r.Reason != reasonStopped || writeCalls(h, intr) != 0 {
		t.Fatalf("the unreserved row: %+v, %d Write calls", r, writeCalls(h, intr))
	}
	if h.thread(th.ID).Status != agent.ThreadStopping {
		t.Fatalf("thread %s while the stop is in flight", h.thread(th.ID).Status)
	}
	close(held.beforeLog)
	waitFor(t, "the reserved answer acknowledged", func() bool { return h.outboxByID(th.ID)[resp].State == store.OutboxSent })

	close(gate)
	waitFor(t, "the run interrupted", func() bool {
		return h.runs(th.ID)[0].Status == agent.RunInterrupted && h.thread(th.ID).Status == agent.ThreadIdle
	})
	if st := terminalEvents(h, th.ID, a1.RunID); !slices.Equal(st, []agent.RunStatus{agent.RunInterrupted}) {
		t.Fatalf("final statuses announced: %v", st)
	}
	it, in := forcedItem(t, h, th.ID, "run1.1")
	if it.Status != agent.ItemCompleted || !in.Forced || !in.Done || in.By != "alice" || it.RunID != a1.RunID {
		t.Fatalf("stop item %+v %+v", it, in)
	}
	if stored, ok := storedAck(t, h, "alice", "c-force"); !ok || !stored.OK || stored.ItemID != ack.ItemID {
		t.Fatalf("receipt %+v %v", stored, ok)
	}
	if writeCalls(h, intr) != 0 || loggedAt(h, th.ID, intr) != 0 {
		t.Fatal("the unreserved row reached the runner")
	}

	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 || !strings.Contains(strings.Join(specs[1].Argv, " "), "--resume sess-1") {
		t.Fatalf("relaunch: %d specs, last %v", len(specs), specs[len(specs)-1].Argv)
	}
	if ws := h.r.writesTo(th.ID, "run1.2"); len(ws) == 0 {
		t.Fatal("nothing went to the next process")
	}
	if n := len(h.r.stopsOf()); n != 1 {
		t.Fatalf("%d stops", n)
	}
}

// The process the stop names has already ended and been replaced, and the
// manager has not seen it yet: the runner refuses the stop as stale. The
// replacement keeps running and is not fenced, the connection is kept. The
// command was accepted at its decision; the thread says the process already
// ended (the stop's item failed, a notice), and a later forced stop of that
// process is told so.
func TestForcedStopOfAnEndedProcess(t *testing.T) {
	h := newHarness(t)
	tr := newTapRunner(h.r)
	h.rebuild(func(c *Config) { c.Runners = tr })
	th := h.create(askOnce())
	a1 := h.send(th.ID, "work")
	h.pendingRequest(th.ID)
	attaches := attachCount(h)

	tr.hold(true)
	h.r.exit(th.ID, "exit", 0)
	if err := h.r.Start(bg, runner.Target{}, runner.Spec{Thread: th.ID}); err != nil {
		t.Fatal(err)
	}
	ack := h.mustDo(alice, forceStop(th.ID, "c-stale"))
	if ack.RunID != a1.RunID || ack.ItemID != forcedItemID(th.ID, "run1.1") {
		t.Fatalf("stale stop: %+v", ack)
	}
	if stored, ok := storedAck(t, h, "alice", "c-stale"); !ok || stored != ack {
		t.Fatalf("receipt %+v %v", stored, ok)
	}
	waitFor(t, "the stale refusal recorded", func() bool {
		it, err := h.st.GetItem(bg, forcedItemID(th.ID, "run1.1"))
		return err == nil && it.Status == agent.ItemFailed
	})
	if _, err := h.st.GetItem(bg, staleNoticeID(th.ID, "run1.1")); err != nil {
		t.Fatalf("no notice that the process had ended: %v", err)
	}
	if again := h.do(alice, forceStop(th.ID, "c-stale-2")); again.Code != CodeConflict || again.Error != msgStopStale {
		t.Fatalf("a repeat: %+v", again)
	}
	if got := h.r.stopsOf(); !slices.Equal(got, []string{"run1.1"}) {
		t.Fatalf("stops %v", got)
	}
	if h.thread(th.ID).Status == agent.ThreadStopping {
		t.Fatal("the thread still shows stopping")
	}

	tr.hold(false)
	waitFor(t, "the first run ended by its own exit", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	a2 := h.send(th.ID, "next")
	h.waitIdle(th.ID, 2)
	if !slices.Contains(h.r.writesTo(th.ID, "run1.2"), msgOfItem(th.ID, a2.ItemID)) {
		t.Fatalf("the replacement did not get the next turn: %v", h.r.writesTo(th.ID, "run1.2"))
	}
	if hasExit(h, th.ID, "run1.2") || len(h.r.stopsOf()) != 1 || attachCount(h) != attaches {
		t.Fatalf("the replacement was touched: exit %v, stops %v, attaches %d -> %d",
			hasExit(h, th.ID, "run1.2"), h.r.stopsOf(), attaches, attachCount(h))
	}
	if st := terminalEvents(h, th.ID, a1.RunID); len(st) != 1 {
		t.Fatalf("final statuses of the first run: %v", st)
	}
}

// Stop is stuck and the process does not end: at the deadline the thread
// says it could not confirm the stop, and a later forced stop is told; the
// fence stays, so nothing more is dispatched to that process. Its exit, when
// it comes, still ends the run interrupted and cancels its open request.
func TestForcedStopConfirmationDeadline(t *testing.T) {
	h := newHarness(t)
	th := h.create(askOnce())
	a1 := h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	gate := holdStopsAtGate(h)
	h.mustDo(alice, forceStop(th.ID, "c-force"))
	waitFor(t, "the deadline armed", func() bool { return h.timers.armed(defaultStopConfirmTimeout) == 1 })
	waitFor(t, "the stop sent", func() bool { return len(h.r.stopsOf()) == 1 })
	h.timers.fire(defaultStopConfirmTimeout)
	waitFor(t, "the deadline recorded", func() bool { return h.thread(th.ID).LastError == msgStopUnconfirmed })

	ack := h.do(alice, forceStop(th.ID, "c-force-2"))
	if ack.OK || ack.Code != CodeConflict || ack.Error != msgStopUnconfirmed {
		t.Fatalf("a forced stop after the deadline: %+v", ack)
	}
	if len(h.r.stopsOf()) != 1 {
		t.Fatalf("stops %v", h.r.stopsOf())
	}
	th2 := h.thread(th.ID)
	if th2.LastError != msgStopUnconfirmed || th2.Status != agent.ThreadStopping {
		t.Fatalf("thread after the deadline: %s %q", th2.Status, th2.LastError)
	}
	if _, err := h.st.GetItem(bg, stopNoticeID(th.ID, "run1.1")); err != nil {
		t.Fatalf("no notice: %v", err)
	}
	// The fence stays: an answer is refused, a steer becomes the next run,
	// and nothing reaches the process.
	writes := len(h.r.writesTo(th.ID, "run1.1"))
	if a := h.do(alice, respond(req, agent.DecideAllow)); a.OK || a.Code != CodeConflict {
		t.Fatalf("an answer to the stopped process: %+v", a)
	}
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "more", Mode: agent.SendSteer})
	if n := len(h.r.writesTo(th.ID, "run1.1")); n != writes {
		t.Fatalf("%d writes to the stopped process after the deadline", n-writes)
	}

	close(gate) // the stop finally acts: the runner logs the exit
	waitFor(t, "the run interrupted", func() bool { return h.runs(th.ID)[0].Status == agent.RunInterrupted })
	if r, err := h.st.GetRequest(bg, req.ID); err != nil || r.Status != agent.ReqCancelled {
		t.Fatalf("the open request: %+v %v", r, err)
	}
	h.waitIdle(th.ID, 2) // the steer, queued as the next run, runs in the next process
	if n := len(h.r.writesTo(th.ID, "run1.1")); n != writes {
		t.Fatalf("%d writes to the stopped process", n-writes)
	}
	if st := terminalEvents(h, th.ID, a1.RunID); !slices.Equal(st, []agent.RunStatus{agent.RunInterrupted}) {
		t.Fatalf("final statuses announced: %v", st)
	}
}

// A second forced stop while the first waits for the runner sends nothing
// more and gets the same answer; each has its receipt.
func TestDoubleForcedStop(t *testing.T) {
	h := newHarness(t)
	th := h.create(askOnce())
	a1 := h.send(th.ID, "work")
	h.pendingRequest(th.ID)
	gate := holdStopsAtGate(h)
	a := h.mustDo(alice, forceStop(th.ID, "c-1"))
	waitFor(t, "the stop sent", func() bool { return len(h.r.stopsOf()) == 1 })
	b := h.mustDo(alice, forceStop(th.ID, "c-2"))
	n := 0
	es, err := h.mem.ListAudit(bg, store.AuditFilter{ThreadID: th.ID})
	for _, e := range es {
		if e.Action == agent.CmdRunInterrupt {
			n++
		}
	}
	if err != nil || n != 2 {
		t.Fatalf("%d audit entries (%v)", n, err)
	}
	close(gate)
	if !a.OK || a.ClientID != "c-1" || b.ClientID != "c-2" {
		t.Fatalf("answers %+v %+v", a, b)
	}
	a.ClientID, b.ClientID = "", ""
	if a != b || a.RunID != a1.RunID {
		t.Fatalf("different answers: %+v %+v", a, b)
	}
	for _, id := range []string{"c-1", "c-2"} {
		if stored, ok := storedAck(t, h, "alice", id); !ok || !stored.OK {
			t.Fatalf("receipt %s: %+v %v", id, stored, ok)
		}
	}
	waitFor(t, "the run interrupted", func() bool { return h.runs(th.ID)[0].Status == agent.RunInterrupted })
	h.r.mu.Lock()
	done := h.r.stopsDone
	h.r.mu.Unlock()
	if got := h.r.stopsOf(); len(got) != 1 || done != 1 {
		t.Fatalf("stops %v, %d carried out", got, done)
	}
	// With the run over, a further forced stop has nothing to stop.
	if ack := h.mustDo(alice, forceStop(th.ID, "c-3")); ack.RunID != "" || len(h.r.stopsOf()) != 1 {
		t.Fatalf("a stop with no run: %+v, stops %v", ack, h.r.stopsOf())
	}
}

// A forced stop racing the end of the turn it means, in either order, leaves
// one final status for the run and a thread that works.
func TestForcedStopRacingTheTurnEnd(t *testing.T) {
	t.Run("the turn ends first", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(holdingAgent(true, false))
		a1 := h.send(th.ID, "work")
		waitFor(t, "the turn open", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
		endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
		h.waitIdle(th.ID, 1)
		ack := h.mustDo(alice, forceStop(th.ID, ""))
		if ack.RunID != "" || len(h.r.stopsOf()) != 0 {
			t.Fatalf("a stop after the turn ended: %+v, stops %v", ack, h.r.stopsOf())
		}
		if st := terminalEvents(h, th.ID, a1.RunID); !slices.Equal(st, []agent.RunStatus{agent.RunCompleted}) {
			t.Fatalf("final statuses: %v", st)
		}
	})
	t.Run("the stop goes first", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(holdingAgent(true, false))
		a1 := h.send(th.ID, "work")
		waitFor(t, "the turn open", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
		gate := holdStopsAtGate(h)
		got := doAsync(h, alice, forceStop(th.ID, ""))
		waitFor(t, "the stop sent", func() bool { return len(h.r.stopsOf()) == 1 })
		endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
		waitFor(t, "the turn over", func() bool { return h.runs(th.ID)[0].Status == agent.RunCompleted })
		close(gate)
		if ack := ackOf(t, got); !ack.OK {
			t.Fatalf("forced stop: %+v", ack)
		}
		waitFor(t, "the process ended and the stop settled", func() bool {
			it, err := h.st.GetItem(bg, forcedItemID(th.ID, "run1.1"))
			return err == nil && it.Status == agent.ItemCompleted && hasExit(h, th.ID, "run1.1")
		})
		if st := terminalEvents(h, th.ID, a1.RunID); !slices.Equal(st, []agent.RunStatus{agent.RunCompleted}) {
			t.Fatalf("final statuses: %v", st)
		}
		if s := h.thread(th.ID).Status; s != agent.ThreadIdle {
			t.Fatalf("thread %s", s)
		}
		a2 := h.send(th.ID, "next")
		waitFor(t, "the next run in the next process", func() bool {
			return slices.Contains(h.r.writesTo(th.ID, "run1.2"), msgOfItem(th.ID, a2.ItemID))
		})
	})
}

// A caller who may not stop the thread is refused with nothing written:
// another member does not learn it exists, and a caller whose authority was
// revoked meanwhile is refused at the commit, before any fence or Stop.
func TestForcedStopRefusedWritesNothing(t *testing.T) {
	h := newHarness(t)
	th := h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	evs, rows := len(h.events(th.ID)), len(h.outbox(th.ID))

	if ack := h.do(bob, forceStop(th.ID, "c-bob")); ack.Code != CodeNotFound {
		t.Fatalf("another member: %+v", ack)
	}
	if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
		t.Fatal(err)
	}
	if ack := h.do(alice, forceStop(th.ID, "c-revoked")); ack.Code != CodeForbidden {
		t.Fatalf("a revoked caller: %+v", ack)
	}
	if len(h.events(th.ID)) != evs || len(h.outbox(th.ID)) != rows || len(h.r.stopsOf()) != 0 {
		t.Fatal("a refused stop wrote something or reached the runner")
	}
	for _, c := range []struct{ login, id string }{{"bob", "c-bob"}, {"alice", "c-revoked"}} {
		if _, ok := storedAck(t, h, c.login, c.id); ok {
			t.Fatalf("receipt for %s", c.id)
		}
	}
	if _, err := h.st.GetItem(bg, forcedItemID(th.ID, "run1.1")); err == nil {
		t.Fatal("a stop item was stored")
	}
	// Nothing was fenced: an answer from a caller under the current policy
	// reaches the process.
	now := alice
	now.Policy = 2
	h.mustDo(now, respond(req, agent.DecideAllow))
	waitFor(t, "the answer delivered", func() bool { return h.outboxByID(th.ID)["resp:"+req.ID].State == store.OutboxSent })
}

// A forced stop in flight survives a hub restart: the fresh actor fences the
// process again, asks the runner again, and the exit ends the run interrupted.
func TestForcedStopSurvivesARestart(t *testing.T) {
	h := newHarness(t)
	th := h.create(askOnce())
	a1 := h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	h.r.mu.Lock()
	h.r.holdStops = true // accepted, but the process keeps running
	h.r.mu.Unlock()
	if ack := h.mustDo(alice, forceStop(th.ID, "")); ack.ItemID != forcedItemID(th.ID, "run1.1") {
		t.Fatalf("forced stop: %+v", ack)
	}
	h.m.Close()
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the stop asked again", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1", "run1.1"}) })
	writes := len(h.r.writesTo(th.ID, "run1.1"))
	if a := h.do(alice, respond(req, agent.DecideAllow)); a.OK || a.Code != CodeConflict {
		t.Fatalf("an answer to the stopped process after a restart: %+v", a)
	}
	h.r.exit(th.ID, "killed", 137)
	waitFor(t, "the run interrupted", func() bool { return h.runs(th.ID)[0].Status == agent.RunInterrupted })
	if n := len(h.r.writesTo(th.ID, "run1.1")); n != writes {
		t.Fatalf("%d writes to the stopped process", n-writes)
	}
	if st := terminalEvents(h, th.ID, a1.RunID); !slices.Equal(st, []agent.RunStatus{agent.RunInterrupted}) {
		t.Fatalf("final statuses: %v", st)
	}
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
}

// With no process running the run (none has started for it), a forced stop
// has nothing to ask the runner: the run ends at once, cancelled, since its
// message never reached an agent.
func TestForcedStopBeforeAnyProcess(t *testing.T) {
	h := newHarness(t)
	h.backoff = time.Hour
	h.m.Close()
	h.m = h.newManager()
	h.r.mu.Lock()
	h.r.failAtt = 1 // the machine does not answer
	h.r.mu.Unlock()
	th := h.create(echoAgent())
	a1 := h.send(th.ID, "work")
	waitFor(t, "the thread offline", func() bool { return h.thread(th.ID).Offline })
	// No process was ever started for the run: it is cancelled here.
	ack := h.mustDo(alice, forceStop(th.ID, ""))
	if ack.RunID != a1.RunID {
		t.Fatalf("forced stop: %+v", ack)
	}
	if r := h.runs(th.ID)[0]; r.Status != agent.RunCancelled {
		t.Fatalf("run %+v", r)
	}
	if r := h.outboxByID(th.ID)[msgOfItem(th.ID, a1.ItemID)]; r.State != store.OutboxUndeliverable || r.Reason != reasonStopped {
		t.Fatalf("the message row: %+v", r)
	}
	if len(h.r.stopsOf()) != 0 {
		t.Fatal("a stop was sent with no process")
	}
}
