package threads

// The rolling digest (P4): long chats hand over cheaply. A full handoff
// (a new session for an agent: switch.go addHandoff) carries a text digest
// of the older runs (what was asked and finally answered, built here from
// the transcript, no model) and the recent runs in full. The digest is
// extended when DigestEvery runs have passed it, or when the runs it does
// not cover would not fit the handoff's budget; it keeps DigestMax bytes: the
// chat's beginning and its newest runs (trimDigest).

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	ho "github.com/martoast/papaya/internal/threads/handoff"
)

const (
	// DigestEvery is how many runs past the digest trigger extending it.
	DigestEvery = 8
	// DigestKeepRecent is how many of the newest runs stay out of the
	// digest, handed over in full.
	DigestKeepRecent = 4
	// DigestMax bounds the digest (its newest part is kept).
	DigestMax = 24 << 10
	// DigestHead is how much of the chat's beginning a trimmed digest keeps:
	// what the person first asked for.
	DigestHead = 4 << 10
)

// extendDigest brings the thread's digest up to run ordinal upTo.
func (b *batch) extendDigest(upTo int) error {
	if upTo <= b.t.DigestTo {
		return nil
	}
	lines, err := b.digestLines(b.t.DigestTo, upTo)
	if err != nil {
		return err
	}
	b.t.Digest, b.t.DigestTo = trimDigest(b.t.Digest+lines, DigestMax), upTo
	return nil
}

// digestLines is one line for each run after ordinal after, up to upTo: all
// the person said in it (also while the agent worked), what they answered
// when asked, and the agent's last answer.
func (b *batch) digestLines(after, upTo int) (string, error) {
	ordinal := map[string]int{}
	label := map[int]string{}
	for _, r := range b.runs {
		if r.Ordinal > after && r.Ordinal <= upTo {
			ordinal[r.ID] = r.Ordinal
			label[r.Ordinal] = agentLabel(r.Agent, r.Model)
		}
	}
	items, err := b.coveredItems(ordinal)
	if err != nil {
		return "", err
	}
	type entry struct {
		asked, chosen []string
		answered      string
	}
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
			if json.Unmarshal(it.Payload, &um) != nil || um.Removed || strings.TrimSpace(um.Text) == "" {
				continue
			}
			text, n := um.Text, 300
			if um.Sender.Kind == agent.OriginAgent {
				text = "(from agent " + um.Sender.Name + ") " + text
				if len(e.asked) > 0 {
					n = 120 // the person's words come first
				}
			}
			e.asked = append(e.asked, fmt.Sprintf("%q", digestClip(text, n)))
		case agent.ItemQuestion:
			var q agent.Question
			if json.Unmarshal(it.Payload, &q) == nil {
				if t := ho.QuestionText(q); t != "" {
					e.chosen = append(e.chosen, fmt.Sprintf("%q", digestClip(t, 300)))
				}
			}
		case agent.ItemAssistantMessage:
			var am agent.AssistantMessage
			if json.Unmarshal(it.Payload, &am) == nil && strings.TrimSpace(am.Text) != "" {
				e.answered = am.Text
			}
		}
	}
	var sb strings.Builder
	for o := after + 1; o <= upTo; o++ {
		e := runs[o]
		if e == nil || (len(e.asked) == 0 && len(e.chosen) == 0 && e.answered == "") {
			continue
		}
		fmt.Fprintf(&sb, "Run %d (%s): asked %s", o, label[o], digestJoin(e.asked, ", then ", 1500))
		if len(e.chosen) > 0 {
			fmt.Fprintf(&sb, "; question %s", digestJoin(e.chosen, ", then ", 900))
		}
		fmt.Fprintf(&sb, "; answered %q\n", digestClip(e.answered, 600))
	}
	return sb.String(), nil
}

// digestJoin joins parts within about n bytes, dropping from the middle: how
// a run began and how it ended up matter most.
func digestJoin(parts []string, sep string, n int) string {
	if len(parts) == 0 {
		return `""`
	}
	size := 0
	for _, p := range parts {
		size += len(p) + len(sep)
	}
	dropped := 0
	for size > n && len(parts) > 2 {
		size -= len(parts[1]) + len(sep)
		parts = append(parts[:1:1], parts[2:]...)
		dropped++
	}
	if dropped > 0 {
		parts = append([]string{parts[0], fmt.Sprintf("(%d more)", dropped)}, parts[1:]...)
	}
	return strings.Join(parts, sep)
}

// digestGap begins the line that stands for the runs a digest left out.
const digestGap = "(Left out here"

// trimDigest keeps a digest within n bytes by whole lines: how the chat
// began (DigestHead) and its newest runs, with a line saying which runs in
// between were left out and where to read them.
func trimDigest(d string, n int) string {
	if len(d) <= n {
		return d
	}
	lines := strings.SplitAfter(strings.TrimRight(d, "\n")+"\n", "\n")
	lines = lines[:len(lines)-1]
	head := 0
	if gap := slices.IndexFunc(lines, func(l string) bool { return strings.HasPrefix(l, digestGap) }); gap >= 0 {
		// Trimmed before: what was kept of the beginning stays.
		head = gap
		lines = slices.Delete(lines, gap, gap+1)
	} else {
		for size := 0; head < len(lines) && size+len(lines[head]) <= DigestHead; head++ {
			size += len(lines[head])
		}
	}
	const gapRoom = 160
	size := gapRoom
	for _, l := range lines[:head] {
		size += len(l)
	}
	from := len(lines)
	for from > head && size+len(lines[from-1]) <= n {
		from--
		size += len(lines[from])
	}
	first, last := 1, 0
	if head > 0 {
		first = digestRun(lines[head-1]) + 1
	}
	if from < len(lines) {
		last = digestRun(lines[from]) - 1
	} else if len(lines) > 0 {
		last = digestRun(lines[len(lines)-1])
	}
	return strings.Join(lines[:head], "") +
		fmt.Sprintf("%s: runs %d to %d. Read them with your chat_history tool.)\n", digestGap, first, last) +
		strings.Join(lines[from:], "")
}

// digestRun is the run number a digest line begins with.
func digestRun(line string) int {
	n := 0
	_, _ = fmt.Sscanf(line, "Run %d ", &n)
	return n
}

func digestClip(s string, n int) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}
