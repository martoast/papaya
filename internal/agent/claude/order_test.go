package claude

import (
	"encoding/json"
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

// resultFor is a result that names the message whose turn it ends, as the
// real agent's results do.
func resultFor(seq int64, uuid string) runner.Line {
	return agentLine(seq, map[string]any{"type": "result", "subtype": "success", "is_error": false, "result": "done", "user_message_uuid": uuid})
}

// The runner logs in causal order. If a log ever does not, the adapter must
// still converge: no turn ended before it was opened and then reopened, no
// request closed as cancelled that the agent had seen answered, no steer lost.
func TestOutOfOrderLogConverges(t *testing.T) {
	t.Run("a result before the turn's written record", func(t *testing.T) {
		s, _, apply := newLive(t, "t_ord")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		w.take(apply(agentLine(3, map[string]any{"type": "command_lifecycle", "command_uuid": "u-1", "state": "started"})))
		w.take(apply(agentLine(4, map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "content": []any{map[string]any{"type": "text", "text": "hi"}}}})))
		w.take(apply(resultFor(5, "u-1")))
		w.take(apply(written(6, "u-1"))) // late
		if len(w.ends) != 1 || w.ends[0] != agent.RunCompleted {
			t.Fatalf("turn ends = %v, want exactly one completed", w.ends)
		}
		if s.turnOpen || !s.IdleOK() {
			t.Error("the late written record reopened the turn")
		}
		// the next turn is a normal one
		w.take(apply(hubLine(7, "u-2", userMsg("u-2"))))
		w.take(apply(written(8, "u-2")))
		w.take(apply(resultLine(9)))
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

// What is NOT proof. A turn that ends while an answer is only logged does not
// make that answer delivered; output that names no message opens no turn; a
// result that cannot be placed is left out, not applied.
func TestOutOfOrderLogInfersNothing(t *testing.T) {
	t.Run("a logged-only answer and a terminal result", func(t *testing.T) {
		s, c, apply := newLive(t, "t_neg")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
		w.take(apply(written(3, "u-1")))
		w.take(apply(agentLine(4, map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": "toolu_1", "input": map[string]any{"command": "x"}}})))
		var id string
		for k := range w.reqs {
			id = k
		}
		if err := s.Respond(id, testProc, agent.Response{Decision: agent.DecideAllow}); err != nil {
			t.Fatal(err)
		}
		wr := c.take(t)
		w.take(apply(hubLine(5, wr.ID, wr.Line))) // logged, never written
		w.take(apply(resultFor(6, "u-1")))        // the turn ends some other way
		if got := w.reqs[id].Status; got != agent.ReqCancelled {
			t.Errorf("request ended %s; a turn ending is not proof the answer arrived, want cancelled", got)
		}
		if _, still := s.intents[wr.ID]; !still {
			t.Error("the undelivered answer was consumed as if delivered")
		}
		// a late written record for it resolves nothing
		w.take(apply(written(7, wr.ID)))
		if got := w.reqs[id].Status; got != agent.ReqCancelled {
			t.Errorf("a late written record changed the closed request to %s", got)
		}
	})
	t.Run("output that names no message opens no turn", func(t *testing.T) {
		s, _, apply := newLive(t, "t_neg2")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1")))) // logged only
		w.take(apply(agentLine(3, map[string]any{"type": "assistant", "message": map[string]any{"id": "m1", "content": []any{map[string]any{"type": "text", "text": "hi"}}}})))
		if s.turnOpen {
			t.Error("uncorrelated output opened a turn")
		}
		if _, still := s.intents["u-1"]; !still {
			t.Error("uncorrelated output consumed the message intent")
		}
	})
	t.Run("a result that cannot be placed is left out", func(t *testing.T) {
		s, _, apply := newLive(t, "t_neg3")
		w := newWorld()
		w.take(apply(hubLine(2, "u-1", userMsg("u-1")))) // logged only
		ups := apply(resultLine(3))                      // names no message
		w.take(ups)
		if len(w.ends) != 0 || s.turnOpen {
			t.Errorf("an unplaceable result was applied: ends=%v open=%v", w.ends, s.turnOpen)
		}
		noted := false
		for _, u := range ups {
			if u.Item != nil && u.Item.Type == agent.ItemNotice {
				noted = true
			}
		}
		if !noted {
			t.Error("the left-out line was not noted")
		}
		// the turn then opens and ends normally
		w.take(apply(written(4, "u-1")))
		w.take(apply(resultFor(5, "u-1")))
		if len(w.ends) != 1 || s.turnOpen {
			t.Errorf("after delivery the turn must run once: ends=%v open=%v", w.ends, s.turnOpen)
		}
	})
}

// Records without an identity, or with a conflicting one, change nothing, and
// a new process never inherits the state of one whose exit was not seen.
func TestProcessIdentityFailsClosed(t *testing.T) {
	s, _, apply := newLive(t, "t_ident")
	apply(hubLine(2, "u-1", userMsg("u-1")))
	apply(written(3, "u-1"))
	ups := apply(agentLine(4, map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": "toolu_1", "input": map[string]any{"command": "x"}}}))
	var id string
	for _, u := range ups {
		if u.Request != nil {
			id = u.Request.ID
		}
	}
	anon := func(l runner.Line) runner.Line { l.Proc = ""; return l }
	ev := func(seq int64, e runner.Event, envelope string) runner.Line {
		l := runnerEvent(seq, e)
		l.Proc = envelope
		return l
	}
	ignored := map[string]runner.Line{
		"an agent line with no process":           anon(resultFor(10, "u-1")),
		"a hub line with no process":              anon(hubLine(11, "x", userMsg("x"))),
		"an exit that names no process":           ev(12, runner.Event{Event: runner.EventExit, Reason: "exit"}, ""),
		"an exit whose envelope disagrees":        ev(13, runner.Event{Event: runner.EventExit, Proc: testProc}, "run7.7"),
		"a written record that names no process":  ev(14, runner.Event{Event: runner.EventWritten, ID: "u-1"}, ""),
		"a start that names no process":           ev(15, runner.Event{Event: runner.EventStart}, ""),
		"a start whose envelope disagrees":        ev(16, runner.Event{Event: runner.EventStart, Proc: "run8.1"}, testProc),
		"a repeated start of the running process": ev(17, runner.Event{Event: runner.EventStart, Proc: testProc}, testProc),
	}
	for name, l := range ignored {
		if ups := apply(l); len(ups) != 0 {
			t.Errorf("%s produced %+v", name, ups)
		}
		if s.proc != testProc || !s.turnOpen || s.byID[id] == nil {
			t.Fatalf("%s changed the running process's state", name)
		}
	}
	// a new process starts while the old one's exit was never recorded
	w := newWorld()
	w.take(apply(runnerEvent(20, runner.Event{Event: runner.EventStart, Proc: "run2.1"})))
	if s.proc != "run2.1" || s.turnOpen || len(s.requests)+len(s.byID)+len(s.reqInput)+len(s.intents)+len(s.pending) != 0 {
		t.Fatal("the new process inherited state from the old one")
	}
	if len(w.ends) != 1 || w.ends[0] != agent.RunFailed || w.reqs[id].Status != agent.ReqCancelled {
		t.Errorf("the old process's turn and request were not settled: ends=%v request=%s", w.ends, w.reqs[id].Status)
	}
	if err := s.Respond(id, testProc, agent.Response{Decision: agent.DecideAllow}); !errors.Is(err, ErrNoOpenRequest) {
		t.Errorf("a request of the old process can still be answered: %v", err)
	}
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

// A different request under a request id that is still open is a protocol
// violation the hub cannot repair: the agent matches answers by that id. The
// process is retired: every open request is closed, the violation is reported
// as fatal, and no answer is written to that process again, for any request.
func TestConflictingLiveRequestIDRetiresTheProcess(t *testing.T) {
	req := func(native, cmd, tool string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": native, "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": tool, "input": map[string]any{"command": cmd}}}
	}
	s, c, apply := newLive(t, "t_dup")
	w := newWorld()
	w.take(apply(hubLine(2, "u-1", userMsg("u-1"))))
	w.take(apply(written(3, "u-1")))
	w.take(apply(agentLine(4, req("c1", "ls", "toolu_1"))))
	w.take(apply(agentLine(5, req("c2", "pwd", "toolu_9")))) // an unrelated open request
	var first, other string
	for k, r := range w.reqs {
		var a agent.Approval
		_ = json.Unmarshal(r.Payload, &a)
		if a.Detail == "ls" {
			first = k
		} else {
			other = k
		}
	}
	// the identical request again changes nothing
	if ups := apply(agentLine(6, req("c1", "ls", "toolu_1"))); len(ups) != 0 {
		t.Fatalf("an identical repeat produced %+v", ups)
	}
	if s.retired != "" || len(s.byID) != 2 {
		t.Fatal("an identical repeat was treated as a violation")
	}
	// an answer to the first is on its way when the id is reused
	if err := s.Respond(first, testProc, agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatal(err)
	}
	queued := c.take(t)
	w.take(apply(hubLine(7, queued.ID, queued.Line)))

	ups := apply(agentLine(8, req("c1", "rm -rf build", "toolu_2")))
	w.take(ups)
	var fatal *agent.FatalOutcome
	errorShown := false
	for _, u := range ups {
		if u.Fatal != nil {
			fatal = u.Fatal
		}
		if u.Item != nil && u.Item.Type == agent.ItemError {
			errorShown = true
		}
		if u.Request != nil && u.Request.Status == agent.ReqPending {
			t.Errorf("the conflicting request was accepted as pending: %s", u.Request.ID)
		}
	}
	if fatal == nil || fatal.Proc != testProc || fatal.Reason == "" || !errorShown {
		t.Fatalf("the violation must be reported as fatal for the process and shown: %+v", ups)
	}
	if w.reqs[first].Status != agent.ReqCancelled || w.reqs[other].Status != agent.ReqCancelled {
		t.Errorf("every open request of the process must be closed: first=%s other=%s", w.reqs[first].Status, w.reqs[other].Status)
	}
	if len(s.requests)+len(s.byID)+len(s.reqInput) != 0 {
		t.Error("requests left open after the violation")
	}
	// no answer is written to this process again, for any request
	for _, id := range []string{first, other} {
		for _, d := range []string{agent.DecideAllow, agent.DecideDeny} {
			if err := s.Respond(id, testProc, agent.Response{Decision: d}); !errors.Is(err, ErrProcessRetired) {
				t.Errorf("Respond after the violation = %v, want ErrProcessRetired", err)
			}
		}
	}
	// the answer that was already logged resolves nothing when written
	w.take(apply(written(9, queued.ID)))
	if w.reqs[first].Status != agent.ReqCancelled {
		t.Errorf("the crossing answer changed the closed request to %s", w.reqs[first].Status)
	}
	// later requests of the retired process are not accepted either
	if ups := apply(agentLine(10, req("c3", "id", "toolu_3"))); len(ups) != 0 {
		t.Errorf("a retired process had a new request accepted: %+v", ups)
	}
	if len(c.writes) != 0 {
		t.Fatalf("%d lines were written to a retired process", len(c.writes))
	}
	// a new process starts clean
	apply(runnerEvent(11, runner.Event{Event: runner.EventExit, Proc: testProc, Reason: "killed"}))
	apply(runnerEvent(12, runner.Event{Event: runner.EventStart, Proc: "run2.1"}))
	l := agentLine(13, req("c1", "ls", "toolu_4"))
	l.Proc = "run2.1"
	var fresh string
	for _, u := range apply(l) {
		if u.Request != nil && u.Request.Status == agent.ReqPending {
			fresh = u.Request.ID
		}
	}
	if fresh == "" {
		t.Fatal("the new process cannot ask for approval")
	}
	if err := s.Respond(fresh, "run2.1", agent.Response{Decision: agent.DecideAllow}); err != nil {
		t.Fatalf("the new process cannot be answered: %v", err)
	}
	c.take(t)
}

// The same log replayed reaches the same state: retired, nothing open.
func TestViolationReplaysTheSame(t *testing.T) {
	req := func(cmd, tool string) map[string]any {
		return map[string]any{"type": "control_request", "request_id": "c1", "request": map[string]any{"subtype": "can_use_tool", "tool_name": "Bash", "tool_use_id": tool, "input": map[string]any{"command": cmd}}}
	}
	log := []runner.Line{
		runnerEvent(1, runner.Event{Event: runner.EventStart, Proc: testProc}),
		hubLine(2, "u-1", userMsg("u-1")), written(3, "u-1"),
		agentLine(4, req("ls", "toolu_1")),
		agentLine(5, req("rm -rf build", "toolu_2")),
	}
	run := func() (*session, int) {
		s := newSession(agent.Thread{ID: "t_rep"}, nopWriter{})
		fatals := 0
		for _, l := range log {
			for _, u := range mustApply(t, s, l) {
				if u.Fatal != nil {
					fatals++
				}
			}
		}
		return s, fatals
	}
	a, fa := run()
	b, fb := run()
	if fa != 1 || fb != 1 || a.retired == "" || a.retired != b.retired || len(a.byID)+len(b.byID) != 0 {
		t.Errorf("replays differ or are not retired: fatals %d/%d, retired %q/%q", fa, fb, a.retired, b.retired)
	}
}

func mustApply(t *testing.T, s *session, l runner.Line) []agent.Update {
	t.Helper()
	ups, err := s.Apply(l)
	if err != nil {
		t.Fatal(err)
	}
	return ups
}
