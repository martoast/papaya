package threads

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// ---- R. the handoff reservation: a cancelled or fenced row never leaves ----

// heldHandoff pauses the sender at one row, either just before its
// reservation or just after it, and reports the reservation's outcome.
type heldHandoff struct {
	reached chan struct{} // closed when the sender is paused at the row
	release chan struct{} // closed by the test to let it go on
	decided chan bool     // the reservation's outcome: true when the row was handed over
}

// holdHandoff installs the pause on h's manager; set it before the thread is
// first used. match is called on the sender goroutine.
func holdHandoff(t *testing.T, h *harness, match func(id string) bool, afterReserve bool) *heldHandoff {
	t.Helper()
	hh := &heldHandoff{reached: make(chan struct{}), release: make(chan struct{}), decided: make(chan bool, 1)}
	// Cleanups run last-in first-out: this one frees a paused sender before
	// the harness closes the manager, should the test fail on the way.
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	var once sync.Once
	pause := func() {
		once.Do(func() {
			close(hh.reached)
			select {
			case <-hh.release:
			case <-ended:
			}
		})
	}
	h.m.beforeHandoff = func(id string) {
		if !afterReserve && match(id) {
			pause()
		}
	}
	h.m.afterHandoff = func(id string, handed bool) {
		if !match(id) {
			return
		}
		select {
		case hh.decided <- handed:
		default:
		}
		if afterReserve {
			pause()
		}
	}
	return hh
}

func (hh *heldHandoff) outcome(t *testing.T) bool {
	t.Helper()
	select {
	case handed := <-hh.decided:
		return handed
	case <-time.After(15 * time.Second):
		t.Fatal("timed out waiting for the sender's reservation")
		return false
	}
}

func isModeRow(id string) bool {
	_, _, ok := parseModeRow(id)
	return ok
}

// lowerWithWorkBehind brings a thread in auto to: a lowering to supervised
// asked for, its row with the sender, and a message sent behind it.
func lowerWithWorkBehind(t *testing.T, h *harness, hh *heldHandoff) (th agent.Thread, set string, two agent.Ack) {
	t.Helper()
	th = h.create(holdingAgent(false, true))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	sup := agent.ModeSupervised
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &sup})
	set = lastRowOfKind(h, th.ID, kindSet).ID
	waitClosed(t, "the change with the sender", hh.reached)
	two = h.send(th.ID, "two")
	waitFor(t, "the confirmation deadline armed", func() bool { return h.timers.armed(30*time.Second) == 1 })
	return th, set, two
}

func writeCalls(h *harness, id string) int {
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	n := 0
	for _, w := range h.r.writes {
		if w.id == id {
			n++
		}
	}
	return n
}

// The deadline of a permission change fires while its row is queued with the
// sender, before the reservation: the cancel wins, the row is never written
// and is undeliverable, and the sender, released, writes nothing for it.
func TestModeDeadlineWithdrawsAWriteNotYetHandedOver(t *testing.T) {
	h := newHarness(t)
	hh := holdHandoff(t, h, isModeRow, false)
	th, set, two := lowerWithWorkBehind(t, h, hh)

	h.timers.fire(30 * time.Second)
	waitFor(t, "the change withdrawn", func() bool {
		r := h.outboxByID(th.ID)[set]
		return r.State == store.OutboxUndeliverable && r.Reason == reasonModeUnconfirmed
	})
	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed over a change withdrawn at its deadline")
	}
	waitFor(t, "the work behind it failed", func() bool { return h.runs(th.ID)[1].Status == agent.RunFailed })
	h.send(th.ID, "three") // the sender writes in order: this proves the change's job is done
	h.waitIdle(th.ID, 3)
	if n := writeCalls(h, set); n != 0 || loggedAt(h, th.ID, set) != 0 {
		t.Fatalf("%d Write calls for the withdrawn change", n)
	}
	if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, two.ItemID)) {
		t.Fatal("the message behind the change reached the runner")
	}
	if r := h.outboxByID(th.ID)[set]; r.State != store.OutboxUndeliverable {
		t.Fatalf("change row %+v", r)
	}
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
}

// The deadline fires just after the sender reserved the row: the reservation
// wins, the row is written, its outcome is unknown until the acknowledgement
// proves it sent, and the work behind it still fails.
func TestModeDeadlineAfterTheReservationLeavesTheOutcomeUnknown(t *testing.T) {
	h := newHarness(t)
	hh := holdHandoff(t, h, isModeRow, true)
	th, set, two := lowerWithWorkBehind(t, h, hh)
	if !hh.outcome(t) {
		t.Fatal("setup: the reservation was refused")
	}

	h.timers.fire(30 * time.Second)
	waitFor(t, "the change unknown", func() bool {
		r := h.outboxByID(th.ID)[set]
		return r.State == store.OutboxUnknown && r.Reason == reasonModeGivenUp
	})
	waitFor(t, "the work behind it failed", func() bool { return h.runs(th.ID)[1].Status == agent.RunFailed })
	close(hh.release)
	waitFor(t, "the acknowledgement recorded", func() bool { return h.outboxByID(th.ID)[set].State == store.OutboxSent })
	if r := h.outboxByID(th.ID)[set]; writeCalls(h, set) != 1 || r.SentSeq != loggedAt(h, th.ID, set) {
		t.Fatalf("change row %+v, logged at %d", r, loggedAt(h, th.ID, set))
	}
	h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, two.ItemID)) {
		t.Fatal("the message behind the change reached the runner")
	}
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
	// A lowering that may have taken effect leaves nothing above the setting.
	if s := h.r.stopsOf(); len(s) != 0 {
		t.Fatalf("stops %v", s)
	}
}

// A raise that gets no answer in time leaves the process possibly in full
// while the setting stays auto: the process is fenced and stopped. The answer
// that comes later, confirming full, changes neither the setting nor the
// fence, in the same hub or in a new one; the next message runs in a new
// process launched in auto.
func TestLateAnswerToATimedOutRaise(t *testing.T) {
	setup := func(t *testing.T) (*harness, agent.Thread, string) {
		t.Helper()
		h := newHarness(t)
		h.r.mu.Lock()
		h.r.holdStops = true // the process lives on, so that it can answer late
		h.r.mu.Unlock()
		th := h.create(holdingAgent(false, true))
		h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		full := agent.ModeFull
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &full})
		set := lastRowOfKind(h, th.ID, kindSet).ID
		waitFor(t, "the raise written", func() bool { return h.outboxByID(th.ID)[set].State == store.OutboxSent })
		waitFor(t, "the confirmation deadline armed", func() bool { return h.timers.armed(30*time.Second) == 1 })
		h.timers.fire(30 * time.Second)
		waitFor(t, "the process fenced and stopped", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "mode", set)); err != nil {
			t.Fatalf("no notice of the timeout: %v", err)
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
			t.Fatalf("setting after the timeout: %s", got)
		}
		return h, th, set
	}
	// next sends a message, ends the fenced process, and checks that the
	// message reached only a new process launched in auto.
	next := func(t *testing.T, h *harness, th agent.Thread) {
		t.Helper()
		before := h.r.writesTo(th.ID, "run1.1")
		ack := h.send(th.ID, "two")
		h.r.exit(th.ID, "killed", 137)
		h.waitIdle(th.ID, 2)
		turn := msgOfItem(th.ID, ack.ItemID)
		if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
			t.Fatalf("written to the fenced process: %v", got[len(before):])
		}
		if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != turn {
			t.Fatalf("writes to the new process: %v", w)
		}
		h.r.mu.Lock()
		argv := strings.Join(h.r.specs[len(h.r.specs)-1].Argv, " ")
		h.r.mu.Unlock()
		if !strings.Contains(argv, "--permission-mode auto") || strings.Contains(argv, "--allow-dangerously-skip-permissions") {
			t.Fatalf("relaunch: %s", argv)
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
			t.Fatalf("setting %s", got)
		}
	}

	t.Run("in the same hub", func(t *testing.T) {
		h, th, set := setup(t)
		answerMode(h, th.ID, set, "success", "bypassPermissions")
		waitFor(t, "the late answer applied", func() bool {
			_, err := h.st.GetItem(bg, noticeID(th.ID, "mode-late", set))
			return err == nil
		})
		if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
			t.Fatalf("the late answer moved the setting to %s", got)
		}
		next(t, h, th)
	})

	t.Run("across a hub restart", func(t *testing.T) {
		h, th, set := setup(t)
		h.m.Close()
		answerMode(h, th.ID, set, "success", "bypassPermissions")
		h.m = h.newManager()
		snapshotOf(t, h, th.ID) // starts the thread's actor
		// The new hub learns from the log that the raise may have reached the
		// agent, fences the process again and stops it again.
		waitFor(t, "the process fenced again", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1", "run1.1"}) })
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "mode-late", set)); err != nil {
			t.Fatalf("the late answer was not applied: %v", err)
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
			t.Fatalf("the late answer moved the setting to %s", got)
		}
		next(t, h, th)
	})
}

// ---- S. the setting and the observed mode are kept apart ----

// A change made for a run (lowering a full-access process for a message from
// a worker machine) that the agent does not confirm leaves the setting as it
// was, sends that process nothing more, stops it by name, and starts the run
// in a new process launched in the run's mode.
func TestUnconfirmedLoweringForARunStartsAFreshProcess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(h *harness, threadID, id string)
	}{
		{"answered with another mode", func(h *harness, threadID, id string) {
			answerMode(h, threadID, id, "success", "bypassPermissions")
		}},
		{"refused", func(h *harness, threadID, id string) { answerMode(h, threadID, id, "error", "") }},
		{"no answer in time", func(h *harness, _, _ string) { h.timers.fire(30 * time.Second) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			hold := holdingAgent(true, false)
			// The agent confirms a person's changes at once; a change made for
			// a run is answered by the test.
			script := scriptFunc(func(line json.RawMessage) []json.RawMessage {
				var m struct {
					RequestID string `json:"request_id"`
				}
				_ = json.Unmarshal(line, &m)
				if p, _, ok := parseModeRow(m.RequestID); ok && p != modeBySet {
					return nil
				}
				return hold(line)
			})
			th := h.create(script)
			a1 := h.send(th.ID, "first")
			waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
			a2 := h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from the desk"})
			full := agent.ModeFull
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &full})
			waitFor(t, "the thread in full access", func() bool { return h.thread(th.ID).PermMode == agent.ModeFull })

			endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
			var lowered []string
			waitFor(t, "the lowering for the desk's run written", func() bool {
				lowered, _ = modeWrites(h, th.ID, "run1.1", modeForRun)
				return len(lowered) == 1 && h.timers.armed(30*time.Second) == 1
			})
			tc.answer(h, th.ID, lowered[0])

			waitFor(t, "the desk's run running in a new process", func() bool { return h.runs(th.ID)[1].Status == agent.RunRunning })
			turn := msgOfItem(th.ID, a2.ItemID)
			if got := h.thread(th.ID).PermMode; got != agent.ModeFull {
				t.Fatalf("setting %s", got)
			}
			if s := h.r.stopsOf(); !slices.Equal(s, []string{"run1.1"}) {
				t.Fatalf("stops %v", s)
			}
			if slices.Contains(h.r.writesTo(th.ID, "run1.1"), turn) {
				t.Fatal("the desk's turn reached the process that may run in full")
			}
			if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != turn {
				t.Fatalf("writes to the new process: %v", w)
			}
			h.r.mu.Lock()
			specs := slices.Clone(h.r.specs)
			h.r.mu.Unlock()
			if argv := strings.Join(specs[len(specs)-1].Argv, " "); len(specs) != 2 ||
				!strings.Contains(argv, "--permission-mode auto") || strings.Contains(argv, "--allow-dangerously-skip-permissions") {
				t.Fatalf("launches %d, last: %s", len(specs), argv)
			}
			if r := h.runs(th.ID)[1]; r.Failure != nil {
				t.Fatalf("the desk's run failed: %+v", r.Failure)
			}
		})
	}
}

// A person's lowering answered with a mode above the setting: the setting
// stays, the work behind the change fails unsent, and the process, which may
// run above the setting, is stopped; the next message runs in a new process
// launched in the setting.
func TestLoweringAnsweredWithAHigherMode(t *testing.T) {
	h := newHarness(t)
	th := h.create(holdingAgent(false, true))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	sup := agent.ModeSupervised
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &sup})
	set := lastRowOfKind(h, th.ID, kindSet).ID
	waitFor(t, "the change written", func() bool { return h.outboxByID(th.ID)[set].State == store.OutboxSent })
	two := h.send(th.ID, "two")
	answerMode(h, th.ID, set, "success", "bypassPermissions")
	waitFor(t, "the work failed and the process stopped", func() bool {
		return h.runs(th.ID)[1].Status == agent.RunFailed && slices.Equal(h.r.stopsOf(), []string{"run1.1"})
	})
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
	three := h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, two.ItemID)) {
		t.Fatal("the message behind the change reached the runner")
	}
	if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != msgOfItem(th.ID, three.ItemID) {
		t.Fatalf("writes to the new process: %v", w)
	}
	h.r.mu.Lock()
	argv := strings.Join(h.r.specs[len(h.r.specs)-1].Argv, " ")
	h.r.mu.Unlock()
	if !strings.Contains(argv, "--permission-mode auto") {
		t.Fatalf("relaunch: %s", argv)
	}
}

// The agent reports a mode of its own accord, with no change asked for. A
// lower one is only observed; a higher one never becomes the setting either,
// and the process is fenced and stopped; the next message runs in a new
// process launched in the setting.
func TestAgentsOwnModeReportIsNeverTheSetting(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	status := func(native string) json.RawMessage {
		return jsonLine(map[string]any{"type": "system", "subtype": "status", "permissionMode": native})
	}
	h.r.emit(th.ID, status("default"))
	h.r.emit(th.ID, status("bypassPermissions"))
	waitFor(t, "the process fenced and stopped", func() bool { return len(h.r.stopsOf()) > 0 })
	if s := h.r.stopsOf(); !slices.Equal(s, []string{"run1.1"}) {
		t.Fatalf("stops %v", s)
	}
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "over", "run1.1")); err != nil {
		t.Fatalf("no notice: %v", err)
	}
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
	ack := h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	turn := msgOfItem(th.ID, ack.ItemID)
	if slices.Contains(h.r.writesTo(th.ID, "run1.1"), turn) {
		t.Fatal("the turn reached the fenced process")
	}
	if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != turn {
		t.Fatalf("writes to the new process: %v", w)
	}
	h.r.mu.Lock()
	argv := strings.Join(h.r.specs[len(h.r.specs)-1].Argv, " ")
	h.r.mu.Unlock()
	if !strings.Contains(argv, "--permission-mode auto") || strings.Contains(argv, "--allow-dangerously-skip-permissions") {
		t.Fatalf("relaunch: %s", argv)
	}
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
}

// ---- T. a Fatal fences before its commit ----

// heldCommit holds, or fails, the first batch that records a retirement.
type heldCommit struct {
	store.Store
	fail    bool
	used    atomic.Bool
	entered chan struct{} // closed when that batch reaches the store
	release chan struct{} // closed by the test to let it commit
}

func newHeldCommit(st store.Store, fail bool) *heldCommit {
	return &heldCommit{Store: st, fail: fail, entered: make(chan struct{}), release: make(chan struct{})}
}

func (s *heldCommit) CommitBatch(ctx context.Context, threadID string, b store.Batch) ([]agent.Event, error) {
	if slices.ContainsFunc(b.Items, func(it agent.Item) bool { return strings.Contains(it.ID, "/notice:fatal:") }) &&
		s.used.CompareAndSwap(false, true) {
		close(s.entered)
		if s.fail {
			return nil, errors.New("disk full")
		}
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return s.Store.CommitBatch(ctx, threadID, b)
}

// fatalBehindAPausedAnswer brings a thread to: a request answered, the answer
// paused with the sender before its reservation, the retirement's commit
// held or failed by hc, and the agent's violation logged.
func fatalBehindAPausedAnswer(t *testing.T, h *harness, hc *heldCommit) (th agent.Thread, hh *heldHandoff, resp string) {
	t.Helper()
	h.st = hc
	h.m.Close()
	h.m = h.newManager()
	var mu sync.Mutex
	target := ""
	hh = holdHandoff(t, h, func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return id != "" && id == target
	}, false)
	th = h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp = "resp:" + req.ID
	mu.Lock()
	target = resp
	mu.Unlock()
	h.mustDo(alice, respond(req, agent.DecideAllow))
	waitClosed(t, "the answer with the sender, before its reservation", hh.reached)
	h.r.emit(th.ID, violation)
	waitClosed(t, "the retirement's commit", hc.entered)
	return th, hh, resp
}

// The sender is released while the retirement's commit is held open and the
// stop is held: the answer still queued in the manager is never written, and
// once the commit completes its row is undeliverable.
func TestFatalFencesBeforeItsCommit(t *testing.T) {
	h := newHarness(t)
	stopGate := make(chan struct{})
	h.r.mu.Lock()
	h.r.stopGate = stopGate
	h.r.mu.Unlock()
	hc := newHeldCommit(h.mem, false)
	th, hh, resp := fatalBehindAPausedAnswer(t, h, hc)

	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed the answer to the transport while the retirement was being committed")
	}
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxPending {
		t.Fatalf("setup: the retirement committed before the sender was released: %+v", r)
	}
	if s := h.r.stopsOf(); len(s) != 0 {
		t.Fatalf("setup: a stop was sent before the commit: %v", s)
	}
	close(hc.release)
	waitFor(t, "the answer undeliverable", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable && strings.HasPrefix(r.Reason, reasonRetired(""))
	})
	waitFor(t, "the stop sent and held", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	close(stopGate)
	waitFor(t, "the first run failed", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if n := writeCalls(h, resp); n != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("%d Write calls for the answer", n)
	}
}

// The retirement's commit fails: the actor stops with the process fenced and
// writes nothing more to it; a fresh actor replays the violation from the log
// and settles the rows as the failed commit would have.
func TestFatalCommitFailureKeepsTheProcessFenced(t *testing.T) {
	h := newHarness(t)
	hc := newHeldCommit(h.mem, true)
	th, hh, resp := fatalBehindAPausedAnswer(t, h, hc)
	before := h.r.writesTo(th.ID, "run1.1")

	close(hh.release)
	waitFor(t, "the failure recorded and the actor ended", func() bool {
		h.m.mu.Lock()
		n := len(h.m.actors)
		h.m.mu.Unlock()
		return n == 0 && h.thread(th.ID).Status == agent.ThreadFailed
	})
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxPending {
		t.Fatalf("answer row after the failed commit: %+v", r)
	}
	if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
		t.Fatalf("written to the process after its violation: %v", got[len(before):])
	}

	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the rows settled from the log and the process stopped", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable && strings.HasPrefix(r.Reason, reasonRetired("")) &&
			slices.Equal(h.r.stopsOf(), []string{"run1.1"}) && h.runs(th.ID)[0].Status == agent.RunFailed
	})
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "fatal", "run1.1")); err != nil {
		t.Fatalf("no notice: %v", err)
	}
	ack := h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if n := writeCalls(h, resp); n != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("%d Write calls for the answer", n)
	}
	if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
		t.Fatalf("written to the retired process: %v", got[len(before):])
	}
	if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the new process: %v", w)
	}
}

// ---- U. a stopped runner's log is read before anything is launched ----

func TestStoppedRunnerTailIsReplayedBeforeAnyLaunch(t *testing.T) {
	logged := func(h *harness, threadID, id string) int {
		n := 0
		for _, l := range h.r.logOf(threadID) {
			if l.ID == id {
				n++
			}
		}
		return n
	}

	t.Run("the tail shows the turn delivered and completed", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(echoAgent())
		h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		turn := holdNextTurn(t, h, th.ID, "two")
		// While the hub was down the runner delivered the turn, the agent
		// finished it, and the process stopped.
		h.r.deliver(th.ID, turn, h.outboxByID(th.ID)[turn].Line)
		h.r.exit(th.ID, "idle", 0)
		specs, ensured, _ := h.r.counts()

		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
		h.waitIdle(th.ID, 2)
		if s, e, _ := h.r.counts(); s != specs || e != ensured {
			t.Fatalf("%d launches and %d binary checks for work the log shows done", s-specs, e-ensured)
		}
		if n := logged(h, th.ID, turn); n != 1 {
			t.Fatalf("the turn is logged %d times", n)
		}
		if r := h.outboxByID(th.ID)[turn]; r.State != store.OutboxSent {
			t.Fatalf("turn row %+v", r)
		}
		if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
			t.Fatalf("run %+v", r)
		}
	})

	t.Run("the tail shows the turn never written", func(t *testing.T) {
		h := newHarness(t)
		th := h.create(echoAgent())
		h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		turn := holdNextTurn(t, h, th.ID, "two")
		h.r.exit(th.ID, "idle", 0)
		specs, _, _ := h.r.counts()

		h.m = h.newManager()
		if err := h.m.Resume(bg); err != nil {
			t.Fatal(err)
		}
		h.waitIdle(th.ID, 2)
		if s, _, _ := h.r.counts(); s != specs+1 {
			t.Fatalf("%d launches, want 1", s-specs)
		}
		if n := logged(h, th.ID, turn); n != 1 {
			t.Fatalf("the turn is logged %d times", n)
		}
		if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != turn {
			t.Fatalf("writes to the new process: %v", w)
		}
		if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
			t.Fatalf("run %+v", r)
		}
	})
}

// ---- V. the fence or the cancel goes up before the outbox is read ----

// stalledOutbox holds the first PendingOutbox call after arm until the test
// releases it; with fail, that call then fails. Every other call goes
// straight to the store.
type stalledOutbox struct {
	store.Store
	fail    bool
	armed   atomic.Bool
	entered chan struct{} // closed when the held call reaches the store
	release chan struct{} // closed by the test to let it go on
}

func newStalledOutbox(st store.Store, fail bool) *stalledOutbox {
	return &stalledOutbox{Store: st, fail: fail, entered: make(chan struct{}), release: make(chan struct{})}
}

// arm makes the next PendingOutbox call the held one.
func (s *stalledOutbox) arm() { s.armed.Store(true) }

func (s *stalledOutbox) PendingOutbox(ctx context.Context, threadID string) ([]store.OutboxEntry, error) {
	if s.armed.CompareAndSwap(true, false) {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if s.fail {
			return nil, errors.New("outbox read failed")
		}
	}
	return s.Store.PendingOutbox(ctx, threadID)
}

// useStore puts st under a fresh manager of h; call it before holdHandoff and
// before the thread is first used.
func useStore(h *harness, st store.Store) {
	h.st = st
	h.m.Close()
	h.m = h.newManager()
}

// fatalWithAStalledRead brings a thread to: a request answered, the answer
// paused with the sender (before its reservation, or with afterReserve just
// after it), the agent's violation logged, and the first outbox read after
// it held by so.
func fatalWithAStalledRead(t *testing.T, h *harness, so *stalledOutbox, afterReserve bool) (th agent.Thread, hh *heldHandoff, resp string) {
	t.Helper()
	useStore(h, so)
	var mu sync.Mutex
	target := ""
	hh = holdHandoff(t, h, func(id string) bool {
		mu.Lock()
		defer mu.Unlock()
		return id != "" && id == target
	}, afterReserve)
	th = h.create(askOnce())
	h.send(th.ID, "work")
	req := h.pendingRequest(th.ID)
	resp = "resp:" + req.ID
	mu.Lock()
	target = resp
	mu.Unlock()
	h.mustDo(alice, respond(req, agent.DecideAllow))
	if afterReserve && !hh.outcome(t) {
		t.Fatal("setup: the reservation was refused")
	}
	waitClosed(t, "the answer with the sender", hh.reached)
	// The actor queued the answer at the end of its last step and is idle:
	// the next outbox read is the one the violation causes.
	so.arm()
	h.r.emit(th.ID, violation)
	waitClosed(t, "the first outbox read after the violation", so.entered)
	return th, hh, resp
}

func holdStopsAtGate(h *harness) chan struct{} {
	gate := make(chan struct{})
	h.r.mu.Lock()
	h.r.stopGate = gate
	h.r.mu.Unlock()
	return gate
}

func actorEnded(h *harness) bool {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return len(h.m.actors) == 0
}

// The sender is released while the outbox read that follows the violation is
// held: the answer, not reserved when the violation was seen, is never
// written, and once the read completes its row is undeliverable.
func TestFatalFencesBeforeTheOutboxRead(t *testing.T) {
	h := newHarness(t)
	stopGate := holdStopsAtGate(h)
	so := newStalledOutbox(h.mem, false)
	th, hh, resp := fatalWithAStalledRead(t, h, so, false)

	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed the answer to the transport while the outbox was read after the violation")
	}
	if n := writeCalls(h, resp); n != 0 {
		t.Fatalf("%d Write calls for the answer while the read was held", n)
	}
	close(so.release)
	waitFor(t, "the answer undeliverable", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable && strings.HasPrefix(r.Reason, reasonRetired(""))
	})
	waitFor(t, "the stop sent and held", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	close(stopGate)
	waitFor(t, "the first run failed", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if n := writeCalls(h, resp); n != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("%d Write calls for the answer", n)
	}
}

// The answer was reserved before the violation: the fence captures that
// reservation, so the held read does not change its fate. It is written once,
// recorded unknown, and sent when its acknowledgement arrives.
func TestFatalKeepsTheRowReservedBeforeItUnknown(t *testing.T) {
	h := newHarness(t)
	stopGate := holdStopsAtGate(h)
	so := newStalledOutbox(h.mem, false)
	th, hh, resp := fatalWithAStalledRead(t, h, so, true)

	close(so.release)
	waitFor(t, "the answer unknown", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUnknown && r.Reason == reasonUnconfirmed
	})
	if n := writeCalls(h, resp); n != 0 {
		t.Fatalf("setup: %d Write calls before the sender was released", n)
	}
	waitFor(t, "the stop sent and held", func() bool { return slices.Equal(h.r.stopsOf(), []string{"run1.1"}) })
	close(hh.release)
	waitFor(t, "the acknowledgement recorded", func() bool { return h.outboxByID(th.ID)[resp].State == store.OutboxSent })
	if r := h.outboxByID(th.ID)[resp]; writeCalls(h, resp) != 1 || r.SentSeq != loggedAt(h, th.ID, resp) {
		t.Fatalf("answer row %+v, %d Write calls, logged at %d", r, writeCalls(h, resp), loggedAt(h, th.ID, resp))
	}
	close(stopGate)
	waitFor(t, "the first run failed", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if n := writeCalls(h, resp); n != 1 {
		t.Fatalf("%d Write calls for the answer", n)
	}
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxSent {
		t.Fatalf("answer row %+v", r)
	}
}

// The deadline of a permission change fires while its row is queued with the
// sender, and the outbox read that follows is held: the cancel went up
// first, so the sender, released meanwhile, writes nothing for the row, which
// ends undeliverable once the read completes.
func TestModeDeadlineCancelsBeforeTheOutboxRead(t *testing.T) {
	h := newHarness(t)
	so := newStalledOutbox(h.mem, false)
	useStore(h, so)
	hh := holdHandoff(t, h, isModeRow, false)
	th, set, two := lowerWithWorkBehind(t, h, hh)

	so.arm()
	h.timers.fire(30 * time.Second)
	waitClosed(t, "the first outbox read after the deadline", so.entered)
	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed over a change while the outbox was read after its deadline")
	}
	if n := writeCalls(h, set); n != 0 {
		t.Fatalf("%d Write calls for the change while the read was held", n)
	}
	close(so.release)
	waitFor(t, "the change withdrawn", func() bool {
		r := h.outboxByID(th.ID)[set]
		return r.State == store.OutboxUndeliverable && r.Reason == reasonModeUnconfirmed
	})
	waitFor(t, "the work behind it failed", func() bool { return h.runs(th.ID)[1].Status == agent.RunFailed })
	h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if n := writeCalls(h, set); n != 0 || loggedAt(h, th.ID, set) != 0 {
		t.Fatalf("%d Write calls for the withdrawn change", n)
	}
	if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, two.ItemID)) {
		t.Fatal("the message behind the change reached the runner")
	}
}

// The outbox read that follows a violation fails: the process stays fenced
// (the sender, released while the read was held, writes nothing), the failure
// is recorded on the thread and the actor ends; a fresh actor replays the
// violation and settles the answer undeliverable.
func TestFatalOutboxReadErrorKeepsTheProcessFenced(t *testing.T) {
	h := newHarness(t)
	so := newStalledOutbox(h.mem, true)
	th, hh, resp := fatalWithAStalledRead(t, h, so, false)
	before := h.r.writesTo(th.ID, "run1.1")

	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed the answer to the transport after the violation")
	}
	close(so.release)
	waitFor(t, "the failure recorded and the actor ended", func() bool {
		return actorEnded(h) && h.thread(th.ID).Status == agent.ThreadFailed
	})
	if r := h.outboxByID(th.ID)[resp]; r.State != store.OutboxPending {
		t.Fatalf("answer row after the failed read: %+v", r)
	}
	if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
		t.Fatalf("written to the process after its violation: %v", got[len(before):])
	}

	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the answer settled from the log and the process stopped", func() bool {
		r := h.outboxByID(th.ID)[resp]
		return r.State == store.OutboxUndeliverable && strings.HasPrefix(r.Reason, reasonRetired("")) &&
			slices.Equal(h.r.stopsOf(), []string{"run1.1"}) && h.runs(th.ID)[0].Status == agent.RunFailed
	})
	ack := h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if n := writeCalls(h, resp); n != 0 || loggedAt(h, th.ID, resp) != 0 {
		t.Fatalf("%d Write calls for the answer", n)
	}
	if got := h.r.writesTo(th.ID, "run1.1"); !slices.Equal(got, before) {
		t.Fatalf("written to the retired process: %v", got[len(before):])
	}
	if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != msgOfItem(th.ID, ack.ItemID) {
		t.Fatalf("writes to the new process: %v", w)
	}
}

// The outbox read that follows a deadline fails: the change stays withdrawn
// (the sender, released while the read was held, writes nothing), the
// failure is recorded on the thread with the notice that marks the change
// given up on, and the actor ends; a fresh actor gives the change up again
// before dispatching anything, so it is undeliverable and the work behind it
// fails unsent.
func TestModeDeadlineOutboxReadErrorKeepsTheRowCancelled(t *testing.T) {
	h := newHarness(t)
	so := newStalledOutbox(h.mem, true)
	useStore(h, so)
	hh := holdHandoff(t, h, isModeRow, false)
	th, set, two := lowerWithWorkBehind(t, h, hh)

	so.arm()
	h.timers.fire(30 * time.Second)
	waitClosed(t, "the first outbox read after the deadline", so.entered)
	close(hh.release)
	if hh.outcome(t) {
		t.Fatal("the sender handed over a change given up on at its deadline")
	}
	close(so.release)
	waitFor(t, "the failure recorded and the actor ended", func() bool {
		return actorEnded(h) && h.thread(th.ID).Status == agent.ThreadFailed
	})
	if r := h.outboxByID(th.ID)[set]; r.State != store.OutboxPending {
		t.Fatalf("change row after the failed read: %+v", r)
	}
	if _, err := h.st.GetItem(bg, noticeID(th.ID, "mode", set)); err != nil {
		t.Fatalf("the give-up was not recorded with the failure: %v", err)
	}

	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the change undeliverable and the work behind it failed", func() bool {
		r := h.outboxByID(th.ID)[set]
		return r.State == store.OutboxUndeliverable && r.Reason == reasonModeUnconfirmed &&
			h.runs(th.ID)[1].Status == agent.RunFailed
	})
	h.send(th.ID, "three")
	h.waitIdle(th.ID, 3)
	if n := writeCalls(h, set); n != 0 || loggedAt(h, th.ID, set) != 0 {
		t.Fatalf("%d Write calls for the withdrawn change", n)
	}
	if slices.Contains(h.r.writeIDs(th.ID), msgOfItem(th.ID, two.ItemID)) {
		t.Fatal("the message behind the change reached the runner")
	}
	if got := h.thread(th.ID).PermMode; got != agent.ModeAuto {
		t.Fatalf("setting %s", got)
	}
}
