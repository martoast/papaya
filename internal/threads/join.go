package threads

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

// A person's follow-up may join a compatible turn. Never interrupt on
// fallback, spend someone else's quota, or follow a pending model switch.
func (b *batch) canJoin(sm string) bool {
	t, a := b.t, b.a
	r, ok := b.runs[t.ActiveRunID]
	if !ok || (t.Status != agent.ThreadRunning && t.Status != agent.ThreadStarting) ||
		t.PendingRequestID != "" || a.retiredRunning() || switchPending(t) || t.HomeAgent != "" ||
		!a.adapter.Capabilities().Steer || (r.Payer != "" && r.Payer != t.Owner) ||
		strings.HasPrefix(r.SenderThreadID, agent.LinkedSenderPrefix) {
		return false
	}
	if t.Agent == agent.KindCodex && (r.Model != t.Model || r.Effort != t.Effort) {
		return false
	}
	running := higher(effectiveMode(t.PermMode, r), a.mode.agent)
	if w := a.mode.wait; w != nil {
		running = higher(running, w.target)
	}
	return agent.ModeRank(running) <= agent.ModeRank(sm)
}

func (b *batch) joinTurn(words string, sender agent.Sender, sm string, reply *agent.ReplyRef) (string, error) {
	a, active := b.a, b.t.ActiveRunID
	msgID := a.m.cfg.NewID("m")
	payload, err := marshal(agent.UserMessage{Text: words, Intent: agent.IntentSteer, Steer: agent.SteerPending, Sender: sender, SenderMode: sm, ReplyTo: reply})
	if err != nil {
		return "", err
	}
	it := agent.Item{
		ID: userItemID(a.id, msgID), RunID: active, Pos: b.managerPos(), Type: agent.ItemUserMessage,
		Status: agent.ItemPending, Payload: payload, StartedAt: b.now, UpdatedAt: b.now,
	}
	text := withReply(reply, words)

	if sender.Kind == agent.OriginAgent {
		// The agent reads who sent it, as for a turn of its own.
		text = agentSenderNote(sender, a.thread.Owner, b.now) + "\n\n" + text
	}
	b.quoteExpires = quoteDeadline(sender, text)
	err = b.write(kindSteer, "", func() error {
		return a.sess.Steer(agent.TurnInput{RunID: active, MessageID: msgID, Text: text})
	})
	b.quoteExpires = 0
	if err != nil {
		return "", err
	}
	// A later permission raise cannot lift the work above any sender's ceiling.
	if r := b.runs[active]; agent.ModeRank(ceiling(r)) > agent.ModeRank(sm) {
		r.SenderMode = sm
		b.putRun(r)
	}
	b.putItem(it)
	b.steers = append(b.steers, steerRef{human: sender.Kind == agent.OriginHuman, msgID: msgID, itemID: it.ID, runID: active, senderMode: sm})

	return it.ID, nil
}

// Commit the new message and retire its waiting copy together. An edit,
// cancellation or turn end winning the actor race cannot send it twice.
func (b *batch) promote(run agent.Run, it agent.Item, um agent.UserMessage) (string, error) {
	if !b.canJoin(run.SenderMode) || um.Sender.Kind != agent.OriginHuman || um.Sender.Login != b.t.Owner ||
		len(um.Attachments) > 0 || um.Driver != nil || um.Steer != "" || um.Intent != agent.IntentQueued ||
		(um.JoinRun != "" && um.JoinRun != b.t.ActiveRunID) {
		return "", errors.New("this message must wait for its own turn")
	}
	if sr, ok := b.a.sess.(agent.SteerReady); ok && !sr.SteerReady() {
		return "", errors.New("the agent is still starting")
	}
	prior := b.rowAuth
	b.rowAuth = &run.Decider
	id, err := b.joinTurn(um.Text, um.Sender, run.SenderMode, um.ReplyTo)
	b.rowAuth = prior
	if err != nil {
		return "", err
	}
	um.Removed = true
	it.Payload, err = marshal(um)
	if err != nil {
		return "", err
	}
	it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemCancelled, b.now, b.now
	run.Status, run.QueuePos, run.CompletedAt = agent.RunCancelled, 0, b.now
	b.putItem(it)
	b.putRun(run)
	return id, nil
}

// Codex only accepts turn/steer after turn/started. Drain that startup
// burst in order, leaving deliberate queues and other turns untouched.
func (b *batch) joinOnStart() error {
	sr, ok := b.a.sess.(agent.SteerReady)
	if !ok || !sr.SteerReady() || b.t.ActiveRunID == "" {
		return nil
	}
	changed := false
	for _, r := range b.queued() {
		it, err := b.getItem(r.UserItemID)
		if err != nil {
			return err
		}
		var u agent.UserMessage
		if err = json.Unmarshal(it.Payload, &u); err != nil {
			return err
		}
		if u.JoinRun != b.t.ActiveRunID {
			continue
		}
		if _, err = b.promote(r, it, u); err != nil {
			break
		}
		changed = true
	}
	if changed {
		return b.startNextQueued()
	}
	return nil
}
