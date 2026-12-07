package threads

import (
	"context"
	"encoding/json"

	"github.com/martoast/papaya/internal/agent"
)

// voiceNote opens the agent's turn text for what the person said on a voice
// call (internal/voice). The page shows their words alone.
const voiceNote = "[Papaya: the person said this on a voice call; your answer is read aloud to them. " +
	"Answer in one to three short spoken sentences: no markdown, lists, tables or code. " +
	"What they ask is theirs: send messages and hand work to other agents at once, without reading it back or waiting for a yes, then say in one short sentence what you did. " +
	"Real approvals (deploys, money, anything outward) still come from the person in that agent's own chat.]"

// cmdNote is a hub-only command: a notice the hub adds to a thread's
// timeline (the end of a voice call). It is never accepted from a frame:
// Do refuses it and DecodeCommand does not know it.
const cmdNote = "hub.note"

// Note adds a completed notice item with a cause to the thread's timeline.
func (m *Manager) Note(ctx context.Context, caller agent.Caller, threadID, clientID, text, cause string) agent.Ack {
	cmd := agent.ClientCommand{Type: cmdNote, ClientID: clientID, ThreadID: threadID, Text: text, Op: cause}
	a, err := m.actorForID(ctx, caller, threadID)
	if err != nil {
		return nack(cmd, CodeNotFound, err.Error())
	}
	reply := make(chan agent.Ack, 1)
	select {
	case a.cmds <- cmdMsg{caller: caller, cmd: cmd, reply: reply}:
	case <-ctx.Done():
		return nack(cmd, CodeBusy, ctx.Err().Error())
	}
	select {
	case ack := <-reply:
		return ack
	case <-ctx.Done():
		return nack(cmd, CodeBusy, ctx.Err().Error())
	}
}

func (a *actor) decideNote(c cmdMsg, b *batch) agent.Ack {
	payload, _ := json.Marshal(agent.Notice{Level: "info", Text: c.cmd.Text, Cause: c.cmd.Op})
	it := agent.Item{
		ID: noticeID(a.id, c.cmd.Op, a.m.cfg.NewID("n")), RunID: b.t.ActiveRunID, Pos: b.managerPos(),
		Type: agent.ItemNotice, Status: agent.ItemCompleted, Payload: payload,
		StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
	}
	b.putItem(it)
	return agent.Ack{OK: true, ItemID: it.ID}
}
