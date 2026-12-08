package threads

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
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
// and the turn runs no higher than the agent; queues otherwise (an agent
// kind that cannot steer, a lower agent, a held person turn).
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
		{"lower agent", nil, agent.ModeSupervised, false, false},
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
// force: a lower agent's message then queues (Sol on e2cd0c1).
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
	if ack.RunID == first.RunID {
		t.Fatal("a supervised agent joined a turn whose raise to auto was pending")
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
