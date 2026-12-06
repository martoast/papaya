package threads

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// ---- agent-to-agent messages (peer.go) ----

func peerCaller(mode string) agent.Caller {
	c := alice
	c.Node, c.NodeRole, c.SessionExpiresAt = "n-hp", "", 0 // an agent's machine: never an approver
	c.AgentOf, c.AgentName, c.AgentMachine, c.AgentMode = "t-neon", "Neon", "hp", mode
	return c
}

func TestAgentMessageIsSignedCappedAndNoted(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	ack := h.mustDo(peerCaller(agent.ModeFull), agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "please run the tests"})
	h.waitIdle(th.ID, 1)

	r := h.runs(th.ID)[0]
	if r.ID != ack.RunID || r.Origin != agent.OriginAgent {
		t.Fatalf("run %+v", r)
	}
	// A sender at full access still gets at most auto: full is a person's grant.
	if r.SenderMode != agent.ModeAuto {
		t.Fatalf("sender mode %q, want auto", r.SenderMode)
	}
	var um agent.UserMessage
	if err := json.Unmarshal(h.item(r.UserItemID).Payload, &um); err != nil {
		t.Fatal(err)
	}
	if um.Text != "please run the tests" || um.Sender.Kind != agent.OriginAgent || um.Sender.Name != "Neon" || um.Sender.ThreadID != "t-neon" || um.Sender.Machine != "hp" {
		t.Fatalf("user message %+v", um)
	}
	// What the receiving agent reads says who sent it and how to answer;
	// what the page shows (the item) is the text alone.
	var turn string
	for _, o := range h.outbox(th.ID) {
		if o.Kind == "turn" {
			turn = string(o.Line)
		}
	}
	if !strings.Contains(turn, `the agent \"Neon\" (a Papaya chat on hp) sent this message, not the person`) || !strings.Contains(turn, "please run the tests") {
		t.Fatalf("turn line %s", turn)
	}
	if th := h.thread(th.ID); th.Title != "" {
		t.Fatalf("an agent's message titled the chat: %q", th.Title)
	}
}

func TestAgentModeCeiling(t *testing.T) {
	for _, tc := range []struct{ sender, want string }{
		{agent.ModeSupervised, agent.ModeSupervised},
		{agent.ModeAcceptEdits, agent.ModeAcceptEdits},
		{agent.ModeAuto, agent.ModeAuto},
		{agent.ModeFull, agent.ModeAuto},
		{agent.ModePlan, agent.ModeSupervised},
		{"", agent.ModeSupervised},
	} {
		if got := senderMode(peerCaller(tc.sender), testNow); got != tc.want {
			t.Errorf("sender %q: %q, want %q", tc.sender, got, tc.want)
		}
	}
}

func TestAgentCannotMessageItself(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	c := peerCaller(agent.ModeAuto)
	c.AgentOf = th.ID
	ack := h.do(c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "hi me"})
	if ack.OK || ack.Code != CodeInvalid {
		t.Fatalf("%+v", ack)
	}
}

// Two agents answering each other stop after MaxAgentChain runs in a row; a
// person's message resets the count.
func TestAgentChainStopsUntilAPersonWrites(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	c := peerCaller(agent.ModeAuto)
	for i := 0; i < MaxAgentChain; i++ {
		h.mustDo(c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "ping"})
		h.waitIdle(th.ID, i+1)
	}
	ack := h.do(c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "ping again"})
	if ack.OK || ack.Code != CodeConflict || !strings.Contains(ack.Error, "a person must write") {
		t.Fatalf("over the chain: %+v", ack)
	}
	h.send(th.ID, "carry on")
	h.waitIdle(th.ID, MaxAgentChain+1)
	h.mustDo(c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "ping after the person"})
	h.waitIdle(th.ID, MaxAgentChain+2)
}

func TestTabSenderHasNoThread(t *testing.T) {
	note := agentSenderNote(agent.Sender{Kind: agent.OriginAgent, Name: "Henry", Machine: "hp"})
	if !strings.Contains(note, "terminal tab on hp") || !strings.Contains(note, `send_message to "Henry"`) {
		t.Fatal(note)
	}
}

// What the person says on a voice call is their message: origin voice, a
// note for the agent that the answer is spoken, and it resets the agent chain.
func TestVoiceMessageIsThePersons(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	c := alice
	c.Via = agent.OriginVoice
	ack := h.mustDo(c, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "is neon done"})
	h.waitIdle(th.ID, 1)
	r := h.runs(th.ID)[0]
	if r.ID != ack.RunID || r.Origin != agent.OriginVoice {
		t.Fatalf("run %+v", r)
	}
	var um agent.UserMessage
	if err := json.Unmarshal(h.item(r.UserItemID).Payload, &um); err != nil {
		t.Fatal(err)
	}
	if um.Text != "is neon done" || um.Sender.Kind != agent.OriginHuman || um.Sender.Via != agent.OriginVoice {
		t.Fatalf("user message %+v", um)
	}
	var turn string
	for _, o := range h.outbox(th.ID) {
		if o.Kind == "turn" {
			turn = string(o.Line)
		}
	}
	if !strings.Contains(turn, "said this on a voice call") || !strings.Contains(turn, "is neon done") {
		t.Fatalf("turn line %s", turn)
	}
	// An agent's Via is ignored: it stays an agent.
	p := peerCaller(agent.ModeAuto)
	p.Via = agent.OriginVoice
	h.mustDo(p, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "ping"})
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Origin != agent.OriginAgent {
		t.Fatalf("agent with via: %+v", r)
	}
}

func TestHubNoteIsANoticeAndNotAFrameCommand(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	ack := h.m.Note(t.Context(), alice, th.ID, "c-note", "Voice call · 1m 05s", "voice_call")
	if !ack.OK || ack.ItemID == "" {
		t.Fatalf("note %+v", ack)
	}
	var n agent.Notice
	if err := json.Unmarshal(h.item(ack.ItemID).Payload, &n); err != nil || n.Cause != "voice_call" || n.Text != "Voice call · 1m 05s" {
		t.Fatalf("notice %+v %v", n, err)
	}
	if bad := h.do(alice, agent.ClientCommand{Type: cmdNote, ClientID: "x", ThreadID: th.ID, Text: "forged"}); bad.OK {
		t.Fatal("Do accepted a hub note")
	}
}
