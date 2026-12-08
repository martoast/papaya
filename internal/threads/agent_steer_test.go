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
