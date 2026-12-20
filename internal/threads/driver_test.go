package threads

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// closeHeld has the runner close the old process a held run waits on (its
// close starts the next engine at once, so the old process is never seen
// gone).
func closeHeld(t *testing.T, h *harness, threadID string, hints int) {
	t.Helper()
	waitHints(t, h, threadID, hints)
	if !h.r.idleClose(threadID) {
		t.Fatal("the runner did not close the old process")
	}
}

func sendWith(h *harness, threadID, text string, d agent.Driver) agent.Ack {
	h.t.Helper()
	return h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: threadID, Text: text, Driver: &d})
}

// One message answered by another agent (Alex, 2026-12-19: the chat is the
// session, the model is chosen per message): its run switches the engine
// with the conversation handed over; the next message without one goes back
// to the chat's default, resumed, given only what it missed. A → B → A.
func TestDriverOneMessageThenBackToTheDefault(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "the code word is papaya-17")
	h.waitIdle(th.ID, 1)

	if ack := sendWith(h, th.ID, "rename main.go to app.go", agent.Driver{Agent: kindOther}); !ack.OK {
		t.Fatal(ack)
	}
	closeHeld(t, h, th.ID, 1)
	h.waitIdle(th.ID, 2)
	r2 := h.runs(th.ID)[1]
	if r2.Agent != kindOther || r2.HandoffItemID == "" || r2.Payer != th.Owner {
		t.Fatalf("the message's own driver: %+v", r2)
	}
	if got := h.thread(th.ID); got.Agent != kindOther || got.HomeAgent != agent.KindClaude || got.SwitchFor != "" {
		t.Fatalf("the default must be kept while another driver is loaded: %+v", got)
	}

	h.send(th.ID, "what did the other agent do?")
	closeHeld(t, h, th.ID, 2)
	h.waitIdle(th.ID, 3)
	r3 := h.runs(th.ID)[2]
	if r3.Agent != agent.KindClaude || r3.HandoffItemID == "" {
		t.Fatalf("back to the default: %+v", r3)
	}
	_, ho := handoffOf(t, h, r3.HandoffItemID)
	if ho.Strategy != agent.HandoffDelta || ho.FromRun != 2 || ho.ToRun != 2 {
		t.Fatalf("handoff back: %+v", ho)
	}
	if got := h.thread(th.ID); got.Agent != agent.KindClaude || got.HomeAgent != "" {
		t.Fatalf("home again: %+v", got)
	}
	h.r.mu.Lock()
	specs := slices.Clone(h.r.specs)
	h.r.mu.Unlock()
	if !slices.Contains(specs[len(specs)-1].Argv, "native-1") {
		t.Fatalf("going back must resume the default's session: %+v", specs[len(specs)-1].Argv)
	}
}

// A message with only another model: told to the live process, no restart;
// the next message goes back to the default model, also without a restart.
func TestDriverModelOnlyNoRestart(t *testing.T) {
	h := newHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "hi")
	h.waitIdle(th.ID, 1)
	if ack := sendWith(h, th.ID, "think hard", agent.Driver{Model: "opus"}); !ack.OK {
		t.Fatal(ack)
	}
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Model != "opus" {
		t.Fatalf("run 2 model: %+v", r)
	}
	h.send(th.ID, "plain")
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.Model != "" {
		t.Fatalf("run 3 must be on the default model: %+v", r)
	}
	h.r.mu.Lock()
	n := len(h.r.specs)
	h.r.mu.Unlock()
	if n != 1 {
		t.Fatalf("a model change must not restart the process: %d launches", n)
	}
	var sets []string
	for _, l := range h.r.logOf(th.ID) {
		var m struct {
			Type    string `json:"type"`
			Request struct {
				Subtype string `json:"subtype"`
				Model   string `json:"model"`
			} `json:"request"`
		}
		if json.Unmarshal(l.Line, &m) == nil && m.Type == "control_request" && m.Request.Subtype == "set_model" {
			sets = append(sets, m.Request.Model)
		}
	}
	if !slices.Equal(sets, []string{"opus", ""}) {
		t.Fatalf("set_model lines: %q", sets)
	}
	if got := h.thread(th.ID); got.HomeAgent != "" || got.Model != "" {
		t.Fatalf("home again: %+v", got)
	}
}

// A hub restart after a message's own driver answered: the chat's default
// is kept, and the next message goes back to it, given what it missed.
func TestDriverDefaultSurvivesARestart(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "hello")
	h.waitIdle(th.ID, 1)
	if ack := sendWith(h, th.ID, "on the other one", agent.Driver{Agent: kindOther, Model: "m2"}); !ack.OK {
		t.Fatal(ack)
	}
	closeHeld(t, h, th.ID, 1)
	h.waitIdle(th.ID, 2)
	h.m.Close()
	h.m = h.newManager()
	if got := h.thread(th.ID); got.Agent != kindOther || got.Model != "m2" || got.HomeAgent != agent.KindClaude {
		t.Fatalf("lost across the restart: %+v", got)
	}
	h.send(th.ID, "back home")
	waitFor(t, "the other process closed", func() bool { return h.r.idleClose(th.ID) })
	h.waitIdle(th.ID, 3)
	if r := h.runs(th.ID)[2]; r.Agent != agent.KindClaude || r.Model != "" || r.HandoffItemID == "" {
		t.Fatalf("run after restart: %+v", r)
	}
	if got := h.thread(th.ID); got.HomeAgent != "" {
		t.Fatalf("home again: %+v", got)
	}
}

// A message's driver whose account is taken away while it waits: answered
// by the chat's default with a notice; the queue is not wedged.
func TestDriverRevokedWhileQueued(t *testing.T) {
	h := switchHarness(t)
	revoked := false
	h.switchCheck = func(_ context.Context, _ agent.Caller, _ agent.Thread, kind, account string) string {
		if revoked && kind == kindOther {
			return "that account is no longer granted to this machine."
		}
		return ""
	}
	h.m.Close()
	h.m = h.newManager()
	th := h.create(openingAgent(nil))
	h.send(th.ID, "hello")
	h.waitIdle(th.ID, 1)
	if ack := sendWith(h, th.ID, "on the other one", agent.Driver{Agent: kindOther}); !ack.OK {
		t.Fatal(ack)
	}
	revoked = true
	closeHeld(t, h, th.ID, 1)
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Agent != agent.KindClaude || r.Status != agent.RunCompleted {
		t.Fatalf("answered by the default: %+v", r)
	}
	found := false
	for _, it := range h.items(th.ID) {
		if it.Type == agent.ItemNotice && strings.Contains(string(it.Payload), "no longer granted") {
			found = true
		}
	}
	if !found {
		t.Fatal("no notice of the dropped driver")
	}
	h.send(th.ID, "next")
	h.waitIdle(th.ID, 3)
}

// Only the person chooses a message's driver: an agent's message naming one
// is refused; a driver that is the default is no driver at all.
func TestDriverRefusedToAgentsAndChecked(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	bot := agent.Caller{Login: alice.Login, AgentOf: "t_other", AgentName: "bot", Policy: 1}
	d := agent.Driver{Agent: kindOther}
	ack := h.do(bot, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "x", Driver: &d})
	if ack.OK || ack.Code != CodeForbidden {
		t.Fatalf("an agent chose a driver: %+v", ack)
	}
	if ack := sendWith(h, th.ID, "x", agent.Driver{Agent: "nosuch"}); ack.OK || ack.Code != CodeInvalid {
		t.Fatalf("unknown agent: %+v", ack)
	}
	if ack := sendWith(h, th.ID, "same", agent.Driver{Agent: agent.KindClaude}); !ack.OK {
		t.Fatal(ack)
	}
	h.waitIdle(th.ID, 1)
	if got := h.thread(th.ID); got.HomeAgent != "" || got.SwitchAgent != "" {
		t.Fatalf("the default as a driver changed nothing: %+v", got)
	}
}

// A handed-over turn keeps the note on who sent the message (it was lost:
// the handoff replaced the whole text).
func TestDriverHandoffKeepsTheSenderNote(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "hello")
	h.waitIdle(th.ID, 1)
	if ack := chooseAgent(h, th.ID, kindOther, ""); !ack.OK {
		t.Fatal(ack)
	}
	closeOld(t, h, th.ID, 1)
	bot := agent.Caller{Login: alice.Login, AgentOf: "t_other", AgentName: "bot", Policy: 1}
	if ack := h.do(bot, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "from the bot", Mode: agent.SendQueue}); !ack.OK {
		t.Fatal(ack)
	}
	h.waitIdle(th.ID, 2)
	turn := userLines(h, th.ID)[1]
	if !strings.Contains(turn, "User message:") || !strings.Contains(turn, `the agent "bot"`) || !strings.Contains(turn, "from the bot") {
		t.Fatalf("the handed-over turn lost the sender note:\n%s", turn)
	}
}
