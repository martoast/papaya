package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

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

// RelayApproval is the Conductor's relay_approval.
func (b peerBackend) RelayApproval(ctx context.Context, me agent.Thread, to, text string) (peers.Delivery, error) {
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
