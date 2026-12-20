package httpapi

import (
	"context"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	ho "github.com/martoast/papaya/internal/threads/handoff"
)

// historyMaxItems bounds how much of a chat chat_history loads, newest first.
const historyMaxItems = 20_000

// History answers chat_history for the calling chat, from its own items
// (internal/peers/history.go). me is the connection's thread: an agent reads
// only the chat it runs in.
func (b peerBackend) History(ctx context.Context, me agent.Thread, q ho.HistoryQuery) (string, error) {
	st := b.s.chat.opts.Store
	var pages [][]agent.Item
	n, cursor, partial := 0, "", false
	for {
		page, next, err := st.ListItems(ctx, me.ID, 1000, cursor)
		if err != nil {
			return "", err
		}
		pages = append(pages, page)
		n += len(page)
		if next == "" {
			break
		}
		if n >= historyMaxItems {
			partial = true
			break
		}
		cursor = next
	}
	items := make([]agent.Item, 0, n)
	for _, p := range slices.Backward(pages) {
		items = append(items, p...)
	}
	runs, err := st.ListRuns(ctx, me.ID)
	if err != nil {
		return "", err
	}
	hr := make([]ho.HistoryRun, 0, len(runs))
	for _, r := range runs {
		hr = append(hr, ho.HistoryRun{ID: r.ID, Ordinal: r.Ordinal, Label: engineLabel(r.Agent, r.Model)})
	}
	return ho.History(me.ID, items, hr, q, partial)
}

// engineLabel names who answered a run: "Claude (opus)".
func engineLabel(kind, model string) string {
	if kind == "" {
		return ""
	}
	name := map[string]string{agent.KindClaude: "Claude", agent.KindCodex: "Codex"}[kind]
	if name == "" {
		name = strings.ToUpper(kind[:1]) + kind[1:]
	}
	if model != "" && model != "default" {
		return name + " (" + model + ")"
	}
	return name
}
