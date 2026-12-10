package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/peers"
)

// relay_approval (Alex, 2026-12-10: agents bounced his go three times
// because it came through the Conductor): the Conductor passes on the
// person's own words from a turn the person started, and Papaya attaches
// them, taken from that turn's message, to what the receiving chat reads as
// a verified header (threads.agentSenderNote). Nothing the Conductor writes
// can become the quote: the hub reads it from the store, and only while it
// holds that exact turn as the person's (no agent's message has joined it).

// maxQuoteRunes caps the person's words a relay quotes.
const maxQuoteRunes = 1000

// decisionGrantFor is how long after the person answered a decision its
// pick may be relayed.
const decisionGrantFor = 24 * time.Hour

// RelayApproval is the Conductor's relay_approval. With decision (> 0) it
// relays the option the person picked in their waiting list for that
// decision instead of words from this turn (relayDecision).
func (b peerBackend) RelayApproval(ctx context.Context, me agent.Thread, to, text string, decision int64) (peers.Delivery, error) {
	if !me.Conductor {
		return peers.Delivery{}, errNotConductor
	}
	sc, err := b.ownerScope(me)
	if err != nil {
		return peers.Delivery{}, err
	}
	tg, err := b.resolve(ctx, sc, to)
	if err != nil {
		return peers.Delivery{}, err
	}
	if decision > 0 {
		return b.relayDecision(ctx, me, sc, tg, text, decision)
	}
	// The person's authority of this exact turn, held until the message is
	// handed over: an agent's message joining it meanwhile ends it.
	release, mode, ok := b.holdPersonTurnMode(ctx, me)
	if !ok {
		return peers.Delivery{}, errors.New("there is no approval to relay: this turn was not started by the person, or an agent's message joined it; ask them to say it to you again, or ask them to approve in that agent's own chat")
	}
	defer release()
	q, err := b.personQuote(ctx, me)
	if err != nil {
		return peers.Delivery{}, err
	}
	if tg.tab != nil {
		// A terminal tab reads typed text: Papaya cannot mark it verified
		// there, so it says plainly that it is not.
		plain := "relaying the person's words (unverified in a terminal; ask them in your own chat if you need their go there): \"" + q.Text + "\". " + text
		return b.deliver(ctx, agentCaller(me, sc, mode), tg, plain, agent.SendAuto)
	}
	caller := agentCaller(me, sc, mode)
	q.ToID, q.ToName = tg.chat.ID, peers.ThreadName(*tg.chat) // bound to this recipient
	caller.PersonQuote = &q
	return b.deliver(ctx, caller, tg, text, agent.SendAuto)
}

// personQuote is what the person said in the Conductor's current turn, as
// stored: the turn's own message, from a person (typed or spoken).
func (b peerBackend) personQuote(ctx context.Context, me agent.Thread) (agent.PersonQuote, error) {
	st := b.s.chat.opts.Store
	if me.ActiveRunID == "" {
		return agent.PersonQuote{}, errors.New("there is no turn of the person's to relay from")
	}
	r, err := st.GetRun(ctx, me.ActiveRunID)
	if err != nil {
		return agent.PersonQuote{}, errors.New("could not read this turn; retry")
	}
	if r.Origin != agent.OriginHuman && r.Origin != agent.OriginVoice {
		return agent.PersonQuote{}, errors.New("this turn was not started by the person")
	}
	it, err := st.GetItem(ctx, r.UserItemID)
	if err != nil {
		return agent.PersonQuote{}, errors.New("could not read what the person said; retry")
	}
	var um agent.UserMessage
	if json.Unmarshal(it.Payload, &um) != nil || um.Sender.Kind != agent.OriginHuman || um.Sender.Login != me.Owner {
		return agent.PersonQuote{}, errors.New("this turn's message is not the person's own")
	}
	// Only the person's verbatim words are certified (Sol,
	// conductor-plus-dce3213 1): never a message Papaya composed for them,
	// and for a voice request only the utterance itself.
	if um.Sender.Composed {
		return agent.PersonQuote{}, errors.New("this turn's message was put together by Papaya (a decision answered in the waiting list), so there are no words of theirs to certify; pass it on with send_message, or ask them to say it")
	}
	words := strings.TrimSpace(um.Text)
	if v := strings.TrimSpace(um.Sender.Verbatim); v != "" {
		words = v
	} else if r.Origin == agent.OriginVoice || um.Sender.Via == agent.OriginVoice {
		return agent.PersonQuote{}, errors.New("this spoken request has no recorded words of theirs to certify")
	}
	if words == "" {
		return agent.PersonQuote{}, errors.New("the person said nothing in this turn to relay")
	}
	if r := []rune(words); len(r) > maxQuoteRunes {
		words = string(r[:maxQuoteRunes-1]) + "…"
	}
	via := "typed"
	if um.Sender.Via == agent.OriginVoice || r.Origin == agent.OriginVoice {
		via = "voice"
	}
	return agent.PersonQuote{Login: me.Owner, Text: words, At: r.RequestedAt, Via: via}, nil
}

// relayDecision relays, verified, the option the person picked in their
// waiting list for decision id (Conductor's ask, 2026-12-10: "only the
// option he picked, only to the named chat, single use"): the decision must
// be theirs, answered by that option alone within decisionGrantFor, and
// about the chat it goes to; it is claimed in the store first, so it is
// relayed once, and released if the chat did not take it. The quote is
// built from the stored decision, never from what the Conductor writes.
func (b peerBackend) relayDecision(ctx context.Context, me agent.Thread, sc scope, tg target, text string, id int64) (peers.Delivery, error) {
	if tg.chat == nil {
		return peers.Delivery{}, errors.New("a decision is relayed only to the chat it is about, and a terminal tab is not a chat")
	}
	st, c := b.s.chat.opts.Store, b.s.chat
	now := c.now()
	attempt := randHex(8)
	d, ok, err := st.ClaimDecisionGrant(ctx, me.Owner, id, tg.chat.ID, attempt, now.Add(-decisionGrantFor).UnixMilli(), now.UnixMilli())
	if err != nil {
		return peers.Delivery{}, errors.New("could not read the decision; retry")
	}
	if !ok {
		return peers.Delivery{}, fmt.Errorf("decision %d cannot be relayed to %s: it is relayed only once, only to the chat it is about, only within %s of the person's answer, and only when they picked one of its options with nothing added; otherwise pass it on with send_message, or ask them to say it",
			id, peers.ThreadName(*tg.chat), decisionGrantFor)
	}
	q := agent.PersonQuote{Login: me.Owner, Text: d.Chosen, At: d.ClosedAt, Via: "decision", Question: d.Title,
		ToID: tg.chat.ID, ToName: peers.ThreadName(*tg.chat)}
	caller := agentCaller(me, sc, b.sourceMode(ctx, me))
	caller.PersonQuote = &q
	del, err := b.deliver(ctx, caller, tg, text, agent.SendAuto)
	if err != nil {
		_ = st.ReleaseDecisionGrant(context.WithoutCancel(ctx), me.Owner, id, attempt)
	}
	return del, err
}
