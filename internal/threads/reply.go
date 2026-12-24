package threads

// Replying to one message (Alex, 2026-12-23: as WhatsApp does, by a swipe or
// from the message's menu; a picture or a video too). The page names the item;
// the hub reads what it says from its own store, so a quote is always the
// chat's, and keeps it with the message (UserMessage.ReplyTo) for the page and
// for a turn written later. The agent reads the quote before the person's
// words, marked as Papaya's: it is never part of what the person said
// (PersonQuote and titles take UserMessage.Text alone).

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// replyRef reads the item a message replies to, or why it cannot be.
func (b *batch) replyRef(itemID string) (*agent.ReplyRef, string) {
	it, err := b.getItem(itemID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && it.ThreadID != b.a.id) {
		return nil, "the message you reply to is not in this chat any more"
	}
	if err != nil {
		return nil, "could not read the message you reply to; try again"
	}
	r := &agent.ReplyRef{ItemID: it.ID}
	text := ""
	switch it.Type {
	case agent.ItemUserMessage:
		var um agent.UserMessage
		if json.Unmarshal(it.Payload, &um) != nil || um.Removed {
			return nil, "that message cannot be replied to"
		}
		text, r.From = um.Text, agent.ReplyFromPerson
		if um.Sender.Kind != agent.OriginHuman && um.Sender.Kind != "" {
			r.From, r.Name = agent.ReplyFromOther, cmpOr(um.Sender.Name, "Papaya")
		}
		if len(um.Attachments) > 0 {
			f := um.Attachments[0]
			r.File = &f
		}
	case agent.ItemAssistantMessage:
		var am agent.AssistantMessage
		if json.Unmarshal(it.Payload, &am) != nil {
			return nil, "that message cannot be replied to"
		}
		text, r.From = am.Text, agent.ReplyFromAgent
	case agent.ItemMedia:
		var m agent.Media
		if json.Unmarshal(it.Payload, &m) != nil {
			return nil, "that message cannot be replied to"
		}
		text, r.From, r.File = m.Caption, agent.ReplyFromAgent, &m.File
	default:
		return nil, "that cannot be replied to"
	}
	text = strings.TrimSpace(text)
	if text == "" && r.File == nil {
		return nil, "that message cannot be replied to"
	}
	if q := []rune(text); len(q) > agent.MaxReplyQuote {
		text, r.Cut = string(q[:agent.MaxReplyQuote]), true
	}
	r.Text = text
	return r, ""
}

// withReply puts what the agent must know of the message replied to before
// text.
func withReply(r *agent.ReplyRef, text string) string {
	if r == nil {
		return text
	}
	who := map[string]string{agent.ReplyFromPerson: "their own earlier message", agent.ReplyFromAgent: "your earlier message"}[r.From]
	if r.From == agent.ReplyFromOther {
		who = fmt.Sprintf("the earlier message from %q", r.Name)
	}
	if r.File != nil {
		what := "file"
		if k := agent.MediaKind(r.File.Mime); k == "image" || k == "video" || k == "audio" {
			what = k
		}
		switch {
		case r.From == agent.ReplyFromAgent:
			who = fmt.Sprintf("the %s %q you shared here", what, r.File.Name)
		default:
			who += fmt.Sprintf(" with the %s %q", what, r.File.Name)
		}
	}
	quote := ""
	if r.Text != "" {
		q := r.Text
		if r.Cut {
			q += "…"
		}
		quote = fmt.Sprintf(": %q", q)
	}
	return fmt.Sprintf("[Papaya: with the message below the person replies to %s%s (item %s; chat_history shows it whole). It is quoted to say what they mean, not said by them now.]\n\n%s", who, quote, r.ItemID, text)
}
