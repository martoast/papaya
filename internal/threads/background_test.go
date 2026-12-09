package threads

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// A background shell the agent leaves running is on the thread
// (Thread.Background) once its turn ends, and goes when it ends.
func TestBackgroundWorkIsOnTheThread(t *testing.T) {
	h := newHarness(t)
	echo := echoAgent()
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct{ Type, UUID string }
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && strings.Contains(string(line), "BG") {
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{map[string]any{"task_id": "b1", "task_type": "local_bash", "description": "Sleep then done", "start_time": 5}}}),
				jsonLine(map[string]any{"type": "system", "subtype": "task_started", "task_id": "b1", "description": "Sleep then done", "is_backgrounded": true, "task_type": "local_bash"}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "STARTED", "user_message_uuid": m.UUID}),
			}
		}
		return echo(line)
	}))
	a := h.send(th.ID, "BG please")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted && a.RunID != "" })
	waitFor(t, "the background work on the thread", func() bool {
		return strings.Contains(string(h.thread(th.ID).Background), "Sleep then done")
	})
}

// A stored list no process backs (left by a hub that did not clear it) is
// replaced by the live process's once the log is read, at a restart.
func TestBackgroundReconciledAtLoad(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	a := h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted && a.RunID != "" })
	stale := string(agent.EncodeBackground([]agent.BackgroundTask{{ID: "old", Kind: agent.BgCommand, Description: "gone"}}))
	h.m.Close()
	if _, err := h.mem.CommitBatch(bg, th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{Background: &stale}}); err != nil {
		t.Fatal(err)
	}
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	// Resume alone: no message, no opening of the chat.
	waitFor(t, "the stale list replaced", func() bool { return h.thread(th.ID).Background == "" })
}

// An idle thread with no process and a stored list: Resume clears it
// without starting anything (Sol on ff7bd37).
func TestBackgroundClearedByResumeWithoutAProcess(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	stale := string(agent.EncodeBackground([]agent.BackgroundTask{{ID: "old", Kind: agent.BgCommand}}))
	h.m.Close()
	if _, err := h.mem.CommitBatch(bg, th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{Background: &stale}}); err != nil {
		t.Fatal(err)
	}
	if h.thread(th.ID).RunnerProc != "" {
		t.Fatal("the thread has a process")
	}
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	if b := h.thread(th.ID).Background; b != "" {
		t.Fatalf("still listed after Resume: %s", b)
	}
}

// task.stop sends the agent's live process a stop_task for a listed task;
// a task not listed is refused, and nothing is written.
func TestStopABackgroundTask(t *testing.T) {
	h := newHarness(t)
	echo := echoAgent()
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct{ Type, UUID string }
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && strings.Contains(string(line), "BG") {
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "system", "subtype": "task_started", "task_id": "b1", "description": "train", "is_backgrounded": true, "task_type": "local_bash"}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": m.UUID}),
			}
		}
		return echo(line)
	}))
	h.send(th.ID, "BG please")
	waitFor(t, "the task listed", func() bool { return strings.Contains(string(h.thread(th.ID).Background), `"b1"`) })
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdTaskStop, ThreadID: th.ID, TaskID: "nope"}); ack.OK || ack.Code != CodeNotFound {
		t.Fatalf("an unlisted task: %+v", ack)
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdTaskStop, ThreadID: th.ID, TaskID: "b1"}); !ack.OK {
		t.Fatalf("refused: %+v", ack)
	}
	waitFor(t, "stop_task written", func() bool {
		for _, l := range h.r.logOf(th.ID) {
			if strings.Contains(string(l.Line), `"stop_task"`) && strings.Contains(string(l.Line), `"task_id":"b1"`) {
				return true
			}
		}
		return false
	})
}
