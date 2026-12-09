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
	h.send(th.ID, "again") // the thread's actor reads its log
	waitFor(t, "the stale list replaced", func() bool { return h.thread(th.ID).Background == "" })
}
