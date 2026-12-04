package claude

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// Turns the agent begins by itself (docs/chat/progress/agent-turns.md). The
// recordings under testdata/agentturns are synthetic: they reproduce the
// shapes of lines a real agent writes in these cases, with invented content.

// turnLog is what a session made of a log: every update in order, and the
// final version of each item.
type turnLog struct {
	items  map[string]agent.Item
	reqs   map[string]agent.Request
	starts []agent.AgentTurn
	ends   []agent.TurnEnd
	trace  []string // starts and ends in order
}

func feedTurns(t *testing.T, s *session, lines []runner.Line) *turnLog {
	t.Helper()
	tl := &turnLog{items: map[string]agent.Item{}, reqs: map[string]agent.Request{}}
	for _, l := range lines {
		ups, err := s.Apply(l)
		if err != nil {
			t.Fatalf("seq %d: %v", l.Seq, err)
		}
		tl.take(ups)
		tl.take(s.Flush(l.Time))
	}
	return tl
}

func (tl *turnLog) take(ups []agent.Update) {
	for _, u := range ups {
		switch {
		case u.Item != nil:
			tl.items[u.Item.ID] = *u.Item
		case u.Request != nil:
			tl.reqs[u.Request.ID] = *u.Request
		case u.RequestCancelled != "":
			r := tl.reqs[u.RequestCancelled]
			r.Status = agent.ReqCancelled
			tl.reqs[u.RequestCancelled] = r
		case u.AgentTurn != nil:
			tl.starts = append(tl.starts, *u.AgentTurn)
			tl.trace = append(tl.trace, "start "+u.AgentTurn.Cause)
		case u.TurnEnd != nil:
			tl.ends = append(tl.ends, *u.TurnEnd)
			tl.trace = append(tl.trace, fmt.Sprintf("end %s self=%v", u.TurnEnd.Status, u.TurnEnd.Self))
		}
	}
}

// notices returns the notice items, warnings and the rest apart.
func (tl *turnLog) notices(t *testing.T) (warn, info []agent.Notice) {
	t.Helper()
	for _, it := range tl.items {
		if it.Type != agent.ItemNotice {
			continue
		}
		var n agent.Notice
		if err := json.Unmarshal(it.Payload, &n); err != nil {
			t.Fatal(err)
		}
		if n.Level == "warn" {
			warn = append(warn, n)
		} else {
			info = append(info, n)
		}
	}
	return warn, info
}

func agentTurnFile(name string) string { return "testdata/agentturns/" + name + ".ndjson" }

// A background task finishes after the person's turn ended; the agent runs a
// turn of its own. It is opened (with a notice that says why), its output
// appears, and its own result closes it. Nothing is left out.
func TestAgentTurnAfterBackgroundTask(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_at"}, nopWriter{})
	tl := feedTurns(t, s, loadFor(t, agentTurnFile("task-turn"), "t_at"))

	want := []string{"end completed self=false", "start " + agent.AgentTurnTask, "end completed self=true"}
	if strings.Join(tl.trace, "|") != strings.Join(want, "|") {
		t.Fatalf("turns = %v, want %v", tl.trace, want)
	}
	warn, info := tl.notices(t)
	if len(warn) != 0 {
		t.Errorf("warnings %v: nothing may be left out", warn)
	}
	if len(info) != 1 || info[0].Cause != agent.AgentTurnTask {
		t.Fatalf("notices %v, want one marking a turn begun after a background task", info)
	}
	if _, ok := tl.items[tl.starts[0].ItemID]; !ok {
		t.Error("the start's notice was not among the updates")
	}
	// the agent's own work is in the conversation, and its answer is final
	var final, cmd bool
	for _, it := range tl.items {
		switch it.Type {
		case agent.ItemAssistantMessage:
			var a agent.AssistantMessage
			_ = json.Unmarshal(it.Payload, &a)
			if a.Text == "The background build finished: build ok." && a.Final && it.Status == agent.ItemCompleted {
				final = true
			}
		case agent.ItemCommand:
			var c agent.Command
			_ = json.Unmarshal(it.Payload, &c)
			if c.Input == "tail -n 3 build.log" && it.Status == agent.ItemCompleted {
				cmd = true
			}
		}
		if it.Status == agent.ItemRunning || it.Status == agent.ItemWaiting {
			t.Errorf("item %s (%s) left %s", it.ID, it.Type, it.Status)
		}
	}
	if !final || !cmd {
		t.Errorf("the agent's own turn is missing from the conversation: final answer %v, command %v", final, cmd)
	}
	// the notice comes before the turn's first item
	notice := tl.items[tl.starts[0].ItemID]
	for _, it := range tl.items {
		if it.Type == agent.ItemCommand && strings.Contains(string(it.Payload), "tail -n 3") && it.Pos <= notice.Pos {
			t.Errorf("the turn's notice (pos %d) is not before its first item (pos %d)", notice.Pos, it.Pos)
		}
	}
	if s.turnOpen || !s.IdleOK() {
		t.Error("the session is not idle after the agent's own turn ended")
	}
}

// After a resume, the agent may run turns of its own that do nothing (a
// system/init and at once a result) ahead of the message it holds queued.
// They end nothing: the person's turn keeps running and ends with its own
// result, and nothing is noted.
func TestAgentNoOpTurnsAheadOfAMessage(t *testing.T) {
	s := newSession(agent.Thread{ID: "t_noop"}, nopWriter{})
	tl := feedTurns(t, s, loadFor(t, agentTurnFile("resume-noop"), "t_noop"))
	if len(tl.starts) != 0 {
		t.Errorf("an empty turn of the agent's opened a run: %v", tl.starts)
	}
	if len(tl.ends) != 1 || tl.ends[0].Status != agent.RunCompleted || tl.ends[0].Self {
		t.Fatalf("turn ends = %v, want only the message's, completed", tl.trace)
	}
	if warn, info := tl.notices(t); len(warn)+len(info) != 0 {
		t.Errorf("notices %v %v: an empty turn is not news", warn, info)
	}
	var final bool
	for _, it := range tl.items {
		var a agent.AssistantMessage
		if it.Type == agent.ItemAssistantMessage && json.Unmarshal(it.Payload, &a) == nil && a.Final {
			final = true
		}
	}
	if !final {
		t.Error("the message's answer was not marked final: its turn was ended early")
	}
}

// A system/init and a result of the agent's own, with no turn open: absorbed
// quietly. A result that names no message and no origin, with nothing open,
// is still left out with a warning that says what to do.
func TestStrayResults(t *testing.T) {
	t.Run("init then an empty result of the agent's own", func(t *testing.T) {
		s, _, apply := newLive(t, "t_stray")
		tl := &turnLog{items: map[string]agent.Item{}, reqs: map[string]agent.Request{}}
		tl.take(apply(agentLine(2, map[string]any{"type": "system", "subtype": "init", "session_id": "s"})))
		tl.take(apply(agentLine(3, map[string]any{"type": "result", "subtype": "success", "num_turns": 0, "origin": map[string]any{"kind": "task-notification"}})))
		if len(tl.items)+len(tl.starts)+len(tl.ends) != 0 || s.turnOpen {
			t.Errorf("items %v starts %v ends %v open %v: want nothing", tl.items, tl.starts, tl.ends, s.turnOpen)
		}
	})
	t.Run("a result that belongs to nothing", func(t *testing.T) {
		s, _, apply := newLive(t, "t_stray2")
		tl := &turnLog{items: map[string]agent.Item{}, reqs: map[string]agent.Request{}}
		tl.take(apply(resultLine(2)))
		warn, _ := tl.notices(t)
		if len(warn) != 1 || len(tl.ends) != 0 || s.turnOpen {
			t.Fatalf("warnings %v ends %v: want it left out and noted", warn, tl.ends)
		}
		if !strings.Contains(warn[0].Text, "ask the agent to repeat it") {
			t.Errorf("the warning %q does not say what to do", warn[0].Text)
		}
	})
	t.Run("subagent output while no turn runs opens none", func(t *testing.T) {
		s, _, apply := newLive(t, "t_stray3")
		apply(agentLine(2, map[string]any{"type": "system", "subtype": "init", "session_id": "s"}))
		apply(agentLine(3, map[string]any{"type": "assistant", "parent_tool_use_id": "toolu_sub", "message": map[string]any{"id": "m1", "content": []any{map[string]any{"type": "text", "text": "working"}}}}))
		if s.turnOpen {
			t.Error("a background subagent's output opened a turn")
		}
	})
}

// A message of ours handed to the agent while its own turn runs: the agent
// holds it, and its turn opens when the agent's ends, never before. The
// agent's result does not end the message's turn, nor the reverse.
func TestMessageDuringAgentTurn(t *testing.T) {
	s, _, apply := newLive(t, "t_q")
	tl := &turnLog{items: map[string]agent.Item{}, reqs: map[string]agent.Request{}}
	tl.take(apply(agentLine(2, map[string]any{"type": "system", "subtype": "task_notification", "task_id": "b1", "status": "completed"})))
	tl.take(apply(agentLine(3, map[string]any{"type": "system", "subtype": "init", "session_id": "s"})))
	tl.take(apply(agentLine(4, map[string]any{"type": "system", "subtype": "status", "status": "requesting"})))
	if !s.turnOpen || !s.turnSelf || len(tl.starts) != 1 {
		t.Fatalf("the agent's own turn did not open: %v", tl.trace)
	}
	tl.take(apply(hubLine(5, "u-1", userMsg("u-1"))))
	tl.take(apply(written(6, "u-1")))
	tl.take(apply(agentLine(7, map[string]any{"type": "command_lifecycle", "command_uuid": "u-1", "state": "queued"})))
	if !s.turnSelf {
		t.Fatal("the message took over the agent's turn")
	}
	tl.take(apply(agentLine(8, map[string]any{"type": "result", "subtype": "success", "origin": map[string]any{"kind": "task-notification"}})))
	if !s.turnOpen || s.turnSelf || s.turnUUID != "u-1" {
		t.Fatalf("after the agent's turn the message's turn must be open: open=%v self=%v uuid=%q", s.turnOpen, s.turnSelf, s.turnUUID)
	}
	tl.take(apply(agentLine(9, map[string]any{"type": "command_lifecycle", "command_uuid": "u-1", "state": "started"})))
	tl.take(apply(agentLine(10, map[string]any{"type": "system", "subtype": "init", "session_id": "s", "user_message_uuids": []string{"u-1"}})))
	tl.take(apply(resultFor(11, "u-1")))
	want := "start " + agent.AgentTurnTask + "|end completed self=true|end completed self=false"
	if got := strings.Join(tl.trace, "|"); got != want {
		t.Errorf("turns = %s, want %s", got, want)
	}
	// and an agent's init and output while our message is only logged opens
	// no turn of its own: the output may be that message's
	s2, _, apply2 := newLive(t, "t_q2")
	apply2(hubLine(2, "u-2", userMsg("u-2")))
	apply2(agentLine(3, map[string]any{"type": "system", "subtype": "init", "session_id": "s"}))
	if ups := apply2(agentLine(4, map[string]any{"type": "system", "subtype": "status", "status": "requesting"})); s2.turnOpen || len(ups) != 0 {
		t.Errorf("a logged message's output was taken for the agent's own turn: open=%v %v", s2.turnOpen, ups)
	}
}

// Stop works on a turn the agent began: the interrupt is tied to that turn,
// its result ends it interrupted, and its open request is closed.
func TestStopAgentTurn(t *testing.T) {
	c := &capture{}
	s := newSession(agent.Thread{ID: "t_stop"}, c)
	tl := feedTurns(t, s, loadFor(t, agentTurnFile("task-turn-stop"), "t_stop"))
	want := []string{"end completed self=false", "start " + agent.AgentTurnTask, "end interrupted self=true"}
	if strings.Join(tl.trace, "|") != strings.Join(want, "|") {
		t.Fatalf("turns = %v, want %v", tl.trace, want)
	}
	if len(tl.reqs) != 1 {
		t.Fatalf("requests %v, want the agent turn's one", tl.reqs)
	}
	for _, r := range tl.reqs {
		if r.Status != agent.ReqCancelled {
			t.Errorf("request left %s", r.Status)
		}
	}
	if !s.IdleOK() {
		t.Error("not idle after the stopped turn")
	}
}

// Replaying the same log, whole or to any line in the middle of the agent's
// own turn and then on, gives the same conversation: the turn's ids and
// positions come from the log alone.
func TestAgentTurnReplaysTheSame(t *testing.T) {
	for _, name := range []string{"task-turn", "task-turn-approval", "task-turn-stop", "resume-noop"} {
		lines := loadFor(t, agentTurnFile(name), "t_rep")
		a, _ := json.Marshal(replay(t, lines))
		b, _ := json.Marshal(replay(t, lines))
		if string(a) != string(b) {
			t.Errorf("%s: two replays differ", name)
		}
		whole := feedTurns(t, newSession(agent.Thread{ID: "t_rep"}, nopWriter{}), lines)
		for cut := 1; cut < len(lines); cut++ {
			// what was committed before a restart at the cut, then a new
			// session that replays the log to the cut (its output is
			// discarded, as the thread manager discards it) and goes on
			first := feedTurns(t, newSession(agent.Thread{ID: "t_rep"}, nopWriter{}), lines[:cut])
			s := newSession(agent.Thread{ID: "t_rep"}, nopWriter{})
			feedTurns(t, s, lines[:cut])
			rest := feedTurns(t, s, lines[cut:])
			for id, it := range rest.items {
				first.items[id] = it
			}
			first.trace = append(first.trace, rest.trace...)
			ga, _ := json.Marshal(first.items)
			gb, _ := json.Marshal(whole.items)
			if string(ga) != string(gb) || strings.Join(first.trace, "|") != strings.Join(whole.trace, "|") {
				t.Errorf("%s: cut at line %d gives another conversation", name, cut)
			}
		}
	}
}
