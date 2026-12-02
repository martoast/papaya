package threads

import (
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// ---- a queued run is judged by its sender's authorisation ----
// (12 T7; the follow-up to reviews/chat-wire-e151221.md finding 1)

// refuseStalePolicy makes the fake gate refuse, as the hub does, a row
// decided by a caller under a policy version that is no longer the store's.
func refuseStalePolicy(t *testing.T, h *harness, g *fakeDispatchGate) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.decide = func(d DispatchInfo) string {
		if d.Policy == 0 {
			return "" // the manager's own line
		}
		cur, err := h.mem.PolicyVersion(bg)
		if err != nil || cur != d.Policy {
			return WithdrawnReason(d.Kind)
		}
		return ""
	}
}

// A run alice queued while her first one runs is started by the manager when
// the first ends, but its turn carries her authorisation from the send, so a
// policy change in between withdraws it: never written, the run cancelled,
// the row undeliverable with the reason, a notice that says so; the next run,
// queued by her under the current policy, starts and is written. The same
// after a manager restart between the change and the start (the decider is
// read back from the store).
func TestQueuedRunWithdrawnWhenItsSendersPolicyMoved(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "same manager"
		if restart {
			name = "after a restart"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			g := withDispatchGate(h)
			refuseStalePolicy(t, h, g)
			th := h.create(holdingAgent(true, false))
			a1 := h.send(th.ID, "first")
			waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
			b := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "second"})
			stored, err := h.st.GetRun(bg, b.RunID)
			if err != nil {
				t.Fatal(err)
			}
			want := agent.Decider{Authority: store.AuthorityPerson, Policy: 1, Login: "alice", Node: "n-phone", NotAfter: aliceDeadline}
			if stored.Status != agent.RunQueued || stored.Decider != want {
				t.Fatalf("the queued run: %+v", stored)
			}

			// Her access changes (a session ended elsewhere, a device removed:
			// any policy change); she sends again under the new version.
			if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
				t.Fatal(err)
			}
			alice2 := alice
			alice2.Policy = 2
			c := h.mustDo(alice2, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "third"})
			if restart {
				h.m.Close()
				h.m = h.newManager()
				if err := h.m.Resume(bg); err != nil {
					t.Fatal(err)
				}
			}

			endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
			waitFor(t, "the third run running", func() bool {
				r, err := h.st.GetRun(bg, c.RunID)
				return err == nil && r.Status == agent.RunRunning
			})
			bRun, err := h.st.GetRun(bg, b.RunID)
			if err != nil {
				t.Fatal(err)
			}
			if bRun.Status != agent.RunCancelled {
				t.Fatalf("the withdrawn run: %+v", bRun)
			}
			turn := msgOfItem(th.ID, b.ItemID)
			row := h.outboxByID(th.ID)[turn]
			if row.State != store.OutboxUndeliverable || row.Reason != ReasonMessageWithdrawn || writeCalls(h, turn) != 0 || loggedAt(h, th.ID, turn) != 0 {
				t.Fatalf("the withdrawn turn: %+v, %d Write calls", row, writeCalls(h, turn))
			}
			if row.Authority != want.Authority || row.Policy != 1 || row.Login != "alice" || row.Node != "n-phone" || row.NotAfter != aliceDeadline {
				t.Fatalf("the turn the manager wrote does not carry the run's decider: %+v", row)
			}
			n, err := h.st.GetItem(bg, noticeID(th.ID, "untrusted", turn))
			if err != nil {
				t.Fatalf("no notice: %v", err)
			}
			if p := string(n.Payload); !strings.Contains(p, "Your message was not sent: "+ReasonMessageWithdrawn) || !strings.Contains(p, "Send it again") {
				t.Fatalf("the notice: %s", p)
			}
			third := msgOfItem(th.ID, c.ItemID)
			if loggedAt(h, th.ID, third) == 0 {
				t.Fatal("the third message was not written")
			}
			if r := h.outboxByID(th.ID)[third]; r.Policy != 2 || r.Authority != store.AuthorityPerson {
				t.Fatalf("the third turn: %+v", r)
			}
		})
	}
}

// The permission change the manager makes for a queued run (lowered for a
// run from alice's worker machine) carries that run's decider, not the
// manager's, and so does its turn; a refusal of the change withdraws the
// run, never writing the turn, and the queue goes on.
func TestQueuedRunsModeChangeCarriesTheRunsAuthorisation(t *testing.T) {
	queued := func(t *testing.T, h *harness) (th agent.Thread, a1, a2 agent.Ack) {
		t.Helper()
		th = h.create(holdingAgent(true, false))
		a1 = h.send(th.ID, "first")
		waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
		a2 = h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from the desk"})
		full := agent.ModeFull
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &full})
		waitFor(t, "the thread in full access", func() bool { return h.thread(th.ID).PermMode == agent.ModeFull })
		return th, a1, a2
	}
	desk := wantAuth{store.AuthorityNone, 1, "alice", "n-desk", 0}

	t.Run("admitted", func(t *testing.T) {
		h := newHarness(t)
		g := withDispatchGate(h)
		th, a1, a2 := queued(t, h)
		endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
		waitFor(t, "the queued run running", func() bool { return h.runs(th.ID)[1].Status == agent.RunRunning })
		lowered, _ := modeWrites(h, th.ID, "run1.1", modeForRun)
		if len(lowered) != 1 {
			t.Fatalf("lowering writes: %v", lowered)
		}
		turn := msgOfItem(th.ID, a2.ItemID)
		g.mu.Lock()
		defer g.mu.Unlock()
		seen := map[string]bool{}
		for _, d := range g.asked {
			if d.RowID == lowered[0] || d.RowID == turn {
				if authOf(d) != desk {
					t.Fatalf("%s (%s) carries %+v, want the run's %+v", d.RowID, d.Kind, authOf(d), desk)
				}
				seen[d.RowID] = true
			}
		}
		if !seen[lowered[0]] || !seen[turn] {
			t.Fatalf("the gate was not asked about the change and the turn: %v", seen)
		}
	})

	t.Run("refused", func(t *testing.T) {
		h := newHarness(t)
		g := withDispatchGate(h)
		th, a1, a2 := queued(t, h)
		a3 := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from the phone"})
		g.mu.Lock()
		g.decide = func(d DispatchInfo) string {
			if d.Node == "n-desk" {
				return WithdrawnReason(d.Kind)
			}
			return ""
		}
		g.mu.Unlock()
		endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
		waitFor(t, "the phone's run running", func() bool { return h.runs(th.ID)[2].Status == agent.RunRunning })
		if r := h.runs(th.ID)[1]; r.ID != a2.RunID || r.Status != agent.RunCancelled {
			t.Fatalf("the desk's run: %+v", r)
		}
		turn := msgOfItem(th.ID, a2.ItemID)
		if r := h.outboxByID(th.ID)[turn]; r.State != store.OutboxUndeliverable || writeCalls(h, turn) != 0 {
			t.Fatalf("the desk's turn: %+v, %d Write calls", r, writeCalls(h, turn))
		}
		if lowered, _ := modeWrites(h, th.ID, "run1.1", modeForRun); len(lowered) != 0 {
			t.Fatalf("a refused change was written: %v", lowered)
		}
		if loggedAt(h, th.ID, msgOfItem(th.ID, a3.ItemID)) == 0 {
			t.Fatal("the phone's message was not written")
		}
	})
}
