package threads

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
)

// noSteer is Claude's adapter claiming it cannot steer (as Codex and Gemini).
type noSteer struct{ claude.Adapter }

func (noSteer) Capabilities() agent.Caps {
	c := claude.Adapter{}.Capabilities()
	c.Steer = false
	return c
}

// steerHoldAgent answers like echoAgent, except a message containing HOLD
// starts a turn that goes on.
func steerHoldAgent() scriptFunc {
	echo := echoAgent()
	return func(line json.RawMessage) []json.RawMessage {
		var m struct{ Type, UUID string }
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && strings.Contains(string(line), "HOLD") {
			return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
		}
		if m.Type == "user" && strings.Contains(string(line), "from-agent") {
			return nil // read mid-turn
		}
		return echo(line)
	}
}

func agentCallerOf(mode string) agent.Caller {
	c := alice
	c.AgentOf, c.AgentName, c.AgentMode = "t-sender", "Helper", mode
	return c
}

// An agent's steer to a busy chat: joins the turn when the kind can steer
// and the turn runs no higher than auto (every agent's message runs at
// auto); queues otherwise (an agent kind that cannot steer, a held person
// turn).
func TestAgentSteerJoinsOrQueues(t *testing.T) {
	for _, c := range []struct {
		name    string
		kind    agent.Adapter
		mode    string
		hold    bool
		steered bool
	}{
		{"claude, same mode", nil, agent.ModeAuto, false, true},
		{"cannot steer", noSteer{}, agent.ModeAuto, false, false},
		{"agent in a lower mode: its message runs at auto", nil, agent.ModeSupervised, false, true},
		{"person turn held", nil, agent.ModeAuto, true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t)
			if c.kind != nil {
				h.adapters = map[string]agent.Adapter{agent.KindClaude: c.kind}
				h.m.Close()
				h.m = h.newManager()
			}
			th := h.create(steerHoldAgent())
			mode := agent.ModeAuto
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &mode})
			first := h.send(th.ID, "HOLD work")
			waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
			if c.hold {
				release, ok := h.m.HoldPersonTurn(bg, th.ID, first.RunID)
				if !ok {
					t.Fatal("no hold on the person's turn")
				}
				defer release()
			}
			ack := h.do(agentCallerOf(c.mode), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
			if !ack.OK {
				t.Fatalf("refused: %+v", ack)
			}
			if got := ack.RunID == first.RunID; got != c.steered {
				t.Fatalf("steered=%v, want %v (ack %+v)", got, c.steered, ack)
			}
			if c.steered {
				if _, ok := h.m.HoldPersonTurn(bg, th.ID, first.RunID); ok {
					t.Fatal("a turn an agent's message joined still holds the person's authority")
				}
			}
		})
	}
}

// A person's raise accepted but not confirmed by the agent yet counts as in
// force; an agent's message runs at auto whatever its sender's mode, so it
// joins a turn raised to auto.
func TestAgentSteerCountsAPendingRaise(t *testing.T) {
	h := newHarness(t)
	hold := steerHoldAgent()
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		if strings.Contains(string(line), "set_permission_mode") {
			return nil // the agent has not confirmed the raise yet
		}
		return hold(line)
	}))
	sup := agent.ModeSupervised
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &sup})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running on a live process", func() bool {
		t2 := h.thread(th.ID)
		return t2.ActiveRunID == first.RunID && t2.RunnerProc != ""
	})
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	if p := h.thread(th.ID).PermMode; p != agent.ModeSupervised {
		t.Fatalf("the raise is not pending: the setting is %s already", p)
	}
	ack := h.do(agentCallerOf(agent.ModeSupervised), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
	if !ack.OK {
		t.Fatalf("refused: %+v", ack)
	}
	if ack.RunID != first.RunID {
		t.Fatal("an agent's message (auto) did not join a turn raised to auto")
	}
}

// CallerMode is the mode the thread's active run executes at, from its
// actor; supervised with no active run.
func TestCallerModeIsTheActiveRunsMode(t *testing.T) {
	h := newHarness(t)
	th := h.create(steerHoldAgent())
	if mode := h.m.CallerMode(bg, th.ID, ""); mode != agent.ModeSupervised {
		t.Fatalf("idle: %q", mode)
	}
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	if mode := h.m.CallerMode(bg, th.ID, first.RunID); mode != agent.ModeAuto {
		t.Fatalf("running: %q", mode)
	}
}

// A call delayed from a supervised run, arriving while a later auto run is
// active, gets supervised, not the later run's mode (Sol on 5d7d791).
func TestCallerModeOfADelayedCallFromAnEarlierRun(t *testing.T) {
	h := newHarness(t)
	th := h.create(steerHoldAgent())
	sup := agent.ModeSupervised
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &sup})
	first := h.send(th.ID, "hello") // a supervised run that ends
	waitFor(t, "the first run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	waitFor(t, "the raise confirmed", func() bool { return h.thread(th.ID).PermMode == agent.ModeAuto })
	second := h.send(th.ID, "HOLD work")
	waitFor(t, "the auto run active", func() bool { return h.thread(th.ID).ActiveRunID == second.RunID })
	if mode := h.m.CallerMode(bg, th.ID, first.RunID); mode != agent.ModeSupervised {
		t.Fatalf("a delayed call from the supervised run lends %q", mode)
	}
	if mode := h.m.CallerMode(bg, th.ID, second.RunID); mode != agent.ModeAuto {
		t.Fatalf("the active run lends %q", mode)
	}
}

// A hold is given only while the exact run is active: none once it ended
// (the accepted lifetime: an action admitted before is not undone).
func TestHoldPersonTurnOnlyWhileTheRunIsActive(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	a := h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	if _, ok := h.m.HoldPersonTurn(bg, th.ID, a.RunID); ok {
		t.Fatal("a hold on a run that ended")
	}
}

// refusingAdapter is Claude's adapter whose session also reads a test line,
// {"type":"steer_refused","id":<message id>}, as the agent refusing that
// steer (as Codex's turn/steer can).
type refusingAdapter struct{ claude.Adapter }

func (refusingAdapter) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return &refusingSession{Session: claude.Adapter{}.NewSession(t, w)}
}

type refusingSession struct{ agent.Session }

func (s *refusingSession) Apply(line runner.Line) ([]agent.Update, error) {
	var m struct{ Type, ID string }
	if line.Src == runner.SrcAgent && json.Unmarshal(line.Line, &m) == nil && m.Type == "steer_refused" {
		return []agent.Update{{Steer: &agent.SteerUpdate{MessageID: m.ID, State: agent.SteerRefused}}}, nil
	}
	return s.Session.Apply(line)
}

// A steer the agent refuses becomes exactly one next run, started without
// further input, with its sender's authorisation, whether the refusal comes
// before or after the turn ends (Sol on a3d0930).
func TestRefusedSteerBecomesTheNextRun(t *testing.T) {
	for _, after := range []bool{false, true} {
		name := "refused, then the turn ends"
		if after {
			name = "the turn ends, then refused"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.adapters = map[string]agent.Adapter{agent.KindClaude: refusingAdapter{}}
			h.m.Close()
			h.m = h.newManager()
			echo := echoAgent()
			held := ""
			th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
				var m struct{ Type, UUID string }
				_ = json.Unmarshal(line, &m)
				switch {
				case m.Type == "user" && strings.Contains(string(line), "HOLD"):
					held = m.UUID
					return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
				case m.Type == "user" && strings.Contains(string(line), "from-agent") && held != "":
					refuse := jsonLine(map[string]any{"type": "steer_refused", "id": m.UUID})
					end := jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": held})
					held = ""
					if after {
						return []json.RawMessage{end, refuse}
					}
					return []json.RawMessage{refuse, end}
				}
				return echo(line)
			}))
			auto := agent.ModeAuto
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
			first := h.send(th.ID, "HOLD work")
			waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
			ack := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
			if !ack.OK || ack.RunID != first.RunID {
				t.Fatalf("not steered: %+v", ack)
			}
			waitFor(t, "the refused steer run as the next turn and completed", func() bool {
				n := 0
				done := false
				for _, r := range h.runs(th.ID) {
					if r.Origin == agent.OriginAgent {
						n++
						done = r.Status == agent.RunCompleted
					}
				}
				return n == 1 && done
			})
			n := 0
			for _, r := range h.runs(th.ID) {
				if r.Origin == agent.OriginAgent {
					n++
					if r.Decider.Authority == "" {
						t.Fatalf("the fallback run lost its authorisation: %+v", r.Decider)
					}
				}
			}
			if n != 1 {
				t.Fatalf("%d fallback runs", n)
			}
		})
	}
}

// A kind that cannot take a message mid-turn has its running turn
// interrupted for an agent's message, which runs next and is told to carry
// on afterwards (Alex, 2026-12-08: Gemini).
func TestAgentMessageInterruptsAKindThatCannotSteer(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: noSteer{}}
	h.m.Close()
	h.m = h.newManager()
	echo := echoAgent()
	held := ""
	var got []string
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string
			UUID      string
			RequestID string `json:"request_id"`
			Request   struct{ Subtype string }
		}
		_ = json.Unmarshal(line, &m)
		switch {
		case m.Type == "user" && strings.Contains(string(line), "HOLD"):
			held = m.UUID
			return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
		case m.Type == "control_request" && m.Request.Subtype == "interrupt" && held != "":
			uuid := held
			held = ""
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "interrupted", "user_message_uuid": uuid}),
			}
		case m.Type == "user":
			got = append(got, string(line))
		}
		return echo(line)
	}))
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	ack := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
	if !ack.OK || !ack.Interrupting || ack.RunID == first.RunID {
		t.Fatalf("not interrupting: %+v", ack)
	}
	waitFor(t, "the agent's message run completed", func() bool {
		r, err := h.st.GetRun(bg, ack.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	found := false
	for _, l := range got {
		if strings.Contains(l, "from-agent: news") {
			found = strings.Contains(l, "some earlier work was stopped")
		}
	}
	if !found {
		t.Fatalf("the agent was not told it was interrupted for it: %v", got)
	}
}

// interruptibleAgent holds a HOLD turn; an interrupt ends it as stopped,
// unless finishFirst, when the turn ends normally first (the stop then finds
// nothing). It records the user lines it gets and counts interrupts.
func interruptibleAgent(finishFirst bool, got *[]string, interrupts *int) scriptFunc {
	return interruptibleAgentHeld(finishFirst, false, got, interrupts)
}

// interruptibleAgentHeld is interruptibleAgent; with holdEnd the stopped
// turn's end is not sent (the test emits it).
func interruptibleAgentHeld(finishFirst, holdEnd bool, got *[]string, interrupts *int) scriptFunc {
	echo := echoAgent()
	held := ""
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string
			UUID      string
			RequestID string `json:"request_id"`
			Request   struct{ Subtype string }
		}
		_ = json.Unmarshal(line, &m)
		switch {
		case m.Type == "user" && strings.Contains(string(line), "HOLD"):
			held = m.UUID
			return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
		case m.Type == "control_request" && m.Request.Subtype == "interrupt":
			*interrupts++
			ok := jsonLine(map[string]any{"type": "control_response", "response": map[string]any{"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}})
			if held == "" || holdEnd {
				return []json.RawMessage{ok}
			}
			uuid := held
			held = ""
			if finishFirst {
				// the turn ended on its own just before the stop arrived
				return []json.RawMessage{jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "x", "user_message_uuid": uuid}), ok}
			}
			return []json.RawMessage{ok, jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "x", "user_message_uuid": uuid})}
		case m.Type == "user":
			*got = append(*got, string(line))
		}
		return echo(line)
	}
}

// Two urgent messages to one running turn: one stop for that run, and both
// messages run after it (Sol on 0131fe5).
func TestUrgentMessagesSendOneStopPerRun(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: noSteer{}}
	h.m.Close()
	h.m = h.newManager()
	var got []string
	interrupts := 0
	h.r.mu.Lock()
	h.r.mu.Unlock()
	th := h.create(interruptibleAgentHeld(false, true, &got, &interrupts))
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	a1 := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: one", Mode: agent.SendSteer})
	a2 := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: two", Mode: agent.SendSteer})
	if !a1.Interrupting || !a2.Interrupting {
		t.Fatalf("not interrupting: %+v %+v", a1, a2)
	}
	if h.thread(th.ID).ActiveRunID != first.RunID {
		t.Fatal("the first run ended before the second message")
	}
	// Both messages target the first run; once its stop reached the agent,
	// it ends, stopped.
	waitFor(t, "the stop answered", func() bool {
		stop := false
		for _, l := range h.r.logOf(th.ID) {
			if l.Src == runner.SrcHub && strings.Contains(string(l.Line), `"interrupt"`) {
				stop = true
			}
			if stop && l.Src == runner.SrcAgent && strings.Contains(string(l.Line), `"control_response"`) {
				return true
			}
		}
		return false
	})
	h.r.emit(th.ID, jsonLine(map[string]any{"type": "result", "subtype": "error_during_execution", "is_error": true, "result": "x", "user_message_uuid": msgOfItem(th.ID, first.ItemID)}))
	defer func() {
		if t.Failed() {
			for _, r := range h.runs(th.ID) {
				t.Logf("run %s %s %s item=%s", r.ID, r.Origin, r.Status, r.UserItemID)
			}
			t.Logf("first item %s thread status %s", first.ItemID, h.thread(th.ID).Status)
			for _, l := range h.r.logOf(th.ID) {
				t.Logf("log %d %s %.150s", l.Seq, l.Src, string(l.Line))
			}
		}
	}()
	waitFor(t, "both messages run", func() bool {
		r1, e1 := h.st.GetRun(bg, a1.RunID)
		r2, e2 := h.st.GetRun(bg, a2.RunID)
		return e1 == nil && e2 == nil && r1.Status == agent.RunCompleted && r2.Status == agent.RunCompleted
	})
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	if interrupts != 1 {
		t.Fatalf("%d stops for one run", interrupts)
	}
}

// The running turn ends normally before the stop takes: the message is told
// plainly as urgent, never that the agent was interrupted.
func TestUrgentMessageAfterANormalEndIsNeutral(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: noSteer{}}
	h.m.Close()
	h.m = h.newManager()
	var got []string
	interrupts := 0
	th := h.create(interruptibleAgent(true, &got, &interrupts))
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	ack := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
	waitFor(t, "the message runs", func() bool {
		r, err := h.st.GetRun(bg, ack.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	for _, l := range got {
		if strings.Contains(l, "from-agent: news") {
			if strings.Contains(l, "was stopped") || !strings.Contains(l, "sent to you as urgent") {
				t.Fatalf("wording: %s", l)
			}
			return
		}
	}
	t.Fatal("the message never reached the agent")
}

// A refused steer after a reattach becomes one next run; one refused after
// the sender's authority was withdrawn (a policy change) is never handed to
// the agent (Sol on 0131fe5).
func TestRefusedSteerReattachAndWithdrawal(t *testing.T) {
	for _, withdraw := range []bool{false, true} {
		name := "reattached"
		if withdraw {
			name = "authority withdrawn"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.adapters = map[string]agent.Adapter{agent.KindClaude: refusingAdapter{}}
			h.m.Close()
			h.m = h.newManager()
			var g *fakeDispatchGate
			if withdraw {
				g = withDispatchGate(h)
				refuseStalePolicy(t, h, g)
			}
			echo := echoAgent()
			held := ""
			var steerID string
			th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
				var m struct{ Type, UUID string }
				_ = json.Unmarshal(line, &m)
				switch {
				case m.Type == "user" && strings.Contains(string(line), "HOLD"):
					held = m.UUID
					return []json.RawMessage{jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"})}
				case m.Type == "user" && strings.Contains(string(line), "from-agent") && steerID == "":
					steerID = m.UUID
					return nil // the steer: answered later
				}
				return echo(line)
			}))
			auto := agent.ModeAuto
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
			first := h.send(th.ID, "HOLD work")
			waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
			ack := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
			if !ack.OK || ack.RunID != first.RunID {
				t.Fatalf("not steered: %+v", ack)
			}
			waitFor(t, "the steer reached the agent", func() bool {
				h.r.mu.Lock()
				defer h.r.mu.Unlock()
				return steerID != ""
			})
			if withdraw {
				if _, err := h.mem.BumpPolicyVersion(bg); err != nil {
					t.Fatal(err)
				}
			} else {
				h.r.breakConns(th.ID)
			}
			h.r.mu.Lock()
			id, uuid := steerID, held
			h.r.mu.Unlock()
			h.r.emit(th.ID, jsonLine(map[string]any{"type": "steer_refused", "id": id}))
			h.r.emit(th.ID, jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": uuid}))
			defer func() {
				if t.Failed() {
					for _, r := range h.runs(th.ID) {
						t.Logf("run %s origin=%s status=%s", r.ID, r.Origin, r.Status)
					}
				}
			}()
			waitFor(t, "the fallback settled", func() bool {
				for _, r := range h.runs(th.ID) {
					if r.Origin == agent.OriginAgent && (r.Status == agent.RunCompleted || r.Status == agent.RunCancelled) {
						return true
					}
				}
				return false
			})
			n, completed := 0, 0
			for _, r := range h.runs(th.ID) {
				if r.Origin == agent.OriginAgent {
					n++
					if r.Status == agent.RunCompleted {
						completed++
					}
				}
			}
			if n != 1 {
				t.Fatalf("%d fallback runs", n)
			}
			if withdraw && completed != 0 {
				t.Fatal("a withdrawn message was handed to the agent")
			}
			if withdraw {
				for _, r := range h.runs(th.ID) {
					if r.Origin != agent.OriginAgent {
						continue
					}
					msg := msgOfItem(th.ID, r.UserItemID)
					h.r.mu.Lock()
					for _, w := range h.r.writes {
						if w.thread == th.ID && w.id == msg && !w.refused {
							h.r.mu.Unlock()
							t.Fatalf("the withdrawn fallback %s was written to the agent", msg)
						}
					}
					h.r.mu.Unlock()
				}
			}
			if !withdraw && completed != 1 {
				t.Fatal("the fallback did not run after a reattach")
			}
		})
	}
}

// cancelReporting is noSteer whose session reports a stopped turn as
// cancelled, as Gemini's ACP does (stopReason "cancelled").
type cancelReporting struct{ noSteer }

func (cancelReporting) NewSession(t agent.Thread, w agent.Writer) agent.Session {
	return &cancelSession{Session: claude.Adapter{}.NewSession(t, w)}
}

type cancelSession struct{ agent.Session }

func (s *cancelSession) Apply(line runner.Line) ([]agent.Update, error) {
	ups, err := s.Session.Apply(line)
	for i, u := range ups {
		if u.TurnEnd != nil && u.TurnEnd.Status == agent.RunInterrupted {
			te := *u.TurnEnd
			te.Status = agent.RunCancelled
			ups[i].TurnEnd = &te
		}
	}
	return ups, err
}

// A stop that took on an agent reporting a cancel (Gemini) is told as an
// interruption, with the carry-on (Sol on dd8f25e).
func TestUrgentMessageAfterACancelIsToldAsInterrupted(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: cancelReporting{}}
	h.m.Close()
	h.m = h.newManager()
	var got []string
	interrupts := 0
	th := h.create(interruptibleAgent(false, &got, &interrupts))
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	ack := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: news", Mode: agent.SendSteer})
	waitFor(t, "the message runs", func() bool {
		r, err := h.st.GetRun(bg, ack.RunID)
		return err == nil && r.Status == agent.RunCompleted
	})
	if r, _ := h.st.GetRun(bg, first.RunID); r.Status != agent.RunCancelled {
		t.Fatalf("the stopped run is %s", r.Status)
	}
	h.r.mu.Lock()
	defer h.r.mu.Unlock()
	for _, l := range got {
		if strings.Contains(l, "from-agent: news") {
			if !strings.Contains(l, "some earlier work was stopped") {
				t.Fatalf("wording: %s", l)
			}
			return
		}
	}
	t.Fatal("the message never reached the agent")
}

// A stop the dispatch gate refused is not outstanding after the thread's
// actor is made again (a hub restart): a fresh urgent message stages a new
// stop, which reaches the agent (Sol on acbf978).
func TestRefusedStopIsNotRecoveredAfterARestart(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: noSteer{}}
	g := withDispatchGate(h)
	var refusedOnce atomic.Bool
	g.mu.Lock()
	g.decide = func(d DispatchInfo) string {
		if d.Kind == kindInterrupt && refusedOnce.CompareAndSwap(false, true) {
			return "the stop was withdrawn"
		}
		return ""
	}
	g.mu.Unlock()
	var got []string
	interrupts := 0
	th := h.create(interruptibleAgentHeld(false, true, &got, &interrupts))
	auto := agent.ModeAuto
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, PermMode: &auto})
	first := h.send(th.ID, "HOLD work")
	waitFor(t, "the person's turn running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	a1 := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: one", Mode: agent.SendSteer})
	if !a1.Interrupting {
		t.Fatalf("not interrupting: %+v", a1)
	}
	waitFor(t, "the stop refused, the thread not stopping", func() bool { return refusedOnce.Load() && h.thread(th.ID).Status != agent.ThreadStopping })

	h.m.Close() // the hub restarts: the actor is made again
	h.m = h.newManager()
	if err := h.m.Resume(bg); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the turn still running", func() bool { return h.thread(th.ID).ActiveRunID == first.RunID })
	a2 := h.do(agentCallerOf(agent.ModeAuto), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from-agent: two", Mode: agent.SendSteer})
	if !a2.Interrupting {
		t.Fatalf("the second message did not stop the turn: %+v", a2)
	}
	waitFor(t, "a stop reached the agent", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return interrupts == 1
	})
}
