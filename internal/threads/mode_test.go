package threads

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// ---- L. who may run a thread's permission mode (12 T1) ----

// holdingAgent is echoAgent with two things a test may take over: answering
// set_permission_mode (answerModes false: the request goes unanswered, and
// the test answers with answerMode), and ending turns (finishTurns false: a
// turn stays open until the test ends it with endTurn).
func holdingAgent(answerModes, finishTurns bool) scriptFunc {
	echo := echoAgent()
	return func(line json.RawMessage) []json.RawMessage {
		switch hubKind(line) {
		case "control_request/set_permission_mode":
			if !answerModes {
				return nil
			}
		case "user/":
			if !finishTurns {
				var m struct {
					UUID string `json:"uuid"`
				}
				_ = json.Unmarshal(line, &m)
				return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
			}
		}
		return echo(line)
	}
}

// answerMode logs the agent's answer to the control request id: subtype
// "success" or "error", and the native mode it reports ("" for none). It
// returns the sequence of the answer in the log.
func answerMode(h *harness, threadID, id, subtype, native string) int64 {
	resp := map[string]any{"subtype": subtype, "request_id": id}
	if subtype == "success" {
		body := map[string]any{}
		if native != "" {
			body["mode"] = native
		}
		resp["response"] = body
	} else {
		resp["error"] = "not allowed here"
	}
	line := jsonLine(map[string]any{"type": "control_response", "response": resp})
	h.r.emit(threadID, line)
	// The manager may append more lines at once, so the answer is found by
	// its content, not by the length of the log.
	for _, l := range h.r.logOf(threadID) {
		if l.Src == runner.SrcAgent && bytes.Equal(l.Line, line) {
			return l.Seq
		}
	}
	h.t.Fatal("the answer is not in the log")
	return 0
}

// endTurn logs the result of the turn opened by the message msgID.
func endTurn(h *harness, threadID, msgID string) {
	h.r.emit(threadID, jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": msgID}))
}

// loggedAt is the sequence of the hub line with write id id, 0 if none.
func loggedAt(h *harness, threadID, id string) int64 {
	for _, l := range h.r.logOf(threadID) {
		if l.Src == runner.SrcHub && l.ID == id {
			return l.Seq
		}
	}
	return 0
}

// modeWrites finds the writes to proc of permission changes with this
// purpose, and their positions among all writes to it.
func modeWrites(h *harness, threadID, proc, purpose string) (ids []string, at []int) {
	for i, id := range h.r.writesTo(threadID, proc) {
		if p, _, ok := parseModeRow(id); ok && p == purpose {
			ids, at = append(ids, id), append(at, i)
		}
	}
	return ids, at
}

// dumpLog renders the runner log for a failure message.
func dumpLog(h *harness, threadID string) string {
	var b strings.Builder
	for _, l := range h.r.logOf(threadID) {
		fmt.Fprintf(&b, "%d %s id=%s proc=%s %s\n", l.Seq, l.Src, l.ID, l.Proc, l.Line)
	}
	return b.String()
}

func lastRowOfKind(h *harness, threadID, kind string) store.OutboxEntry {
	var row store.OutboxEntry
	for _, r := range h.outbox(threadID) {
		if r.Kind == kind {
			row = r
		}
	}
	return row
}

func TestSendToAFullAccessThreadNeedsAnApprovingDevice(t *testing.T) {
	h := newHarness(t)
	th, err := h.m.CreateThread(bg, alice, ThreadSpec{Machine: "m1", SSHUser: "dev", Cwd: "/home/dev/p", Agent: agent.KindClaude, PermMode: agent.ModeFull})
	if err != nil {
		t.Fatal(err)
	}
	h.r.setScript(th.ID, holdingAgent(true, false))
	expired := alice
	expired.SessionExpiresAt = testNow - 1
	agentCaller := alice
	agentCaller.AgentOf = "t-elsewhere"
	refused := []struct {
		name string
		c    agent.Caller
	}{{"worker machine", aliceWorker}, {"expired session", expired}}
	_ = agentCaller // another agent may message a full-access thread (Full everywhere; TestAgentMessageIsSignedCappedAndNoted)

	// written counts everything a send could write.
	type written struct{ runs, items, rows, events, specs int }
	count := func() written {
		h.r.mu.Lock()
		specs := len(h.r.specs)
		h.r.mu.Unlock()
		return written{len(h.runs(th.ID)), len(h.items(th.ID)), len(h.outbox(th.ID)), len(h.events(th.ID)), specs}
	}
	before := count()
	for _, rc := range refused {
		for _, mode := range []string{"", agent.SendQueue, agent.SendSteer} {
			ack := h.do(rc.c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "rm -rf /", Mode: mode})
			if ack.OK || ack.Code != CodeForbidden || !strings.Contains(ack.Error, "enrolled device") || !strings.Contains(ack.Error, "lower the thread") {
				t.Fatalf("%s, mode %q: %+v", rc.name, mode, ack)
			}
		}
	}
	if got := count(); got != before {
		t.Fatalf("a refused send wrote something: before %+v, after %+v", before, got)
	}

	// The owner on her enrolled phone runs it with full access.
	ack := h.send(th.ID, "deploy")
	waitFor(t, "the run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
	if r := h.runs(th.ID)[0]; r.ID != ack.RunID || r.SenderMode != agent.ModeFull {
		t.Fatalf("run %+v", r)
	}
	h.r.mu.Lock()
	argv := strings.Join(h.r.specs[0].Argv, " ")
	h.r.mu.Unlock()
	if !strings.Contains(argv, "--permission-mode bypassPermissions") || !strings.Contains(argv, "--allow-dangerously-skip-permissions") {
		t.Fatalf("launch for an entitled run: %s", argv)
	}

	// A steer into that run is the use of a full-access thread too.
	before = count()
	for _, rc := range refused {
		ack := h.do(rc.c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "and this", Mode: agent.SendSteer})
		if ack.OK || ack.Code != CodeForbidden {
			t.Fatalf("steer from %s: %+v", rc.name, ack)
		}
	}
	if got := count(); got != before {
		t.Fatalf("a refused steer wrote something: before %+v, after %+v", before, got)
	}
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "and this", Mode: agent.SendSteer})
}

// A run queued by a sender who may not run full access, while the thread was
// in auto, does not ride a raise to full made before it is dispatched.
func TestQueuedRunDoesNotRideARaiseToFull(t *testing.T) {
	// raised brings a thread to: alice's run open, a run from her desk machine
	// queued behind it, and the thread raised to full by alice and confirmed.
	raised := func(t *testing.T, h *harness) (th agent.Thread, a1, a2 agent.Ack) {
		t.Helper()
		th = h.create(holdingAgent(true, false))
		a1 = h.send(th.ID, "first")
		waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
		a2 = h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from the desk"})
		if r := h.runs(th.ID)[1]; r.ID != a2.RunID || r.Status != agent.RunQueued || r.SenderMode != agent.ModeAuto {
			t.Fatalf("queued run %+v", r)
		}
		full := agent.ModeFull
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &full})
		waitFor(t, "the thread in full access", func() bool { return h.thread(th.ID).PermMode == agent.ModeFull })
		return th, a1, a2
	}

	t.Run("the running process is lowered first", func(t *testing.T) {
		h := newHarness(t)
		th, a1, a2 := raised(t, h)
		endTurn(h, th.ID, msgOfItem(th.ID, a1.ItemID))
		waitFor(t, "the queued run running", func() bool { return h.runs(th.ID)[1].Status == agent.RunRunning })
		turn := msgOfItem(th.ID, a2.ItemID)
		writes := h.r.writesTo(th.ID, "run1.1")
		lowered, at := modeWrites(h, th.ID, "run1.1", modeForRun)
		ti := slices.Index(writes, turn)
		if len(lowered) != 1 || ti < 0 || at[0] > ti {
			t.Fatalf("writes %v: want the lowering before the turn %s", writes, turn)
		}
		if _, target, _ := parseModeRow(lowered[0]); target != agent.ModeAuto {
			t.Fatalf("lowered to %s", target)
		}
		if line := h.r.logOf(th.ID)[loggedAt(h, th.ID, lowered[0])-1].Line; !strings.Contains(string(line), `"mode":"auto"`) {
			t.Fatalf("the line asks for %s", line)
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeFull {
			t.Fatalf("the per-run mode leaked into the thread: %s", got)
		}
		h.r.mu.Lock()
		specs := slices.Clone(h.r.specs)
		h.r.mu.Unlock()
		if len(specs) != 1 || strings.Contains(strings.Join(specs[0].Argv, " "), "--allow-dangerously-skip-permissions") {
			t.Fatalf("launches: %+v", specs)
		}

		// The next run from the phone gets the thread's mode back first.
		endTurn(h, th.ID, turn)
		a3 := h.send(th.ID, "third")
		waitFor(t, "the third run running", func() bool { return h.runs(th.ID)[2].Status == agent.RunRunning })
		writes = h.r.writesTo(th.ID, "run1.1")
		restored, at := modeWrites(h, th.ID, "run1.1", modeRestore)
		if ti := slices.Index(writes, msgOfItem(th.ID, a3.ItemID)); len(restored) != 1 || ti < 0 || at[0] > ti {
			t.Fatalf("writes %v: want the restore before the third turn", writes)
		}
		if _, target, _ := parseModeRow(restored[0]); target != agent.ModeFull {
			t.Fatalf("restored to %s", target)
		}
	})

	t.Run("a new process is launched in the run's mode", func(t *testing.T) {
		h := newHarness(t)
		th, _, a2 := raised(t, h)
		h.r.exit(th.ID, "killed", 137)
		waitFor(t, "the queued run running in a new process", func() bool { return h.runs(th.ID)[1].Status == agent.RunRunning })
		h.r.mu.Lock()
		specs := slices.Clone(h.r.specs)
		h.r.mu.Unlock()
		if len(specs) != 2 {
			t.Fatalf("%d launches", len(specs))
		}
		argv := strings.Join(specs[1].Argv, " ")
		if !strings.Contains(argv, "--permission-mode auto") || strings.Contains(argv, "--allow-dangerously-skip-permissions") {
			t.Fatalf("launch for the desk's run: %s", argv)
		}
		if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 2 || w[1] != msgOfItem(th.ID, a2.ItemID) {
			t.Fatalf("writes to the new process: %v", w)
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeFull {
			t.Fatalf("the launch mode leaked into the thread: %s", got)
		}
	})
}

// ---- M. a lowering fences the work behind it ----

// TestLoweringHoldsTheWorkBehindIt lowers a live thread from auto to
// supervised, with a message started and another queued while the agent has
// not answered, and then lets the agent answer in each way that matters.
func TestLoweringHoldsTheWorkBehindIt(t *testing.T) {
	type fixture struct {
		h          *harness
		th         agent.Thread
		set        string // the outbox row of the change
		two, three agent.Ack
	}
	setup := func(t *testing.T) fixture {
		t.Helper()
		h := newHarness(t)
		th := h.create(holdingAgent(false, true))
		h.send(th.ID, "one")
		h.waitIdle(th.ID, 1)
		sup := agent.ModeSupervised
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &sup})
		set := lastRowOfKind(h, th.ID, kindSet).ID
		waitFor(t, "the change written to the agent", func() bool { return h.outboxByID(th.ID)[set].State == store.OutboxSent })
		two := h.send(th.ID, "two")
		three := h.send(th.ID, "three")
		if rs := h.runs(th.ID); rs[1].Status != agent.RunStarting || rs[2].Status != agent.RunQueued {
			t.Fatalf("setup: runs %+v", rs)
		}
		return fixture{h, th, set, two, three}
	}
	// failed checks that the waiting work failed without being sent, and that
	// the thread still works.
	failed := func(t *testing.T, f fixture, mode string) {
		t.Helper()
		h, th := f.h, f.th
		waitFor(t, "the waiting runs failed", func() bool {
			rs := h.runs(th.ID)
			return rs[1].Status == agent.RunFailed && rs[2].Status == agent.RunFailed
		})
		for _, r := range h.runs(th.ID)[1:] {
			if r.Failure == nil || r.Failure.Class != agent.FailUnknown || r.Failure.Message != msgModeUnconfirmed {
				t.Errorf("run %s: %+v", r.ID, r.Failure)
			}
		}
		turn := msgOfItem(th.ID, f.two.ItemID)
		if row := h.outboxByID(th.ID)[turn]; row.State != store.OutboxUndeliverable || row.Reason != reasonModeUnconfirmed {
			t.Errorf("turn row %+v", row)
		}
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "mode", f.set)); err != nil {
			t.Errorf("no notice of how to retry: %v", err)
		}
		if got := h.thread(th.ID); got.PermMode != mode || got.Status != agent.ThreadFailed {
			t.Errorf("thread: mode %s, status %s", got.PermMode, got.Status)
		}
		// Sending again works, and proves nothing of the failed work was
		// still on its way: the sender writes in order.
		h.send(th.ID, "four")
		h.waitIdle(th.ID, 4)
		for _, a := range []agent.Ack{f.two, f.three} {
			if id := msgOfItem(th.ID, a.ItemID); slices.Contains(h.r.writeIDs(th.ID), id) {
				t.Errorf("%s reached the runner", id)
			}
		}
	}

	t.Run("delayed success", func(t *testing.T) {
		f := setup(t)
		h, th := f.h, f.th
		answered := answerMode(h, th.ID, f.set, "success", "default")
		h.waitIdle(th.ID, 3)
		if seq := loggedAt(h, th.ID, msgOfItem(th.ID, f.two.ItemID)); seq <= answered {
			t.Fatalf("the turn was logged at %d, before the confirmation at %d; log:\n%s", seq, answered, dumpLog(h, th.ID))
		}
		if got := h.thread(th.ID).PermMode; got != agent.ModeSupervised {
			t.Fatalf("stored mode %s", got)
		}
	})
	t.Run("refused", func(t *testing.T) {
		f := setup(t)
		answerMode(f.h, f.th.ID, f.set, "error", "")
		failed(t, f, agent.ModeAuto)
	})
	t.Run("success without a mode", func(t *testing.T) {
		f := setup(t)
		answerMode(f.h, f.th.ID, f.set, "success", "")
		failed(t, f, agent.ModeAuto)
	})
	t.Run("success with another mode", func(t *testing.T) {
		f := setup(t)
		answerMode(f.h, f.th.ID, f.set, "success", "acceptEdits")
		// What the agent reports is what its process runs at, never the
		// owner's setting: the lowering was not confirmed, so the setting stays.
		failed(t, f, agent.ModeAuto)
	})
	t.Run("no answer before the deadline", func(t *testing.T) {
		f := setup(t)
		waitFor(t, "the confirmation deadline armed", func() bool { return f.h.timers.armed(30*time.Second) == 1 })
		f.h.timers.fire(30 * time.Second)
		failed(t, f, agent.ModeAuto)
	})
	t.Run("the process exits first", func(t *testing.T) {
		f := setup(t)
		h, th := f.h, f.th
		h.r.exit(th.ID, "killed", 137)
		h.waitIdle(th.ID, 3)
		if got := h.thread(th.ID).PermMode; got != agent.ModeSupervised {
			t.Fatalf("stored mode %s", got)
		}
		h.r.mu.Lock()
		specs := slices.Clone(h.r.specs)
		h.r.mu.Unlock()
		if len(specs) != 2 || !strings.Contains(strings.Join(specs[1].Argv, " "), "--permission-mode default") {
			t.Fatalf("relaunch: %+v", specs)
		}
		if w := h.r.writesTo(th.ID, "run1.2"); len(w) != 3 || w[1] != msgOfItem(th.ID, f.two.ItemID) || w[2] != msgOfItem(th.ID, f.three.ItemID) {
			t.Fatalf("writes to the new process: %v", w)
		}
		if slices.Contains(h.r.writesTo(th.ID, "run1.1"), msgOfItem(th.ID, f.two.ItemID)) {
			t.Fatal("the turn reached the old process")
		}
		if _, err := h.st.GetItem(bg, noticeID(th.ID, "mode-void", f.set)); err != nil {
			t.Fatalf("no notice: %v", err)
		}
	})
}
