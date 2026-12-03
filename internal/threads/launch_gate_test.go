package threads

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// ---- starting an agent passes the dispatch gate ----
// (reviews/chat-wire-618c51d.md, blocking 1)

// holdLaunch makes the fake gate hold the nth launch question (counted from
// 1 over the gate's life) until release is closed or the asking context ends.
// reached is closed when that question arrives.
func holdLaunch(g *fakeDispatchGate, nth int) (reached, release chan struct{}) {
	reached, release = make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	n := 0
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = func(ctx context.Context, d DispatchInfo) {
		if !d.Launch {
			return
		}
		mu.Lock()
		n++
		mine := n == nth
		mu.Unlock()
		if !mine {
			return
		}
		close(reached)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	return reached, release
}

func startCalls(h *harness) int {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	return len(h.r.specs)
}

func launchQuestions(g *fakeDispatchGate, from int) []DispatchInfo {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []DispatchInfo
	for _, d := range g.asked[from:] {
		if d.Launch {
			out = append(out, d)
		}
	}
	return out
}

// A full-access turn on a thread whose runner does not exist yet: the launch
// is held at the gate just before Start; the sender's authority ends (a
// policy change, or a hub restart, which moves the policy version too); the
// launch goes on. Start is never called for that run, the runner has no log
// at all (so no process record), the turn is undeliverable with the reason,
// the run cancelled, the thread says why. Fresh work under the current
// policy then starts a process and completes.
func TestLaunchGateRefusesARevokedFullAccessRun(t *testing.T) {
	for _, restart := range []bool{false, true} {
		name := "authority ended"
		if restart {
			name = "hub restart"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			g := withDispatchGate(h)
			refuseStalePolicy(t, h, g)
			th := h.create(echoAgent())
			full := agent.ModeFull
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &full})
			waitFor(t, "the thread in full access", func() bool { return h.thread(th.ID).PermMode == agent.ModeFull })

			// The second launch question of the run is the one held through
			// Start; the first is asked before the binary is installed.
			reached, release := holdLaunch(g, 2)
			a := h.send(th.ID, "go")
			waitClosed(t, "the launch held just before Start", reached)

			if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
				t.Fatal(err)
			}
			if restart {
				h.m.Close() // the held launch's context ends with its actor
				h.m = h.newManager()
				if err := h.m.Resume(bg); err != nil {
					t.Fatal(err)
				}
			} else {
				close(release)
			}

			waitFor(t, "the run cancelled", func() bool {
				r, err := h.st.GetRun(bg, a.RunID)
				return err == nil && r.Status == agent.RunCancelled
			})
			if n := startCalls(h); n != 0 {
				t.Fatalf("%d Start calls for a withdrawn run", n)
			}
			if l := h.r.logOf(th.ID); len(l) != 0 {
				t.Fatalf("the runner has a log: %+v", l)
			}
			turn := msgOfItem(th.ID, a.ItemID)
			row := h.outboxByID(th.ID)[turn]
			if row.State != store.OutboxUndeliverable || row.Reason != ReasonMessageWithdrawn {
				t.Fatalf("the turn: %+v", row)
			}
			n, err := h.st.GetItem(bg, noticeID(th.ID, "untrusted", turn))
			if err != nil {
				t.Fatalf("no notice: %v", err)
			}
			if p := string(n.Payload); !strings.Contains(p, "Your message was not sent: "+ReasonMessageWithdrawn) {
				t.Fatalf("the notice: %s", p)
			}
			launches := launchQuestions(g, 0)
			if len(launches) < 2 {
				t.Fatalf("launch questions: %+v", launches)
			}
			for _, d := range launches {
				if d.RowID != turn || d.Kind != kindTurn || d.Authority != store.AuthorityPerson || d.Policy != 1 ||
					d.Login != "alice" || d.Node != "n-phone" || d.NotAfter != aliceDeadline || d.Machine != "m1" {
					t.Fatalf("a launch question that is not the run's turn as stored: %+v", d)
				}
			}

			// Fresh, authorised work on the same thread starts a process.
			alice2 := alice
			alice2.Policy = 2
			b := h.mustDo(alice2, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "again"})
			waitFor(t, "the fresh run completed", func() bool {
				r, err := h.st.GetRun(bg, b.RunID)
				return err == nil && r.Status == agent.RunCompleted
			})
			if n := startCalls(h); n != 1 {
				t.Fatalf("%d Start calls, want 1 for the fresh run", n)
			}
		})
	}
}

// A queued run whose sender's authority ended is refused at the launch and
// the next queued run, judged on its own authorisation, starts. After a
// restart with nothing pending, nothing is launched and the gate is not asked
// about a launch.
func TestLaunchGateJudgesEachQueuedRunAndStartsNothingUnasked(t *testing.T) {
	h := newHarness(t)
	g := withDispatchGate(h)
	refuseStalePolicy(t, h, g)
	th := h.create(echoAgent())
	reached, release := holdLaunch(g, 1)
	a := h.send(th.ID, "first")
	waitClosed(t, "the first run's launch at the gate", reached)
	if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
		t.Fatal(err)
	}
	alice2 := alice
	alice2.Policy = 2
	b := h.mustDo(alice2, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "second"})
	if r, err := h.st.GetRun(bg, b.RunID); err != nil || r.Status != agent.RunQueued {
		t.Fatalf("the second run is not queued: %+v %v", r, err)
	}
	close(release)
	waitFor(t, "the second run completed", func() bool {
		r, err := h.st.GetRun(bg, b.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	if r, err := h.st.GetRun(bg, a.RunID); err != nil || r.Status != agent.RunCancelled {
		t.Fatalf("the first run: %+v %v", r, err)
	}
	if n := startCalls(h); n != 1 {
		t.Fatalf("%d Start calls, want 1", n)
	}

	// The agent exits (the fake logs it at once) and the hub restarts: the
	// new actor replays the exit, nothing is pending, nothing is launched.
	h.r.exit(th.ID, "idle", 0)
	g.mu.Lock()
	asked := len(g.asked)
	g.mu.Unlock()
	h.m.Close()
	// Counted before Resume: the restarted actor may attach during it (an
	// exit the old actor had not applied leaves the process stored, and
	// Resume reattaches a thread with one while idle close is on).
	attaches := attachCount(h)
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	title := "after the restart"
	h.mustDo(alice2, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	// The restarted actor reads the log; a launch could only be decided
	// once it has.
	waitFor(t, "the restarted actor attached", func() bool { return attachCount(h) >= attaches+1 })
	h.mustDo(alice2, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	if n := startCalls(h); n != 1 {
		t.Fatalf("%d Start calls after a restart with nothing pending", n)
	}
	if l := launchQuestions(g, asked); len(l) != 0 {
		t.Fatalf("a launch was asked for with nothing pending: %+v", l)
	}
}
