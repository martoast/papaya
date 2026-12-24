package threads

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func replyOf(t *testing.T, h *harness, itemID string) *agent.ReplyRef {
	t.Helper()
	var um agent.UserMessage
	if err := json.Unmarshal(h.item(itemID).Payload, &um); err != nil {
		t.Fatal(err)
	}
	return um.ReplyTo
}

// A reply names one message: the hub reads it, the agent is told which one
// before the person's words, and the message keeps the quote.
func TestReplyToAMessage(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "first question")
	h.waitIdle(th.ID, 1)
	var answer string
	for _, it := range h.items(th.ID) {
		if it.Type == agent.ItemAssistantMessage {
			answer = it.ID
		}
	}
	a, err := h.m.actorForID(context.Background(), alice, th.ID)
	if err != nil {
		t.Fatal(err)
	}
	media, _ := marshal(agent.Media{File: agent.AttachmentRef{ID: "med1", Name: "reload.mp4", Mime: "video/mp4", Kind: "video"}, Caption: "New pistol reload"})
	b := a.newBatch()
	b.putItem(agent.Item{ID: "clip", ThreadID: th.ID, Pos: b.managerPos(), Type: agent.ItemMedia, Status: agent.ItemCompleted, Payload: media})
	b.putItem(agent.Item{ID: "note", ThreadID: th.ID, Pos: b.managerPos(), Type: agent.ItemNotice, Status: agent.ItemCompleted, Payload: json.RawMessage(`{"text":"x"}`)})
	if err := a.commit(b); err != nil {
		t.Fatal(err)
	}

	reply := func(text, to string) agent.Ack {
		return h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: text, Mode: agent.SendAuto, ReplyTo: to})
	}
	ack := reply("why that?", answer)
	if !ack.OK {
		t.Fatal(ack)
	}
	h.waitIdle(th.ID, 2)
	turn := userLines(h, th.ID)[1]
	if !strings.Contains(turn, "replies to your earlier message") || !strings.Contains(turn, "done: ") || !strings.HasSuffix(turn, "why that?") {
		t.Fatalf("the agent reads:\n%s", turn)
	}
	if r := replyOf(t, h, ack.ItemID); r == nil || r.ItemID != answer || r.From != agent.ReplyFromAgent {
		t.Fatalf("kept: %+v", r)
	}
	if got := h.thread(th.ID).Title; strings.Contains(got, "Papaya:") {
		t.Fatalf("title %q", got)
	}

	ack = reply("slower please", "clip")
	h.waitIdle(th.ID, 3)
	turn = userLines(h, th.ID)[2]
	if !strings.Contains(turn, `the video "reload.mp4" you shared here: "New pistol reload"`) {
		t.Fatalf("a video:\n%s", turn)
	}
	if r := replyOf(t, h, ack.ItemID); r.File == nil || r.File.ID != "med1" {
		t.Fatalf("its file: %+v", r)
	}

	for _, to := range []string{"nope", "note"} {
		if ack := reply("x", to); ack.OK || ack.Code != CodeInvalid {
			t.Errorf("a reply to %q: %+v", to, ack)
		}
	}
	other := h.create(openingAgent(nil))
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: other.ID, Text: "x", Mode: agent.SendAuto, ReplyTo: answer}); ack.OK {
		t.Error("replied to another chat's message")
	}
	ag := alice
	ag.AgentOf = other.ID
	if ack := h.do(ag, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "x", Mode: agent.SendAuto, ReplyTo: answer}); ack.OK {
		t.Error("an agent replied as a person")
	}
	// The quote never leaks into a later message.
	h.send(th.ID, "plain")
	h.waitIdle(th.ID, 4)
	if turn := userLines(h, th.ID)[3]; turn != "plain" {
		t.Fatalf("a plain message after a reply: %q", turn)
	}
}

// A reply sent while the agent works reaches it with its quote.
func TestReplySteersWithItsQuote(t *testing.T) {
	h := newHarness(t)
	th := h.create(steerHoldAgent())
	h.send(th.ID, "HOLD on")
	waitFor(t, "running", func() bool { return h.thread(th.ID).Status == agent.ThreadRunning })
	mine := h.runs(th.ID)[0].UserItemID
	ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "forget that", Mode: agent.SendSteer, ReplyTo: mine})
	if !ack.OK {
		t.Fatal(ack)
	}
	waitFor(t, "the steer written", func() bool { return len(userLines(h, th.ID)) == 2 })
	if turn := userLines(h, th.ID)[1]; !strings.Contains(turn, `their own earlier message: "HOLD on"`) || !strings.HasSuffix(turn, "forget that") {
		t.Fatalf("%s", turn)
	}
	if r := replyOf(t, h, ack.ItemID); r == nil || r.ItemID != mine {
		t.Fatalf("kept: %+v", r)
	}
}

func TestReplyQuoteIsBounded(t *testing.T) {
	h := newHarness(t)
	th := h.create(echoAgent())
	h.send(th.ID, strings.Repeat("é", agent.MaxReplyQuote+50))
	h.waitIdle(th.ID, 1)
	ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "ok", Mode: agent.SendAuto, ReplyTo: h.runs(th.ID)[0].UserItemID})
	if r := replyOf(t, h, ack.ItemID); !r.Cut || len([]rune(r.Text)) != agent.MaxReplyQuote {
		t.Fatalf("cut %v, %d", r.Cut, len([]rune(r.Text)))
	}
}
