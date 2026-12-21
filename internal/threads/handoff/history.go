package handoff

// History answers chat_history (internal/peers): an agent reads its own
// chat's whole conversation on demand. A handoff stays small (the digest and
// the newest runs, command output cut to its end); what it left out, or what
// an agent that held the chat all along has compacted away, is here in full:
// every message, a command's whole stored output, a file change's diff, a
// tool's input and result.
//
// Four ways in: an outline of the messages (paged with Before), one message
// with everything done in it (Message), one item in full (Item, paged with
// Offset), and a search (Query). Pure: the backend gives it the items.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
)

const (
	// HistoryBytes bounds one answer.
	HistoryBytes = 48_000
	// OutlinePage is how many messages an outline lists.
	OutlinePage = 30
	// SearchHits is how many matches a search returns.
	SearchHits = 20
	snippetSide = 160
	lineCut     = 200
)

// HistoryRun is one run of the chat: its id, number and who answered it.
type HistoryRun struct {
	ID      string
	Ordinal int
	Label   string // "Claude (opus)"
}

// HistoryQuery is what the agent asked for; at most one of Query, Message
// and Item is set (none: the outline).
type HistoryQuery struct {
	Query   string
	Message int
	Item    string
	Offset  int
	Before  int
}

// History renders the answer. items are the chat's, oldest first; Partial
// says older ones were not loaded.
func History(threadID string, items []agent.Item, runs []HistoryRun, q HistoryQuery, partial bool) (string, error) {
	in := Input{ThreadID: threadID, RunOrdinal: map[string]int{}, RunAgent: map[string]string{}}
	for _, r := range runs {
		in.RunOrdinal[r.ID] = r.Ordinal
		in.RunAgent[r.ID] = r.Label
	}
	var entries []entry
	for i, it := range items {
		e, ok := renderItem(in, it, true)
		if !ok {
			continue
		}
		e.idx = i
		entries = append(entries, e)
	}
	note := ""
	if partial {
		note = "(Only the newest part of this chat could be loaded.)\n"
	}
	switch {
	case q.Item != "":
		return historyItem(entries, q.Item, q.Offset)
	case q.Message > 0:
		return note + historyMessage(in, items, entries, q.Message), nil
	case strings.TrimSpace(q.Query) != "":
		return note + historySearch(in, items, entries, strings.TrimSpace(q.Query)), nil
	default:
		return note + historyOutline(in, items, entries, q.Before), nil
	}
}

func historyItem(entries []entry, id string, offset int) (string, error) {
	i := slices.IndexFunc(entries, func(e entry) bool { return e.id == id })
	if i < 0 {
		return "", fmt.Errorf("no item %q in this chat (or it holds nothing to read)", id)
	}
	e := entries[i]
	text := e.text
	if offset < 0 || offset > len(text) {
		return "", fmt.Errorf("offset %d is past the item's end (%d bytes)", offset, len(text))
	}
	end := min(len(text), offset+HistoryBytes)
	if end < len(text) {
		end = max(offset+1, runeStart(text, end))
	}
	var b strings.Builder
	b.WriteString(e.head)
	if offset > 0 || end < len(text) {
		fmt.Fprintf(&b, " bytes %d-%d of %d", offset, end, len(text))
	}
	b.WriteString("\n")
	b.WriteString(text[offset:end])
	if end < len(text) {
		fmt.Fprintf(&b, "\n(more: call again with offset %d)", end)
	}
	return b.String(), nil
}

func historyMessage(in Input, items []agent.Item, entries []entry, n int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Message %d of this chat", n)
	if who := runLabel(in, n); who != "" {
		fmt.Fprintf(&b, ", answered by %s", who)
	}
	b.WriteString(":\n")
	found, cut := false, 0
	for _, e := range entries {
		if in.RunOrdinal[items[e.idx].RunID] != n {
			continue
		}
		found = true
		if b.Len()+len(e.head)+len(e.text)+2 > HistoryBytes {
			// Too long to show whole: named, to be read with item.
			fmt.Fprintf(&b, "%s (%d bytes; read it with item)\n", e.head, len(e.text))
			cut++
			continue
		}
		b.WriteString(e.head + "\n" + e.text + "\n\n")
	}
	if !found {
		return fmt.Sprintf("Message %d has nothing to read (no such message, or only notices).", n)
	}
	if cut > 0 {
		fmt.Fprintf(&b, "(%d items were too long to show here: read them with item)\n", cut)
	}
	return strings.TrimRight(b.String(), "\n")
}

func historySearch(in Input, items []agent.Item, entries []entry, query string) string {
	needle := strings.ToLower(query)
	var b strings.Builder
	hits := 0
	for i := len(entries) - 1; i >= 0 && hits < SearchHits; i-- {
		e := entries[i]
		at := strings.Index(strings.ToLower(e.text), needle)
		if len(strings.ToLower(e.text)) != len(e.text) {
			// Lower-casing changed the byte offsets: match the case given.
			at = strings.Index(e.text, query)
		}
		if at < 0 {
			continue
		}
		hits++
		from, to := max(0, at-snippetSide), min(len(e.text), at+len(needle)+snippetSide)
		from, to = runeStart(e.text, from), runeStart(e.text, to)
		snip := strings.ReplaceAll(e.text[from:to], "\n", " ⏎ ")
		if from > 0 {
			snip = "…" + snip
		}
		if to < len(e.text) {
			snip += "…"
		}
		fmt.Fprintf(&b, "%s %s\n", e.head, snip)
	}
	if hits == 0 {
		return fmt.Sprintf("Nothing in this chat matches %q.", query)
	}
	head := fmt.Sprintf("%d matches for %q, newest first", hits, query)
	if hits == SearchHits {
		head += " (the first 20; search for something narrower to see older ones)"
	}
	return head + ". Read one in full with item, or its whole message with message:\n" + strings.TrimRight(b.String(), "\n")
}

func historyOutline(in Input, items []agent.Item, entries []entry, before int) string {
	type msg struct {
		n          int
		ask, reply string
	}
	byRun := map[int]*msg{}
	var order []int
	for _, e := range entries {
		n := in.RunOrdinal[items[e.idx].RunID]
		if n == 0 || (before > 0 && n >= before) {
			continue
		}
		m := byRun[n]
		if m == nil {
			m = &msg{n: n}
			byRun[n] = m
			order = append(order, n)
		}
		switch {
		case e.role == "user" && m.ask == "":
			who := strings.TrimSuffix(strings.SplitN(strings.TrimPrefix(e.head, "["), ";", 2)[0], "]")
			m.ask = who + ": " + oneLine(e.text)
		case e.role == "assistant":
			m.reply = oneLine(e.text) // the last answer of the message
		}
	}
	slices.Sort(order)
	if len(order) == 0 {
		return "This chat has no messages to list yet."
	}
	older := 0
	if len(order) > OutlinePage {
		older = len(order) - OutlinePage
		order = order[older:]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "This chat's messages %d-%d", order[0], order[len(order)-1])
	if older > 0 {
		fmt.Fprintf(&b, " (%d older: call again with before %d)", older, order[0])
	}
	b.WriteString(". Read one whole with message, search with query:\n")
	for _, n := range order {
		m := byRun[n]
		fmt.Fprintf(&b, "#%d %s\n", n, cmpOr(m.ask, "(no message text)"))
		if m.reply != "" {
			who := runLabel(in, n)
			fmt.Fprintf(&b, "   → %s: %s\n", cmpOr(who, "assistant"), m.reply)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func runLabel(in Input, n int) string {
	for id, o := range in.RunOrdinal {
		if o == n {
			return in.RunAgent[id]
		}
	}
	return ""
}

func oneLine(s string) string { return oneLineN(s, lineCut) }

func oneLineN(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		s = s[:runeStart(s, n)] + "…"
	}
	return s
}

// runeStart moves i back to the start of the UTF-8 sequence it falls in.
func runeStart(s string, i int) int {
	for i > 0 && i < len(s) && s[i]&0xC0 == 0x80 {
		i--
	}
	return i
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
