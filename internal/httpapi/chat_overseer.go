package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/conductor"
	"github.com/martoast/papaya/internal/peers"
	"github.com/martoast/papaya/internal/store"
)

// The Conductor as overseer (Alex, 2026-12-09): it answers the questions it
// can for the person, gives chats goals the watcher's reviews check, and
// keeps what it learns about each agent. Every tool here acts only on the
// Conductor's owner's own chats (ownerScope), and only a Conductor has it.

// AnswerQuestion is the Conductor's answer_question: it answers, for the
// person, the question card name's chat waits on. A question is not an
// approval (agent.AuthorityBearing): no person's authority is lent, and the
// answer is recorded as the Conductor's, an agent's.
func (b peerBackend) AnswerQuestion(ctx context.Context, me agent.Thread, name string, answers map[string]string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(strings.TrimSpace(name), "chat:"))
	if err != nil {
		return "", err
	}
	if tg.chat == nil {
		return "", errors.New("that is a terminal tab: answer it with send_message")
	}
	t := *tg.chat
	if t.PendingRequestID == "" {
		return "", fmt.Errorf("%s is not waiting on a question card (if it asked in its reply, answer with send_message)", peers.ThreadName(t))
	}
	r, err := b.s.chat.opts.Store.GetRequest(ctx, t.PendingRequestID)
	if err != nil {
		return "", errors.New("could not read its question; retry")
	}
	if r.Kind != agent.ReqQuestion {
		return "", fmt.Errorf("%s waits for an approval, which only the person can give: notify_person", peers.ThreadName(t))
	}
	var q agent.Question
	if json.Unmarshal(r.Payload, &q) != nil || len(q.Questions) == 0 {
		return "", errors.New("could not read its question")
	}
	// Every question needs its answer, keyed by its exact text; a near
	// miss is refused with the exact texts, so the next call gets it right.
	want := make([]string, 0, len(q.Questions))
	for _, qs := range q.Questions {
		want = append(want, qs.Question)
	}
	got := map[string]string{}
	for _, w := range want {
		a, ok := answers[w]
		if !ok || strings.TrimSpace(a) == "" {
			return "", fmt.Errorf("answer every question by its exact text: %s", quoteAll(want))
		}
		got[w] = strings.TrimSpace(a)
	}
	ack := b.s.chat.opts.Manager.Do(ctx, agentCaller(me, sc, agent.ModeAuto), agent.ClientCommand{
		Type: agent.CmdRequestRespond, ClientID: clientID(), ThreadID: t.ID, RequestID: r.ID, Answers: got,
	})
	if !ack.OK {
		return "", errors.New(cmpOr(ack.Error, "the answer was not accepted"))
	}
	// A score line per accepted request (once per request id).
	if _, err := b.s.chat.opts.Store.AddConductorActivity(ctx, store.ConductorActivity{Owner: me.Owner, At: b.s.chat.now().UnixMilli(),
		Kind: activityDecided, ChatID: t.ID, ChatName: peers.ThreadName(t), Text: "request " + r.ID}); err != nil {
		log.Printf("chat: answer_question: score line not kept: %v", err)
	}
	return "answered " + peers.ThreadName(t) + "'s question for the person", nil
}

func quoteAll(xs []string) string {
	out := make([]string, len(xs))
	for i, x := range xs {
		out[i] = fmt.Sprintf("%q", x)
	}
	return strings.Join(out, ", ")
}

// SetGoal is the Conductor's set_goal: it changes the chat's own goal
// (agent.Goal, through thread.set), which the person sees on the chat.
func (b peerBackend) SetGoal(ctx context.Context, me agent.Thread, name string, e agent.GoalEdit) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, "chat:"+strings.TrimPrefix(strings.TrimSpace(name), "chat:"))
	if err != nil {
		return "", err
	}
	if tg.chat == nil {
		return "", errors.New("goals are for chats, not terminal tabs")
	}
	t := *tg.chat
	if t.ID == me.ID {
		return "", errors.New("that is your own chat")
	}
	before := t.Goal.Decode()
	ack := b.s.chat.opts.Manager.Do(ctx, agentCaller(me, sc, agent.ModeAuto), agent.ClientCommand{
		Type: agent.CmdThreadSet, ClientID: clientID(), ThreadID: t.ID, Goal: &e,
	})
	if !ack.OK {
		return "", errors.New(cmpOr(ack.Error, "the goal was not changed"))
	}
	// A goal marked met: one score line per chat and goal revision, on the
	// change itself (not on every call that says met).
	if e.State != nil && *e.State == agent.GoalMet && before != nil && before.State != agent.GoalMet {
		if after, err := b.s.chat.opts.Store.GetThread(ctx, t.ID); err == nil {
			if g := after.Goal.Decode(); g != nil && g.State == agent.GoalMet {
				_, _ = b.s.chat.opts.Store.AddConductorActivity(ctx, store.ConductorActivity{Owner: me.Owner, At: b.s.chat.now().UnixMilli(),
					Kind: activityGoalMet, ChatID: t.ID, ChatName: peers.ThreadName(t), Text: fmt.Sprintf("%s rev %d", t.ID, g.Rev)})
			}
		}
	}
	switch {
	case e.Clear:
		return "goal of " + peers.ThreadName(t) + " cleared", nil
	case e.State != nil && *e.State == agent.GoalMet:
		return peers.ThreadName(t) + "'s goal marked met", nil
	}
	return "goal of " + peers.ThreadName(t) + " kept; it shows on the chat", nil
}

// NoteAgent is the Conductor's note_agent.
func (b peerBackend) NoteAgent(ctx context.Context, me agent.Thread, name, note string) (string, error) {
	return b.editNamed(ctx, me, name, note, func(l *conductor.Ledger) map[string]string { return l.Agents }, "note")
}

// editNamed sets (or with "" drops) one agent's entry in a map of the
// Conductor's ledger. The name must be one of the owner's chats or tabs, so
// a goal never hangs on a typo; it is stored under the agent's exact name.
func (b peerBackend) editNamed(ctx context.Context, me agent.Thread, name, value string, field func(*conductor.Ledger) map[string]string, what string) (string, error) {
	if !me.Conductor {
		return "", errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return "", err
	}
	tg, err := b.resolve(ctx, sc, strings.TrimSpace(name))
	if err != nil {
		return "", err
	}
	exact := strings.TrimSpace(name)
	if tg.chat != nil {
		exact = peers.ThreadName(*tg.chat)
	} else if tg.tab != nil {
		exact = tg.tab.View().Name
	}
	c := b.s.chat
	c.ledgerMu.Lock()
	defer c.ledgerMu.Unlock()
	l, err := c.ledger(ctx, me.Owner)
	if err != nil {
		return "", err
	}
	m := field(&l)
	value = strings.TrimSpace(value)
	if value == "" {
		delete(m, exact)
	} else {
		m[exact] = value
	}
	body, err := l.Encode()
	if err != nil {
		return "", err
	}
	if err := c.opts.Store.PutLedger(ctx, me.Owner, body, c.now().UnixMilli()); err != nil {
		return "", errors.New("could not keep the ledger")
	}
	if value == "" {
		return what + " for " + exact + " cleared", nil
	}
	return what + " for " + exact + " kept", nil
}

// keepNamed carries the agent notes of old into l when the Conductor's
// ledger_set left them out (they have a tool of their own).
func keepNamed(raw json.RawMessage, l *conductor.Ledger, old conductor.Ledger) {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil {
		return
	}
	if _, ok := keys["agents"]; !ok {
		l.Agents = old.Agents
	}
}
