package threads

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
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
