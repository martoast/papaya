package threads

// The rolling digest (P4): long chats hand over cheaply. A full handoff
// (a new session for an agent: switch.go addHandoff) carries a text digest
// of the older runs (what was asked and finally answered, built here from
// the transcript, no model) and the recent runs in full. The digest is
// extended when DigestEvery runs have passed it, or when the runs it does
// not cover would not fit the handoff's budget; it keeps the newest
// DigestMax bytes.

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

const (
	// DigestEvery is how many runs past the digest trigger extending it.
	DigestEvery = 8
	// DigestKeepRecent is how many of the newest runs stay out of the
	// digest, handed over in full.
	DigestKeepRecent = 4
	// DigestMax bounds the digest (its newest part is kept).
	DigestMax = 24 << 10
)

// extendDigest brings the thread's digest up to run ordinal upTo.
func (b *batch) extendDigest(upTo int) error {
	if upTo <= b.t.DigestTo {
		return nil
	}
	ordinal := map[string]int{}
	for _, r := range b.runs {
		if r.Ordinal > b.t.DigestTo && r.Ordinal <= upTo {
			ordinal[r.ID] = r.Ordinal
		}
	}
	items, err := b.coveredItems(ordinal)
	if err != nil {
		return err
	}
	type entry struct{ asked, answered, by string }
	runs := map[int]*entry{}
	for _, it := range items {
		o := ordinal[it.RunID]
		e := runs[o]
		if e == nil {
			e = &entry{}
			runs[o] = e
		}
		switch it.Type {
		case agent.ItemUserMessage:
			var um agent.UserMessage
			if json.Unmarshal(it.Payload, &um) == nil && e.asked == "" && !um.Removed {
				e.asked = um.Text
			}
		case agent.ItemAssistantMessage:
			var am agent.AssistantMessage
			if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
				e.answered = am.Text
			}
		}
	}
	var sb strings.Builder
	sb.WriteString(b.t.Digest)
	for o := b.t.DigestTo + 1; o <= upTo; o++ {
		e := runs[o]
		if e == nil || (e.asked == "" && e.answered == "") {
			continue
		}
		label := ""
		for _, r := range b.runs {
			if r.Ordinal == o {
				label = agentLabel(r.Agent, r.Model)
			}
		}
		fmt.Fprintf(&sb, "Run %d (%s): asked %q; answered %q\n", o, label, digestClip(e.asked, 300), digestClip(e.answered, 600))
	}
	d := sb.String()
	if len(d) > DigestMax {
		d = "…" + d[len(d)-DigestMax:]
	}
	b.t.Digest, b.t.DigestTo = d, upTo
	return nil
}

func digestClip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

// compactedSince reports whether an agent compacted its context in a run
// after ordinal after (T3's rule: a session that another engine compacted
// past is not resumed; it starts fresh with a handoff).
func (b *batch) compactedSince(after int) (bool, error) {
	ordinal := map[string]int{}
	for _, r := range b.runs {
		if r.Ordinal > after {
			ordinal[r.ID] = r.Ordinal
		}
	}
	items, err := b.coveredItems(ordinal)
	if err != nil {
		return false, err
	}
	for _, it := range items {
		if it.Type == agent.ItemCompaction {
			return true, nil
		}
	}
	return false, nil
}
