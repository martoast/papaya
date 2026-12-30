package threads

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/runner"
)

func TestFollowUpBurst(t *testing.T) {
	h := newHarness(t)
	th := h.create(steerHoldAgent())
	first := h.send(th.ID, "HOLD first")
	waitFor(t, "running", func() bool { return h.thread(th.ID).Status == agent.ThreadRunning })
	for _, words := range []string{"HOLD second", "HOLD third", "HOLD fourth"} {
		cmd := agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Mode: agent.SendAuto, Text: words, ClientID: "c-" + words[5:]}
		ack := h.mustDo(alice, cmd)
		if ack.RunID != first.RunID || ack.Interrupting {
			t.Fatalf("wrong turn: %+v", ack)
		}
		if retry := h.mustDo(alice, cmd); retry.ItemID != ack.ItemID {
			t.Fatal("duplicate")
		}
		waitFor(t, "delivery", func() bool { return userMessageOf(t, h, ack.ItemID).Steer == agent.SteerDelivered })
	}
	if len(h.runs(th.ID)) != 1 || h.thread(th.ID).QueuedCount != 0 || !slices.Equal(userLines(h, th.ID), []string{"HOLD first", "HOLD second", "HOLD third", "HOLD fourth"}) {
		t.Fatal(userLines(h, th.ID))
	}
}

func TestFollowUpPromote(t *testing.T) {
	h := newHarness(t)
	th := h.create(steerHoldAgent())
	first := h.send(th.ID, "HOLD first")
	waitFor(t, "running", func() bool { return h.thread(th.ID).Status == agent.ThreadRunning })
	q := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Mode: agent.SendQueue, Text: "HOLD later"})
	cmd := agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: q.RunID, Op: agent.QueuePromote}
	if h.do(agentCallerOf(agent.ModeAuto), cmd).OK {
		t.Fatal("an agent moved a person's message")
	}
	ack := h.mustDo(alice, cmd)
	if ack.RunID != first.RunID || h.thread(th.ID).QueuedCount != 0 || !userMessageOf(t, h, q.ItemID).Removed {
		t.Fatal(ack)
	}
	if h.do(alice, cmd).OK {
		t.Fatal("promoted twice")
	}
	waitFor(t, "delivery", func() bool { return userMessageOf(t, h, ack.ItemID).Steer == agent.SteerDelivered })
	if len(userLines(h, th.ID)) != 2 {
		t.Fatal("duplicate")
	}
}

// Simulate an adapter like Codex that cannot take input before turn/started.
type startingAdapter struct{ claude.Adapter }
type startingSession struct {
	agent.Session
	ready bool
}

func (startingAdapter) NewSession(th agent.Thread, w agent.Writer) agent.Session {
	return &startingSession{Session: claude.Adapter{}.NewSession(th, w)}
}
func (s *startingSession) SteerReady() bool { return s.ready }
func (s *startingSession) Apply(l runner.Line) ([]agent.Update, error) {
	if l.Src == runner.SrcAgent && string(l.Line) == `{"ready":true}` {
		s.ready = true
		return []agent.Update{{Run: &agent.RunUpdate{Status: agent.RunRunning}}}, nil
	}
	return s.Session.Apply(l)
}
func TestFollowUpWhileStarting(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: startingAdapter{}}
	h.m.Close()
	h.m = h.newManager()
	th := h.create(steerHoldAgent())
	h.send(th.ID, "HOLD original")
	waitFor(t, "launch", func() bool { return len(userLines(h, th.ID)) == 1 })
	send := func(words, mode string) agent.Ack {
		return h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: words, Mode: mode})
	}
	a := send("HOLD first", agent.SendAuto)
	send("later", agent.SendQueue)
	c := send("HOLD cancel", agent.SendAuto)
	send("HOLD last", agent.SendAuto)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: a.RunID, Op: agent.QueueEdit, NewText: "HOLD edited"})
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: c.RunID, Op: agent.QueueCancel})
	h.r.emit(th.ID, json.RawMessage(`{"ready":true}`))
	waitFor(t, "startup messages", func() bool { return len(userLines(h, th.ID)) == 3 })
	if h.thread(th.ID).QueuedCount != 1 || !slices.Equal(userLines(h, th.ID), []string{"HOLD original", "HOLD edited", "HOLD last"}) {
		t.Fatal(userLines(h, th.ID))
	}
}

func TestFollowUpNoInterrupt(t *testing.T) {
	h := newHarness(t)
	h.adapters = map[string]agent.Adapter{agent.KindClaude: noSteer{}}
	h.m.Close()
	h.m = h.newManager()
	th := h.create(steerHoldAgent())
	first := h.send(th.ID, "HOLD")
	a := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "later", Mode: agent.SendAuto})
	if a.Interrupting || a.RunID == first.RunID || h.thread(th.ID).QueuedCount != 1 {
		t.Fatal(a)
	}
}
