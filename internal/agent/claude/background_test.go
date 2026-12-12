package claude

import (
	"encoding/json"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// The background roster: a backgrounded shell (its command from the Bash
// call that launched it), the full list from background_tasks_changed, a
// Monitor, a background subagent with its progress, and removal when each
// ends; the process ending clears it.
func TestBackgroundRoster(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_bg"}, nopWriter{})
	s.proc = "p1" // the running process the lines are from
	seq := int64(0)
	var last *[]agent.BackgroundTask
	feed := func(v map[string]any) {
		t.Helper()
		seq++
		b, _ := json.Marshal(v)
		ups, err := s.Apply(runner.Line{Seq: seq, Time: 1000 * seq, Src: runner.SrcAgent, Line: b, Proc: "p1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range ups {
			if u.Thread != nil && u.Thread.Background != nil {
				l := *u.Thread.Background
				last = &l
			}
		}
	}
	tool := func(id, name string, input map[string]any) {
		feed(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + id, "role": "assistant",
			"content": []any{map[string]any{"type": "tool_use", "id": id, "name": name, "input": input}}}})
	}
	tool("tu1", "Bash", map[string]any{"command": "python train.py", "run_in_background": true})
	feed(map[string]any{"type": "system", "subtype": "task_started", "task_id": "b1", "tool_use_id": "tu1",
		"description": "B4 training run", "is_backgrounded": true, "task_type": "local_bash"})
	if last == nil || len(*last) != 1 || (*last)[0].Kind != agent.BgCommand || (*last)[0].Command != "python train.py" || (*last)[0].Description != "B4 training run" {
		t.Fatalf("after a background shell: %+v", last)
	}
	tool("tu2", "Monitor", map[string]any{"command": "tail -f log | grep step"})
	feed(map[string]any{"type": "system", "subtype": "task_started", "task_id": "m1", "tool_use_id": "tu2",
		"description": "watch steps", "is_backgrounded": true, "task_type": "local_bash"})
	feed(map[string]any{"type": "system", "subtype": "task_started", "task_id": "a1", "tool_use_id": "tu3",
		"description": "Research", "is_backgrounded": true, "task_type": "local_agent"})
	feed(map[string]any{"type": "system", "subtype": "task_progress", "task_id": "a1", "description": "Reading files",
		"usage": map[string]any{"tool_uses": 3}})
	kinds := map[string]agent.BackgroundTask{}
	for _, b := range *last {
		kinds[b.ID] = b
	}
	if kinds["m1"].Kind != agent.BgMonitor || kinds["a1"].Kind != agent.BgSubagent || kinds["a1"].Progress != "Reading files" || kinds["a1"].ToolUses != 3 {
		t.Fatalf("roster: %+v", *last)
	}
	// The full list of shells, as Claude reports it: b1 gone, a new one.
	feed(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{
		map[string]any{"task_id": "m1", "task_type": "local_bash", "description": "watch steps", "start_time": 2000},
		map[string]any{"task_id": "b2", "task_type": "local_bash", "description": "copy", "start_time": 9000},
	}})
	if len(*last) != 3 || kinds2(*last)["b1"] || !kinds2(*last)["b2"] || !kinds2(*last)["a1"] {
		t.Fatalf("after the full list: %+v", *last)
	}
	feed(map[string]any{"type": "system", "subtype": "task_notification", "task_id": "a1", "status": "completed"})
	feed(map[string]any{"type": "system", "subtype": "task_updated", "task_id": "b2", "patch": map[string]any{"status": "killed"}})
	if len(*last) != 1 || (*last)[0].ID != "m1" {
		t.Fatalf("after ends: %+v", *last)
	}
	ups := s.applyExit(runner.Line{Seq: 99, Time: 99000}, runner.Event{Event: runner.EventExit, Reason: "exit"})
	cleared := false
	for _, u := range ups {
		if u.Thread != nil && u.Thread.Background != nil && len(*u.Thread.Background) == 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatal("the process ended and its background work is still listed")
	}
}

func kinds2(l []agent.BackgroundTask) map[string]bool {
	m := map[string]bool{}
	for _, b := range l {
		m[b.ID] = true
	}
	return m
}

// One source: what the list shows is what keeps the process from idling and
// what watches count (BackgroundTasks, IdleOK), whether a task came from
// task_started, the full list alone, or went with a terminal task_updated
// (Sol on c16f85b).
func TestBackgroundOneLifecycleSource(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_bg2"}, nopWriter{})
	s.proc = "p1"
	seq := int64(0)
	feed := func(v map[string]any) {
		t.Helper()
		seq++
		b, _ := json.Marshal(v)
		if _, err := s.Apply(runner.Line{Seq: seq, Time: 1000 * seq, Src: runner.SrcAgent, Line: b, Proc: "p1"}); err != nil {
			t.Fatal(err)
		}
	}
	feed(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{
		map[string]any{"task_id": "b1", "task_type": "local_bash", "description": "one"}}})
	if s.BackgroundTasks() != 1 || len(s.Background()) != 1 || s.IdleOK() {
		t.Fatalf("a list-only add: count %d, list %d, idle %v", s.BackgroundTasks(), len(s.Background()), s.IdleOK())
	}
	feed(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{}})
	if s.BackgroundTasks() != 0 || len(s.Background()) != 0 || !s.IdleOK() {
		t.Fatalf("a list-only removal: count %d, list %d", s.BackgroundTasks(), len(s.Background()))
	}
	feed(map[string]any{"type": "system", "subtype": "task_started", "task_id": "b2", "is_backgrounded": true, "task_type": "local_bash"})
	feed(map[string]any{"type": "system", "subtype": "task_updated", "task_id": "b2", "patch": map[string]any{"status": "failed"}})
	if s.BackgroundTasks() != 0 || len(s.Background()) != 0 {
		t.Fatalf("a terminal task_updated: count %d, list %d", s.BackgroundTasks(), len(s.Background()))
	}
}

// A Workflow (a swarm) is a background task too, though Claude Code does not
// mark it is_backgrounded (Alex, 2026-12-11: a running swarm showed nowhere).
// The lines are Claude Code 2.1.339's own, from a one-agent probe.
func TestBackgroundWorkflow(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_wf"}, nopWriter{})
	s.proc = "p1"
	seq := int64(0)
	var last *[]agent.BackgroundTask
	feed := func(raw string) {
		t.Helper()
		seq++
		ups, err := s.Apply(runner.Line{Seq: seq, Time: 1000 * seq, Src: runner.SrcAgent, Line: []byte(raw), Proc: "p1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range ups {
			if u.Thread != nil && u.Thread.Background != nil {
				l := *u.Thread.Background
				last = &l
			}
		}
	}
	feed(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"wm4","run_id":"r","task_type":"local_workflow","description":"probe","start_time":1797041685196}]}`)
	feed(`{"type":"system","subtype":"task_started","task_id":"wm4","run_id":"r","tool_use_id":"toolu_1","description":"probe","task_type":"local_workflow","workflow_name":"fast-window","prompt":"export const meta = {}"}`)
	if last == nil || len(*last) != 1 || (*last)[0].Kind != agent.BgWorkflow || (*last)[0].Description != "fast-window" {
		t.Fatalf("a started workflow: %+v", last)
	}
	feed(`{"type":"system","subtype":"task_progress","task_id":"wm4","description":"Measure","usage":{"tool_uses":0},"workflow_progress":[{"type":"workflow_agent","index":1,"label":"Measure","state":"start"},{"type":"workflow_agent","index":2,"label":"Design","state":"start"},{"type":"workflow_agent","index":3,"label":"Critique","state":"start"}]}`)
	feed(`{"type":"system","subtype":"task_progress","task_id":"wm4","description":"Design","usage":{"tool_uses":4},"workflow_progress":[{"type":"workflow_agent","index":2,"label":"Design","state":"done"}]}`)
	w := (*last)[0]
	if w.Agents != 2 || w.AgentsDone != 1 || w.Kind != agent.BgWorkflow || w.Description != "fast-window" {
		t.Fatalf("progress: %+v", w)
	}
	// The full list again keeps it (and its counts) while it runs.
	feed(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"wm4","run_id":"r","task_type":"local_workflow","description":"probe","start_time":1797041685196}]}`)
	if len(*last) != 1 || (*last)[0].Agents != 2 || (*last)[0].Description != "fast-window" {
		t.Fatalf("after the full list: %+v", *last)
	}
	if s.IdleOK() || s.BackgroundTasks() != 1 {
		t.Fatalf("a running workflow keeps the chat busy: idle %v, %d tasks", s.IdleOK(), s.BackgroundTasks())
	}
	// A failed agent is ended, not done.
	feed(`{"type":"system","subtype":"task_progress","task_id":"wm4","description":"Critique","usage":{"tool_uses":5},"workflow_progress":[{"type":"workflow_agent","index":3,"label":"Critique","state":"failed"}]}`)
	if w := (*last)[0]; w.Agents != 1 || w.AgentsDone != 1 || w.AgentsFailed != 1 {
		t.Fatalf("a failed agent: %+v", w)
	}
	feed(`{"type":"system","subtype":"task_updated","task_id":"wm4","run_id":"r","patch":{"status":"completed","end_time":1797041686836}}`)
	if len(*last) != 0 || !s.IdleOK() || s.BackgroundTasks() != 0 {
		t.Fatalf("an ended workflow stays: %+v (idle %v)", *last, s.IdleOK())
	}

	// Gone from the full list only (no end line): its agents go with it, so
	// the same id used again starts counting afresh (Sol).
	feed(`{"type":"system","subtype":"task_started","task_id":"wm5","task_type":"local_workflow","workflow_name":"again"}`)
	feed(`{"type":"system","subtype":"task_progress","task_id":"wm5","description":"x","usage":{"tool_uses":0},"workflow_progress":[{"type":"workflow_agent","index":1,"state":"start"},{"type":"workflow_agent","index":2,"state":"done"}]}`)
	feed(`{"type":"system","subtype":"background_tasks_changed","tasks":[]}`)
	if len(*last) != 0 || !s.IdleOK() {
		t.Fatalf("a workflow the full list dropped stays: %+v", *last)
	}
	feed(`{"type":"system","subtype":"task_started","task_id":"wm5","task_type":"local_workflow","workflow_name":"again"}`)
	feed(`{"type":"system","subtype":"task_progress","task_id":"wm5","description":"y","usage":{"tool_uses":0},"workflow_progress":[{"type":"workflow_agent","index":1,"state":"start"}]}`)
	if w := (*last)[0]; w.Agents != 1 || w.AgentsDone != 0 {
		t.Fatalf("a reused id inherited counts: %+v", w)
	}
}

// Stop on a running swarm, as Claude Code 2.1.339 answered it live: the
// workflow is killed, its agents end in "error", and a sibling background
// shell stays (Sol on 801766e).
func TestBackgroundWorkflowStopped(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_wfs"}, nopWriter{})
	s.proc = "p1"
	seq := int64(0)
	var last *[]agent.BackgroundTask
	feed := func(raw string) {
		t.Helper()
		seq++
		ups, err := s.Apply(runner.Line{Seq: seq, Time: 1000 * seq, Src: runner.SrcAgent, Line: []byte(raw), Proc: "p1"})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range ups {
			if u.Thread != nil && u.Thread.Background != nil {
				l := *u.Thread.Background
				last = &l
			}
		}
	}
	feed(`{"type":"system","subtype":"task_started","task_id":"bohoijc7j","task_type":"local_bash","is_backgrounded":true,"description":"sleep 150"}`)
	feed(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"bohoijc7j","task_type":"local_bash"},{"task_id":"wlpe9nq3d","task_type":"local_workflow","description":"probe"}]}`)
	feed(`{"type":"system","subtype":"task_started","task_id":"wlpe9nq3d","task_type":"local_workflow","workflow_name":"stopprobe"}`)
	feed(`{"type":"system","subtype":"task_progress","task_id":"wlpe9nq3d","description":"a","usage":{"tool_uses":0},"workflow_progress":[{"type":"workflow_agent","index":1,"state":"start"},{"type":"workflow_agent","index":2,"state":"start"}]}`)
	if len(*last) != 2 {
		t.Fatalf("the shell and the swarm: %+v", *last)
	}
	feed(`{"type":"system","subtype":"task_progress","task_id":"wlpe9nq3d","description":"a","usage":{"tool_uses":0},"workflow_progress":[{"type":"workflow_agent","index":1,"state":"error"},{"type":"workflow_agent","index":2,"state":"error"}]}`)
	feed(`{"type":"system","subtype":"task_updated","task_id":"wlpe9nq3d","patch":{"status":"killed","end_time":1797043435003}}`)
	feed(`{"type":"system","subtype":"task_notification","task_id":"wlpe9nq3d","status":"stopped"}`)
	feed(`{"type":"system","subtype":"background_tasks_changed","tasks":[{"task_id":"bohoijc7j","task_type":"local_bash"}]}`)
	if len(*last) != 1 || (*last)[0].ID != "bohoijc7j" || s.BackgroundTasks() != 1 {
		t.Fatalf("after Stop: only the shell: %+v", *last)
	}
}
