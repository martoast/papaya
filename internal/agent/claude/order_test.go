package claude

import (
	"errors"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

type world struct {
	items map[string]agent.Item
	reqs  map[string]agent.Request
	ends  []agent.RunStatus
	steer []string
}

func newWorld() *world {
	return &world{items: map[string]agent.Item{}, reqs: map[string]agent.Request{}}
}

func (w *world) take(ups []agent.Update) {
	for _, u := range ups {
		switch {
		case u.Item != nil:
			w.items[u.Item.ID] = *u.Item
		case u.Request != nil:
			w.reqs[u.Request.ID] = *u.Request
		case u.RequestCancelled != "":
			r := w.reqs[u.RequestCancelled]
			r.Status = agent.ReqCancelled
			w.reqs[u.RequestCancelled] = r
		case u.TurnEnd != nil:
			w.ends = append(w.ends, u.TurnEnd.Status)
		case u.Steer != nil:
			w.steer = append(w.steer, u.Steer.MessageID+":"+u.Steer.State)
		}
	}
}

func userMsg(id string) map[string]any {
	return map[string]any{"type": "user", "uuid": id, "message": map[string]any{"role": "user", "content": "go"}}
}

func resultLine(seq int64) runner.Line {
	return agentLine(seq, map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "done"})
}

// The runner logs in causal order. If a log ever does not, the adapter must
// still converge: no turn ended before it was opened and then reopened, no
// request closed as cancelled that the agent had seen answered, no steer lost.
func TestOutOfOrderLogConverges(t *testing.T) {
	t.Run("a result before the turn's written record", func(t *testing.T) {
		s, _, apply := newLive(t, "t_ord")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		w.take(apply(agentLine(3, map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "content": []any{map[string]any{"type": "text", "text": "hi"}}}})))
		w.take(apply(resultLine(4)))
		w.take(apply(written(5, "u-1"))) // late
		if len(w.ends) != 1 || w.ends[0] != agent.RunCompleted {
			t.Fatalf("turn ends = %v, want exactly one completed", w.ends)
		}
		if s.turnOpen || !s.IdleOK() {
			t.Error("the late written record reopened the turn")
		}
		// the next turn is a normal one
		w.take(apply(hubLine(6, "u-2", userMsg("u-2"))))
		w.take(apply(written(7, "u-2")))
		w.take(apply(resultLine(8)))
		if len(w.ends) != 2 {
			t.Errorf("turn ends = %v after a second turn", w.ends)
		}
	})
	t.Run("a question completed before its answer's written record", func(t *testing.T) {
		s, c, apply := newLive(t, "t_ord2")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		w.take(apply(written(3, "u-1")))
		w.take(apply(agentLine(4, map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "tool_use_id": "toolu_q", "input": map[string]any{"questions": []any{map[string]any{"question": "Which?", "options": []any{map[string]any{"label": "A"}}}}}}})))
		var id string
		for k := range w.reqs {
			id = k
		}
		if err := s.Respond(id, testProc, agent.Response{Answers: map[string]string{"Which?": "A"}}); err != nil {
			t.Fatal(err)
		}
		wr := c.take(t)
		w.take(apply(hubLine(5, wr.ID, wr.Line)))
		// the agent carries on before the runner's record appears
		w.take(apply(agentLine(6, map[string]any{"type": "user", "message": map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "toolu_q", "content": "answered"}}}})))
		w.take(apply(resultLine(7)))
		w.take(apply(written(8, wr.ID))) // late
		if got := w.reqs[id].Status; got != agent.ReqResolved {
			t.Errorf("request ended %s, want resolved: the agent had its answer", got)
		}
		for _, it := range w.items {
			if it.Type == agent.ItemQuestion && it.Status != agent.ItemCompleted {
				t.Errorf("question item ended %s", it.Status)
			}
		}
		if len(w.ends) != 1 || w.ends[0] != agent.RunCompleted {
			t.Errorf("turn ends = %v", w.ends)
		}
		if len(s.requests)+len(s.byID)+len(s.reqInput)+len(s.intents) != 0 {
			t.Error("state left behind")
		}
	})
	t.Run("a steer receipt before the steer's written record", func(t *testing.T) {
		s, _, apply := newLive(t, "t_ord3")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		w.take(apply(written(3, "u-1")))
		st := userMsg("u-s")
		st["priority"] = "next"
		w.take(apply(hubLine(4, "u-s", st)))
		w.take(apply(agentLine(5, map[string]any{"type": "command_lifecycle", "command_uuid": "u-s", "state": "started"})))
		w.take(apply(written(6, "u-s"))) // late
		w.take(apply(resultLine(7)))
		if len(w.steer) != 1 || w.steer[0] != "u-s:"+agent.SteerDelivered {
			t.Errorf("steer updates = %v, want one delivered", w.steer)
		}
		if len(s.steers) != 0 || len(w.ends) != 1 {
			t.Errorf("left steers %v, ends %v", s.steers, w.ends)
		}
	})
}

// Records of a process that has been replaced change nothing.
func TestStaleProcessRecordsAreIgnored(t *testing.T) {
	s, c, apply := newLive(t, "t_stale_proc")
	old := testProc
	const cur = "run2.1"
	// the old process had a turn open with an unanswered interrupt intent
	apply(hubLine(2, "u-old", userMsg("u-old")))
	apply(written(3, "u-old"))
	apply(runnerEvent(4, runner.Event{Event: runner.EventExit, Proc: old, Reason: "killed"}))
	apply(runnerEvent(5, runner.Event{Event: runner.EventStart, Proc: cur}))
	on := func(l runner.Line, proc string) runner.Line { l.Proc = proc; return l }

	// the replacement opens a turn and asks permission
	apply(on(hubLine(6, "u-new", userMsg("u-new")), cur))
	apply(runnerEvent(7, runner.Event{Event: runner.EventWritten, ID: "u-new", Proc: cur}))
	ups := apply(on(agentLine(8, map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": "toolu_n", "input": map[string]any{"command": "x"}}}), cur))
	var id string
	for _, u := range ups {
		if u.Request != nil {
			id = u.Request.ID
		}
	}
	if id == "" || !s.turnOpen {
		t.Fatal("setup: no pending request in an open turn")
	}
	stale := map[string]runner.Line{
		"agent result":   on(resultLine(20), old),
		"agent cancel":   on(agentLine(21, map[string]any{"type": "control_cancel_request", "request_id": "c1"}), old),
		"hub intent":     on(hubLine(22, "resp:"+id, map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": "c1", "response": map[string]any{"behavior": "allow"}}}), old),
		"written":        runnerEvent(23, runner.Event{Event: runner.EventWritten, ID: "resp:" + id, Proc: old}),
		"write failed":   runnerEvent(24, runner.Event{Event: runner.EventWriteFailed, ID: "u-new", Proc: old}),
		"exit":           runnerEvent(25, runner.Event{Event: runner.EventExit, Proc: old, Reason: "exit", Code: 1}),
		"another's exit": runnerEvent(26, runner.Event{Event: runner.EventExit, Proc: "run9.9", Reason: "exit"}),
	}
	for name, l := range stale {
		if ups := apply(l); len(ups) != 0 {
			t.Errorf("stale %s produced updates: %+v", name, ups)
		}
		if !s.turnOpen || s.proc != cur || s.byID[id] == nil || s.byID[id].Status != agent.ReqPending {
			t.Fatalf("stale %s changed the running process's state", name)
		}
	}
	// and the running process still works
	if err := s.Respond(id, cur, agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatalf("the live request can no longer be answered: %v", err)
	}
	c.take(t)
}

// Two live requests under one native id: what a stored request asks never
// changes, and a decision for the first can never be written for the second.
func TestDuplicateLiveRequestID(t *testing.T) {
	req := func(cmd, tool string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": tool, "input": map[string]any{"command": cmd}}}
	}
	s, c, apply := newLive(t, "t_dup")
	w := newWorld()
	w.take(apply(agentLine(2, req("ls", "toolu_1"))))
	var first string
	for k := range w.reqs {
		first = k
	}
	// the identical request again: nothing new
	if ups := apply(agentLine(3, req("ls", "toolu_1"))); len(ups) != 0 {
		t.Fatalf("an identical repeat produced %+v", ups)
	}
	if len(s.byID) != 1 {
		t.Fatal("an identical repeat created a second request")
	}
	// a different request under the same live id
	w.take(apply(agentLine(4, req("rm -rf build", "toolu_2"))))
	var second string
	for k, r := range w.reqs {
		if k != first && r.Status == agent.ReqPending {
			second = k
		}
	}
	if second == "" || w.reqs[first].Status != agent.ReqCancelled {
		t.Fatalf("the conflicting repeat must close the first and open a second: %+v", w.reqs)
	}
	if err := s.Respond(first, testProc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
		t.Errorf("the decision for the first request was accepted: %v", err)
	}
	if len(c.writes) != 0 {
		t.Fatalf("approving the first request wrote %d lines", len(c.writes))
	}
	if err := s.Respond(second, testProc, agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatal(err)
	}
	wr := c.take(t)
	in, _ := dig(wr.Line, "response", "response", "updatedInput").(map[string]any)
	if in["command"] != "rm -rf build" || dig(wr.Line, "response", "response", "toolUseID") != "toolu_2" || wr.ID != "resp:"+second {
		t.Errorf("the answer to the second request carries the wrong action: %v", wr.Line)
	}
}
