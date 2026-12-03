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
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// sidebarView is what the sidebar's status slot is driven by in a thread
// (docs/chat/17-layout.md 17.3).
type sidebarView struct {
	Status             agent.ThreadStatus
	ActiveRunStartedAt int64
	LastRunStatus      agent.RunStatus
	LastRunEndedAt     int64
	Queued             int
}

func (v sidebarView) String() string {
	return fmt.Sprintf("{%s started=%d last=%s@%d queued=%d}", v.Status, v.ActiveRunStartedAt, v.LastRunStatus, v.LastRunEndedAt, v.Queued)
}

func viewOfThread(th agent.Thread) sidebarView {
	return sidebarView{th.Status, th.ActiveRunStartedAt, th.LastRunStatus, th.LastRunEndedAt, th.QueuedCount}
}

// sidebarFrames are the thread's sidebar views as a shell subscriber gets
// them: one per committed thread event (the hub sends the thread whole after
// each), in order, with consecutive repeats left out (a repeat is a frame
// about another field).
func sidebarFrames(t *testing.T, h *harness, threadID string) []sidebarView {
	t.Helper()
	var out []sidebarView
	for _, ev := range h.events(threadID) {
		if ev.Kind != agent.EventThread {
			continue
		}
		var th agent.Thread
		if err := json.Unmarshal(ev.Payload, &th); err != nil {
			t.Fatal(err)
		}
		if v := viewOfThread(th); len(out) == 0 || out[len(out)-1] != v {
			out = append(out, v)
		}
	}
	return out
}

// walkAgent is the agent of TestSidebarFieldsFollowTheRuns. By the turn it
// gets: the 1st asks for approval (request "r1") and finishes once answered;
// the 2nd works until it is interrupted; the 3rd fails; the 4th works until
// the test ends it (emit); the 5th finishes at once.
func walkAgent() scriptFunc {
	echo := echoAgent()
	turns := 0 // the fake runner calls scripts with its lock held
	var first string
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type    string `json:"type"`
			UUID    string `json:"uuid"`
			Request struct {
				Subtype string `json:"subtype"`
			} `json:"request"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		started := func(uuid string) json.RawMessage {
			return jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": uuid, "state": "started"})
		}
		switch {
		case m.Type == "user":
			turns++
			switch turns {
			case 1:
				first = m.UUID
				return []json.RawMessage{started(m.UUID), canUseTool("r1", "tu1", "ls")}
			case 2, 4:
				return []json.RawMessage{started(m.UUID)}
			case 3:
				return []json.RawMessage{started(m.UUID), jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution",
					"is_error": true, "errors": []string{"it broke"}, "user_message_uuid": m.UUID})}
			}
			return echo(line)
		case m.Type == "control_response":
			// The answer to "r1": the first turn finishes.
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-1", "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "listed"}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "listed", "user_message_uuid": first}),
			}
		case m.Type == "control_request" && m.Request.Subtype == "interrupt":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID}}),
				jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution", "result": ""}),
			}
		}
		return echo(line)
	}
}

// The sidebar's status slot follows the runs, from the hub's own state: one
// thread walked through running, waiting for approval, running again,
// completed, interrupted, failed, and a message queued behind a run. Every
// change of the fields reaches a shell subscriber as the thread's own event,
// in order, and a restarted manager shows the same.
func TestSidebarFieldsFollowTheRuns(t *testing.T) {
	h := newHarness(t)
	th := h.create(walkAgent())
	ctx := context.Background()
	const T = testNow // the harness's clock does not move

	h.send(th.ID, "list the files")
	req := h.pendingRequest(th.ID)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRequestRespond, ThreadID: th.ID, RequestID: req.ID, Decision: agent.DecideAllow})
	h.waitIdle(th.ID, 1)

	h.send(th.ID, "work until stopped")
	waitFor(t, "the second run running", func() bool { return h.thread(th.ID).Status == agent.ThreadRunning })
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID})
	waitFor(t, "the second run interrupted", func() bool { return h.thread(th.ID).LastRunStatus == agent.RunInterrupted })

	h.send(th.ID, "fail")
	waitFor(t, "the third run failed", func() bool { return h.thread(th.ID).LastRunStatus == agent.RunFailed })

	h.send(th.ID, "work until I say")
	waitFor(t, "the fourth run running", func() bool { return h.thread(th.ID).Status == agent.ThreadRunning })
	ack := h.send(th.ID, "and then this")
	waitFor(t, "the fifth message queued", func() bool { return h.thread(th.ID).QueuedCount == 1 })
	// The fourth turn ends; the queued one starts and finishes.
	runs := h.runs(th.ID)
	fourth := runs[len(runs)-2]
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok",
		"user_message_uuid": msgOfItem(th.ID, fourth.UserItemID)}))
	waitFor(t, "the fifth run completed", func() bool {
		for _, r := range h.runs(th.ID) {
			if r.ID == ack.RunID {
				return r.Status == agent.RunCompleted
			}
		}
		return false
	})

	idle := func(last agent.RunStatus) sidebarView {
		return sidebarView{Status: agent.ThreadIdle, LastRunStatus: last, LastRunEndedAt: T}
	}
	want := []sidebarView{
		{Status: agent.ThreadIdle},
		{Status: agent.ThreadStarting},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T},
		{Status: agent.ThreadWaiting, ActiveRunStartedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T},
		idle(agent.RunCompleted),
		{Status: agent.ThreadStarting, LastRunStatus: agent.RunCompleted, LastRunEndedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T, LastRunStatus: agent.RunCompleted, LastRunEndedAt: T},
		{Status: agent.ThreadStopping, ActiveRunStartedAt: T, LastRunStatus: agent.RunCompleted, LastRunEndedAt: T},
		idle(agent.RunInterrupted),
		{Status: agent.ThreadStarting, LastRunStatus: agent.RunInterrupted, LastRunEndedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T, LastRunStatus: agent.RunInterrupted, LastRunEndedAt: T},
		{Status: agent.ThreadFailed, LastRunStatus: agent.RunFailed, LastRunEndedAt: T},
		{Status: agent.ThreadStarting, LastRunStatus: agent.RunFailed, LastRunEndedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T, LastRunStatus: agent.RunFailed, LastRunEndedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T, LastRunStatus: agent.RunFailed, LastRunEndedAt: T, Queued: 1},
		{Status: agent.ThreadStarting, LastRunStatus: agent.RunCompleted, LastRunEndedAt: T},
		{Status: agent.ThreadRunning, ActiveRunStartedAt: T, LastRunStatus: agent.RunCompleted, LastRunEndedAt: T},
		idle(agent.RunCompleted),
	}
	if got := sidebarFrames(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("sidebar frames:\n got %v\nwant %v", got, want)
	}

	// The stored thread is what the last frame said, and a restarted
	// manager shows the same, in its snapshot and its store.
	before := h.thread(th.ID)
	if viewOfThread(before) != want[len(want)-1] {
		t.Fatalf("stored %v, last frame %v", viewOfThread(before), want[len(want)-1])
	}
	h.m.Close()
	h.m = h.newManager()
	if err := h.m.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	sub, err := h.m.Subscribe(ctx, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	snap, ok := (<-sub.Frames()).(agent.SnapshotFrame)
	if !ok {
		t.Fatal("the first frame is not a snapshot")
	}
	if viewOfThread(snap.Thread) != viewOfThread(before) {
		t.Fatalf("after the restart the snapshot shows %v, before it %v", viewOfThread(snap.Thread), viewOfThread(before))
	}
	ts, err := h.st.ListThreads(ctx, store.ThreadFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 1 || viewOfThread(ts[0]) != viewOfThread(before) {
		t.Fatalf("after the restart the sidebar list shows %v", ts)
	}
}

// A thread's machine is named as the hub configures it, from its creation;
// a rename reaches the sidebar as a thread event, through the thread's actor
// or without one, and does not move the thread (its UpdatedAt stays); a
// machine the hub no longer names keeps its last name.
func TestMachineNameIsResolvedAndRefreshed(t *testing.T) {
	h := newHarness(t)
	names := map[string]string{"m1": "desk"}
	var mu sync.Mutex
	lookup := func(key string) MachineState {
		mu.Lock()
		defer mu.Unlock()
		return MachineState{Name: names[key]}
	}
	rename := func(key, name string) {
		mu.Lock()
		defer mu.Unlock()
		if name == "" {
			delete(names, key)
		} else {
			names[key] = name
		}
	}
	h.machine = lookup
	h.m.Close()
	h.m = h.newManager()
	ctx := context.Background()

	busy := h.create(echoAgent()) // has an actor: it ran a turn
	h.send(busy.ID, "hello")
	h.waitIdle(busy.ID, 1)
	quiet := h.create(echoAgent()) // never used yet: no actor
	for _, id := range []string{busy.ID, quiet.ID} {
		if got := h.thread(id).MachineName; got != "desk" {
			t.Fatalf("created with machine name %q, want desk", got)
		}
	}
	updated := map[string]int64{busy.ID: h.thread(busy.ID).UpdatedAt, quiet.ID: h.thread(quiet.ID).UpdatedAt}
	events := map[string]int{busy.ID: len(h.events(busy.ID)), quiet.ID: len(h.events(quiet.ID))}

	h.clock.Add(1000)
	rename("m1", "laptop")
	if err := h.m.RefreshMachines(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{busy.ID, quiet.ID} {
		th := h.thread(id)
		if th.MachineName != "laptop" {
			t.Fatalf("%s after the rename: %q", id, th.MachineName)
		}
		if th.UpdatedAt != updated[id] {
			t.Errorf("%s: a rename moved the thread (updated %d, was %d)", id, th.UpdatedAt, updated[id])
		}
		evs := h.events(id)
		if len(evs) != events[id]+1 {
			t.Fatalf("%s: %d events for the rename, want 1", id, len(evs)-events[id])
		}
		var shown agent.Thread
		last := evs[len(evs)-1]
		if last.Kind != agent.EventThread || json.Unmarshal(last.Payload, &shown) != nil || shown.MachineName != "laptop" {
			t.Fatalf("%s: the rename's event is %s %s", id, last.Kind, last.Payload)
		}
	}
	// The quiet thread's first actor starts from the renamed thread.
	h.send(quiet.ID, "hi")
	h.waitIdle(quiet.ID, 1)
	if got := h.thread(quiet.ID).MachineName; got != "laptop" {
		t.Fatalf("after its first run the quiet thread names %q", got)
	}

	// A refresh with nothing new changes nothing; a machine no longer
	// configured keeps its last name.
	n := len(h.events(busy.ID))
	rename("m1", "")
	if err := h.m.RefreshMachines(ctx); err != nil {
		t.Fatal(err)
	}
	if got := h.thread(busy.ID).MachineName; got != "laptop" {
		t.Fatalf("a machine no longer configured renamed the thread to %q", got)
	}
	if len(h.events(busy.ID)) != n {
		t.Fatal("a refresh that changed nothing committed an event")
	}
}

// attentionFrames are the thread's attention as a shell subscriber gets it,
// one per committed thread event, consecutive repeats left out.
func attentionFrames(t *testing.T, h *harness, threadID string) []string {
	t.Helper()
	var out []string
	for _, ev := range h.events(threadID) {
		if ev.Kind != agent.EventThread {
			continue
		}
		var th agent.Thread
		if err := json.Unmarshal(ev.Payload, &th); err != nil {
			t.Fatal(err)
		}
		if k := th.Attention.Kind; len(out) == 0 || out[len(out)-1] != k {
			out = append(out, k)
		}
	}
	return out
}

// What the person must see on a thread's row that is not a run status: one
// thread walked through each kind, each set when its condition arises and
// cleared when it no longer holds, every change a thread event in order, and
// the persisted ones still there after a restart.
//   - not_ready: the agent cannot be started (the F4 limit); cleared when an
//     agent process starts;
//   - not_sent: a message withdrawn before it was sent; cleared by the next
//     message accepted in the thread;
//   - quarantined: from the hub's state of the machine; cleared when the
//     machine is verified again. It goes over the others.
func TestSidebarAttentionFollowsTheThread(t *testing.T) {
	h := newHarness(t)
	fr := newFailRunner(h.r)
	fr.startErr = func(int) error { return errNoClaude }
	var refuse atomic.Bool
	var mu sync.Mutex
	quarantined := false
	build := func() {
		h.rebuild(func(c *Config) {
			c.Runners = fr
			c.Backoff = nil
			c.Rand = func() float64 { return 0.5 }
			c.DispatchGate = func(_ context.Context, d DispatchInfo) (func(), bool, string) {
				if refuse.Load() && d.Kind == kindTurn {
					return nil, false, ReasonMessageWithdrawn
				}
				return func() {}, true, ""
			}
			c.Machine = func(string) MachineState {
				mu.Lock()
				defer mu.Unlock()
				return MachineState{Name: "desk", Quarantined: quarantined}
			}
		})
	}
	build()
	ctx := context.Background()
	th := h.create(echoAgent())
	attention := func() agent.Attention { return h.thread(th.ID).Attention }
	restart := func() {
		t.Helper()
		build()
		if err := h.m.Resume(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// not_ready: the agent is not found, startFailLimit times.
	h.send(th.ID, "one")
	driveOutage(t, h, fr, []time.Duration{225 * ms, 450 * ms, 900 * ms, 1800 * ms})
	waitFor(t, "the run failed", func() bool { return lastRun(h, th.ID).Status == agent.RunFailed })
	if a := attention(); a.Kind != agent.AttentionNotReady || !strings.Contains(a.Text, "executable file not found") {
		t.Fatalf("after the start failed: %+v", a)
	}
	waitFor(t, "the stopped connection dropped", func() bool { _, _, open := fr.counts(); return open == 0 })
	restart()
	if a := attention(); a.Kind != agent.AttentionNotReady {
		t.Fatalf("after a restart: %+v", a)
	}
	// Fixed: the next message starts the agent.
	fr.setStartErr(nil)
	h.send(th.ID, "two")
	settleFiring(t, h, 225*ms, "the second run completed", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	if a := attention(); a != (agent.Attention{}) {
		t.Fatalf("after an agent started: %+v", a)
	}

	// not_sent: the hub withdraws the message before it is written.
	refuse.Store(true)
	h.send(th.ID, "three")
	waitFor(t, "the third run cancelled", func() bool { return lastRun(h, th.ID).Status == agent.RunCancelled })
	refuse.Store(false)
	if a := attention(); a.Kind != agent.AttentionNotSent || !strings.Contains(a.Text, ReasonMessageWithdrawn) {
		t.Fatalf("after a withdrawn message: %+v", a)
	}
	restart()
	if a := attention(); a.Kind != agent.AttentionNotSent {
		t.Fatalf("after a restart: %+v", a)
	}
	h.send(th.ID, "four")
	h.waitIdle(th.ID, 4)
	if a := attention(); a != (agent.Attention{}) {
		t.Fatalf("after the next message: %+v", a)
	}

	// quarantined, from the hub; a withdrawn message does not replace it.
	setQuarantined := func(v bool) {
		mu.Lock()
		quarantined = v
		mu.Unlock()
		if err := h.m.RefreshMachines(ctx); err != nil {
			t.Fatal(err)
		}
	}
	setQuarantined(true)
	if a := attention(); a.Kind != agent.AttentionQuarantined || !strings.Contains(a.Text, "desk") {
		t.Fatalf("after the quarantine: %+v", a)
	}
	refuse.Store(true)
	h.send(th.ID, "five")
	waitFor(t, "the fifth run cancelled", func() bool { return lastRun(h, th.ID).Status == agent.RunCancelled })
	refuse.Store(false)
	if a := attention(); a.Kind != agent.AttentionQuarantined {
		t.Fatalf("a withdrawn message replaced the quarantine: %+v", a)
	}
	restart()
	if a := attention(); a.Kind != agent.AttentionQuarantined {
		t.Fatalf("after a restart: %+v", a)
	}
	setQuarantined(false)
	if a := attention(); a != (agent.Attention{}) {
		t.Fatalf("after the machine was verified again: %+v", a)
	}

	want := []string{"", agent.AttentionNotReady, "", agent.AttentionNotSent, "", agent.AttentionQuarantined, ""}
	if got := attentionFrames(t, h, th.ID); !slices.Equal(got, want) {
		t.Fatalf("attention frames:\n got %q\nwant %q", got, want)
	}
}
