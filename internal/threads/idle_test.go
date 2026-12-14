package threads

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// idleAfter is the idle time of these tests: a duration no other timer of
// the manager has, so firing it fires only the idle timer.
const idleAfter = 90 * time.Second

// idleHarness is a harness whose manager closes idle agents after idleAfter.
func idleHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.idleClose = idleAfter
	h.m.Close()
	h.m = h.newManager()
	return h
}

// sessionAgent is echoAgent, except that the first turn it gets opens the
// agent's own session first, so every later launch resumes it.
func sessionAgent() scriptFunc {
	echo := echoAgent()
	opened := false // the fake runner calls scripts with its lock held
	return func(line json.RawMessage) []json.RawMessage {
		out := echo(line)
		if hubKind(line) == "user/" && !opened {
			opened = true
			init := jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "native-1"})
			out = append([]json.RawMessage{init}, out...)
		}
		return out
	}
}

// idleThread is a thread that has finished one turn and whose agent process
// still runs: idle.
func idleThread(t *testing.T, h *harness) agent.Thread {
	t.Helper()
	th := h.create(sessionAgent())
	h.send(th.ID, "hello")
	h.waitIdle(th.ID, 1)
	return th
}

// timersOf counts the timers of duration d the manager has made.
func timersOf(h *harness, d time.Duration) int {
	h.timers.mu.Lock()
	defer h.timers.mu.Unlock()
	n := 0
	for _, t := range h.timers.timers {
		if t.d == d {
			n++
		}
	}
	return n
}

// waitHints waits until the thread's runner has received n idle hints and
// returns them.
func waitHints(t *testing.T, h *harness, threadID string, n int) []fakeHint {
	t.Helper()
	var hs []fakeHint
	waitFor(t, "idle hints", func() bool {
		hs = h.r.hintsOf(threadID)
		return len(hs) >= n
	})
	if len(hs) != n {
		t.Fatalf("%d idle hints, want %d: %+v", len(hs), n, hs)
	}
	return hs
}

// waitArmed waits until exactly one idle timer of duration d is armed.
func waitArmed(t *testing.T, h *harness, d time.Duration) {
	t.Helper()
	waitFor(t, "the idle timer armed", func() bool { return h.timers.armed(d) == 1 })
}

// notices returns the thread's notices.
func notices(h *harness, threadID string) []agent.Item {
	var out []agent.Item
	for _, it := range h.items(threadID) {
		if it.Type == agent.ItemNotice {
			out = append(out, it)
		}
	}
	return out
}

// After the idle time, and not before, the runner gets the idle hint for the
// running process at the end of its log; when it closes the process, the
// thread stays idle with no process, without a notice, an error, a run
// outcome or even an event. The next message starts process N+1, which
// resumes the session, and the history is intact.
func TestIdleCloseAfterTheIdleTime(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("hinted before the idle time passed: %+v", hs)
	}
	if got := h.thread(th.ID).RunnerProc; got != "run1.1" {
		t.Fatalf("stored process %q, want run1.1", got)
	}
	events, items := len(h.events(th.ID)), len(h.items(th.ID))

	h.timers.fire(idleAfter)
	hs := waitHints(t, h, th.ID, 1)
	if want := (fakeHint{thread: th.ID, proc: "run1.1", seq: int64(len(h.r.logOf(th.ID))), ok: true, honoured: true}); hs[0] != want {
		t.Fatalf("hint %+v, want %+v", hs[0], want)
	}
	if !h.r.idleClose(th.ID) {
		t.Fatal("the runner did not close the process on the hint")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
	got := h.thread(th.ID)
	if got.Status != agent.ThreadIdle || got.LastError != "" || got.LastRunStatus != agent.RunCompleted || got.Offline {
		t.Fatalf("after the close: %+v", got)
	}
	if n := len(h.events(th.ID)); n != events {
		t.Fatalf("the idle close committed %d events", n-events)
	}
	if n := len(h.items(th.ID)); n != items || len(notices(h, th.ID)) != 0 {
		t.Fatalf("the idle close added items: %d -> %d, notices %v", items, n, notices(h, th.ID))
	}
	if h.timers.armed(idleAfter) != 0 {
		t.Fatal("an idle timer is armed with no process")
	}

	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	runs := h.runs(th.ID)
	if runs[1].Status != agent.RunCompleted {
		t.Fatalf("the run after the close: %+v", runs[1])
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 || !slices.Contains(specs[1].Argv, "--resume") || specs[1].IdleCloseSec != idleGraceSec {
		t.Fatalf("process N+1 was started with %+v", specs)
	}
	if got := h.thread(th.ID).RunnerProc; got != "run1.2" {
		t.Fatalf("stored process %q, want run1.2", got)
	}
	var texts []string
	for _, it := range h.items(th.ID) {
		if text := visibleText(it); text != "" {
			texts = append(texts, text)
		}
	}
	if len(texts) != 4 || texts[0] != "hello" || texts[2] != "again" {
		t.Fatalf("history after the close: %q", texts)
	}
}

// Any activity starts the idle time again: a line from the agent, and a
// command that changes the thread. The hint that follows names the log as
// it ends after that activity.
func TestIdleActivityRestartsTheWait(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)

	// The agent says something on its own.
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "system", "subtype": "init", "session_id": "native-1"}))
	waitFor(t, "a second idle timer", func() bool { return timersOf(h, idleAfter) == 2 && h.timers.armed(idleAfter) == 1 })

	// A person renames the thread.
	title := "renamed"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	waitFor(t, "a third idle timer", func() bool { return timersOf(h, idleAfter) == 3 && h.timers.armed(idleAfter) == 1 })
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("hinted while active: %+v", hs)
	}

	h.timers.fire(idleAfter)
	hs := waitHints(t, h, th.ID, 1)
	if !hs[0].honoured || hs[0].seq != int64(len(h.r.logOf(th.ID))) {
		t.Fatalf("hint after the activity: %+v (log ends at %d)", hs[0], len(h.r.logOf(th.ID)))
	}
}

// An agent is never closed while it has something to do: a pending request,
// a queued run, an outbox row not yet handed to the runner, or a row the
// sender has reserved and not seen answered. Once that is over, the idle
// time starts again.
func TestIdleNeverClosesABusyThread(t *testing.T) {
	t.Run("pending request", func(t *testing.T) {
		h := idleHarness(t)
		th := h.create(askOnce())
		h.send(th.ID, "ls")
		req := h.pendingRequest(th.ID)
		assertNoIdle(t, h, th.ID)
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRequestRespond, ThreadID: th.ID, RequestID: req.ID, Decision: agent.DecideDeny})
		// The denied turn never finishes in this script: still not idle.
		assertNoIdle(t, h, th.ID)
	})
	t.Run("queued run", func(t *testing.T) {
		h := idleHarness(t)
		echo := echoAgent()
		hang := true
		th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
			if hubKind(line) == "user/" && hang {
				hang = false
				return nil // the first turn works on and on
			}
			return echo(line)
		}))
		h.send(th.ID, "first")
		h.send(th.ID, "second")
		waitFor(t, "a queued run", func() bool { return h.thread(th.ID).QueuedCount == 1 })
		assertNoIdle(t, h, th.ID)
	})
	t.Run("row before its reservation", func(t *testing.T) {
		h := newHarness(t)
		h.idleClose = idleAfter
		release := make(chan struct{})
		t.Cleanup(func() { closeOnce(release) })
		h.dispatchGate = func(ctx context.Context, d DispatchInfo) (func(), bool, string) {
			if d.Kind == kindSet {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			return func() {}, true, ""
		}
		h.m.Close()
		h.m = h.newManager()
		th := idleThread(t, h)
		waitArmed(t, h, idleAfter)
		model := "other"
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &model})
		waitFor(t, "the row pending at the gate", func() bool { return pendingRows(h, th.ID) == 1 })
		assertNoIdle(t, h, th.ID)
		closeOnce(release)
		waitAnswered(t, h, th.ID)
		waitArmed(t, h, idleAfter)
		h.timers.fire(idleAfter)
		waitHints(t, h, th.ID, 1)
	})
	t.Run("reserved row", func(t *testing.T) {
		h := idleHarness(t)
		th := idleThread(t, h)
		waitArmed(t, h, idleAfter)
		hook := h.r.addHook(&writeHook{
			match:     func(_ string, line json.RawMessage) bool { return strings.Contains(string(line), "set_model") },
			beforeLog: make(chan struct{}),
			once:      true,
		})
		model := "other"
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Model: &model})
		<-hook.reached // reserved and with the runner, not answered
		assertNoIdle(t, h, th.ID)
		close(hook.beforeLog)
		waitAnswered(t, h, th.ID)
		waitArmed(t, h, idleAfter)
		h.timers.fire(idleAfter)
		waitHints(t, h, th.ID, 1)
	})
}

// waitAnswered waits until the agent's answer to the model change, the last
// line the change brings, has been committed (the stored runner cursor is at
// the end of the log; the scripted agent answers without confirming the
// model, which the thread notes), and the row is settled; then until the
// actor has finished handling that line, timers included (a subscription is
// answered by the actor's loop after it). The commit is visible before the
// actor re-arms its idle timer for it, and a timer fired in between would be
// replaced and its firing lost. Nothing happens on the thread after that, so
// the idle timer armed next is the one that stays.
func waitAnswered(t *testing.T, h *harness, threadID string) {
	t.Helper()
	waitFor(t, "the model change answered", func() bool {
		return h.thread(threadID).RunnerSeq == int64(len(h.r.logOf(threadID))) &&
			pendingRows(h, threadID) == 0 && len(noticesOf(h, threadID, "control")) == 1
	})
	sub, err := h.m.Subscribe(context.Background(), alice, threadID, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub.Close()
}

func closeOnce(c chan struct{}) {
	select {
	case <-c:
	default:
		close(c)
	}
}

func pendingRows(h *harness, threadID string) int {
	rows, err := h.st.PendingOutbox(context.Background(), threadID)
	if err != nil {
		h.t.Fatal(err)
	}
	return len(rows)
}

// assertNoIdle checks that no idle timer is armed for the thread and that
// firing every idle timer sends no hint.
func assertNoIdle(t *testing.T, h *harness, threadID string) {
	t.Helper()
	// Let the actor finish what it is doing: a subscription is answered by
	// the actor's own loop, after whatever it was handling.
	sub, err := h.m.Subscribe(context.Background(), alice, threadID, nil)
	if err != nil {
		t.Fatal(err)
	}
	sub.Close()
	if n := h.timers.armed(idleAfter); n != 0 {
		t.Fatalf("%d idle timers armed on a busy thread", n)
	}
	h.timers.fire(idleAfter)
	if sub, err = h.m.Subscribe(context.Background(), alice, threadID, nil); err != nil {
		t.Fatal(err)
	}
	sub.Close()
	if hs := h.r.hintsOf(threadID); len(hs) != 0 {
		t.Fatalf("a busy thread was hinted idle: %+v", hs)
	}
}

// A message that arrives while the runner closes the process is refused
// before it is logged, never reaches the dying process, waits for its exit,
// and starts process N+1 with resume, where it is delivered exactly once.
// The run is not failed and nothing is said about the close.
func TestIdleCloseRacingAMessage(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	waitHints(t, h, th.ID, 1)
	if !h.r.beginIdleClose(th.ID) {
		t.Fatal("the runner did not start closing")
	}

	ack := h.send(th.ID, "during the close")
	msgID := msgOfItem(th.ID, ack.ItemID)
	waitFor(t, "the message refused by the closing runner", func() bool {
		return slices.Contains(h.r.refusedWrites(th.ID), msgID)
	})
	if slices.Contains(h.r.writesTo(th.ID, "run1.1"), msgID) {
		t.Fatal("the message reached the closing process")
	}
	if _, ok := h.outboxByID(th.ID)[msgID]; !ok || h.outboxByID(th.ID)[msgID].State != store.OutboxPending {
		t.Fatalf("the refused message's row: %+v", h.outboxByID(th.ID)[msgID])
	}
	h.r.endIdleClose(th.ID)
	h.waitIdle(th.ID, 2)

	if got := h.r.writesTo(th.ID, "run1.2"); !slices.Contains(got, msgID) {
		t.Fatalf("process N+1 got %v, not the message", got)
	}
	n := 0
	for _, id := range append(h.r.writesTo(th.ID, "run1.1"), h.r.writesTo(th.ID, "run1.2")...) {
		if id == msgID {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("the message was written %d times", n)
	}
	runs := h.runs(th.ID)
	if runs[1].ID != ack.RunID || runs[1].Status != agent.RunCompleted {
		t.Fatalf("the run of the message: %+v", runs[1])
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if len(specs) != 2 || !slices.Contains(specs[1].Argv, "--resume") {
		t.Fatalf("process N+1 was started with %+v", specs)
	}
	if ns := notices(h, th.ID); len(ns) != 0 {
		t.Fatalf("notices: %v", ns)
	}
	if row := h.outboxByID(th.ID)[msgID]; row.State != store.OutboxSent {
		t.Fatalf("the message's row: %+v", row)
	}
}

// A message the runner accepts after the hint clears the hint first: the
// runner does not close the process, and the message is delivered to it.
func TestIdleHintClearedByAMessage(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	waitHints(t, h, th.ID, 1)

	ack := h.send(th.ID, "just in time")
	h.waitIdle(th.ID, 2)
	if h.r.idleClose(th.ID) {
		t.Fatal("the runner closed the process after a write cleared the hint")
	}
	if got := h.r.writesTo(th.ID, "run1.1"); !slices.Contains(got, msgOfItem(th.ID, ack.ItemID)) {
		t.Fatalf("the running process got %v", got)
	}
	if got := h.r.running(th.ID); got != "run1.1" {
		t.Fatalf("running %q", got)
	}
	// The thread is idle again: a fresh wait, then a fresh hint.
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	if hs := waitHints(t, h, th.ID, 2); !hs[1].honoured {
		t.Fatalf("the second hint: %+v", hs[1])
	}
}

// Output the agent produces just as the hub decides to close is kept: the
// runner refuses the hint (its log no longer ends where the hub had read),
// the hub applies the line, the close is called off, and once the thread
// has been idle again the close is retried and done.
func TestIdleCloseLateOutputIsKept(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	late := jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-late", "role": "assistant",
		"content": []any{map[string]any{"type": "text", "text": "one more thing"}}}})
	first := true
	h.r.mu.Lock()
	h.r.onHint = func(threadID string) {
		if first {
			first = false
			h.r.emit(threadID, late) // the agent speaks as the hint travels
		}
	}
	h.r.mu.Unlock()

	h.timers.fire(idleAfter)
	hs := waitHints(t, h, th.ID, 1)
	if hs[0].honoured {
		t.Fatalf("the runner honoured a hint its log had moved past: %+v", hs[0])
	}
	if h.r.idleClose(th.ID) {
		t.Fatal("the runner closed the process on a refused hint")
	}
	waitFor(t, "the late output stored", func() bool {
		for _, it := range h.items(th.ID) {
			if visibleText(it) == "one more thing" {
				return true
			}
		}
		return false
	})
	// The late line is activity: a new wait, then the close.
	waitFor(t, "a new idle timer", func() bool { return timersOf(h, idleAfter) == 2 && h.timers.armed(idleAfter) == 1 })
	h.timers.fire(idleAfter)
	if hs := waitHints(t, h, th.ID, 2); !hs[1].honoured {
		t.Fatalf("the retried hint: %+v", hs[1])
	}
	if !h.r.idleClose(th.ID) {
		t.Fatal("the retried close did not happen")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
	found := false
	for _, it := range h.items(th.ID) {
		found = found || visibleText(it) == "one more thing"
	}
	if !found {
		t.Fatal("the late output is gone after the close")
	}
}

// After a hub restart, an idle thread whose process still runs is closed by
// the same rule, its idle time counted from the last activity stored, not
// from the restart: what is left of it, or at once when it has passed. A
// thread whose process is gone is not reattached.
func TestIdleCloseAfterARestart(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)

	// The hub is down for a minute of the 90 s.
	h.m.Close()
	h.clock.Add(time.Minute.Milliseconds())
	h.m = h.newManager()
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitArmed(t, h, idleAfter-time.Minute)
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("hinted before the idle time passed: %+v", hs)
	}
	h.timers.fire(idleAfter - time.Minute)
	if hs := waitHints(t, h, th.ID, 1); !hs[0].honoured {
		t.Fatalf("hint after the restart: %+v", hs[0])
	}
	if !h.r.idleClose(th.ID) {
		t.Fatal("not closed")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })

	// Gone: a restart does not reattach it.
	h.m.Close()
	h.r.mu.Lock()
	attaches := len(h.r.attaches)
	h.r.mu.Unlock()
	h.m = h.newManager()
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.r.mu.Lock()
	again := len(h.r.attaches)
	h.r.mu.Unlock()
	if again != attaches {
		t.Fatal("a thread with no process was reattached")
	}

	// A new process, then a restart after the idle time has passed: the
	// hint goes out as soon as the thread has caught up, with no timer.
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	h.m.Close()
	h.clock.Add(2 * idleAfter.Milliseconds())
	timers := len(h.timers.timers)
	h.m = h.newManager()
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if hs := waitHints(t, h, th.ID, 2); !hs[1].honoured || hs[1].proc != "run1.2" {
		t.Fatalf("hint after a restart past the idle time: %+v", hs[1])
	}
	h.timers.mu.Lock()
	for _, tm := range h.timers.timers[timers:] {
		if tm.d > time.Second {
			t.Errorf("a timer of %s was armed for an idle time that had passed", tm.d)
		}
	}
	h.timers.mu.Unlock()
}

// With idle close turned off, no idle timer is armed, no hint is sent, and a
// restart does not reattach idle threads.
func TestIdleCloseDisabled(t *testing.T) {
	h := newHarness(t)
	h.idleClose = -1
	h.m.Close()
	h.m = h.newManager()
	th := idleThread(t, h)
	h.m.Close()
	h.r.mu.Lock()
	attaches := len(h.r.attaches)
	h.r.mu.Unlock()
	h.m = h.newManager()
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	h.r.mu.Lock()
	again := len(h.r.attaches)
	h.r.mu.Unlock()
	if again != attaches {
		t.Fatal("an idle thread was reattached with idle close off")
	}
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	h.timers.mu.Lock()
	for _, tm := range h.timers.timers {
		if tm.d >= time.Minute {
			t.Errorf("a timer of %s was armed with idle close off", tm.d)
		}
	}
	h.timers.mu.Unlock()
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("hinted with idle close off: %+v", hs)
	}
}

// Background work keeps the process: while the agent has a background task
// running (here a subagent), the idle time passes without a hint; when the
// task ends (its line is activity), the wait starts again and the process
// is then closed as usual (Alex, 2026-12-14: helpers and builds were cut off
// by the idle close).
func TestIdleNeverClosesBackgroundWork(t *testing.T) {
	h := idleHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "system", "subtype": "task_started", "task_id": "a1", "tool_use_id": "tu1",
		"description": "Download the data", "is_backgrounded": true, "task_type": "local_agent"}))
	waitFor(t, "the idle timer stopped for the background task", func() bool { return h.timers.armed(idleAfter) == 0 })
	h.timers.fire(idleAfter)
	time.Sleep(50 * time.Millisecond)
	if hs := h.r.hintsOf(th.ID); len(hs) != 0 {
		t.Fatalf("hinted while a background task runs: %+v", hs)
	}
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a1", "status": "completed"}))
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	waitHints(t, h, th.ID, 1)
}
