package httpapi

import (
	"context"
	"errors"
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
	items, partial, err := b.chatItems(ctx, me.ID, historyMaxItems)
	if err != nil {
		return "", err
	}
	runs, err := b.s.chat.opts.Store.ListRuns(ctx, me.ID)
	if err != nil {
		return "", err
	}
	hr := make([]ho.HistoryRun, 0, len(runs))
	for _, r := range runs {
		hr = append(hr, ho.HistoryRun{ID: r.ID, Ordinal: r.Ordinal, Label: engineLabel(r.Agent, r.Model)})
	}
	return ho.History(me.ID, items, hr, q, partial)
}

// stateMaxItems bounds what chat_state reads of a chat, newest first.
const stateMaxItems = 3000

// ChatState answers chat_state: it replaces the notes when given, or says
// what the next model would read first.
func (b peerBackend) ChatState(ctx context.Context, me agent.Thread, notes *string) (string, error) {
	if notes != nil {
		sc, err := b.ownerScope(me)
		if err != nil {
			return "", err
		}
		ack := b.s.chat.opts.Manager.Do(ctx, agentCaller(me, sc, agent.ModeAuto), agent.ClientCommand{
			Type: agent.CmdThreadSet, ClientID: clientID(), ThreadID: me.ID, Notes: notes,
		})
		if !ack.OK {
			return "", errors.New(cmpOr(ack.Error, "the notes were not saved"))
		}
		return "notes saved; any model that takes this chat over reads them first", nil
	}
	st := b.s.chat.opts.Store
	t, err := st.GetThread(ctx, me.ID)
	if err != nil {
		return "", err
	}
	items, _, err := b.chatItems(ctx, me.ID, stateMaxItems)
	if err != nil {
		return "", err
	}
	runs, err := st.ListRuns(ctx, me.ID)
	if err != nil {
		return "", err
	}
	last := 0
	for _, r := range runs {
		last = max(last, r.Ordinal)
	}
	if s := ho.State(t, items, last); s != "" {
		return s, nil
	}
	return "Nothing is kept yet: write the notes with notes.", nil
}

// chatItems reads a chat's newest items, about limit of them, oldest first;
// partial when older ones were left out.
func (b peerBackend) chatItems(ctx context.Context, id string, limit int) ([]agent.Item, bool, error) {
	st := b.s.chat.opts.Store
	var pages [][]agent.Item
	n, cursor, partial := 0, "", false
	for {
		page, next, err := st.ListItems(ctx, id, 1000, cursor)
		if err != nil {
			return nil, false, err
		}
		pages = append(pages, page)
		n += len(page)
		if next == "" {
			break
		}
		if n >= limit {
			partial = true
			break
		}
		cursor = next
	}
	items := make([]agent.Item, 0, n)
	for _, p := range slices.Backward(pages) {
		items = append(items, p...)
	}
	return items, partial, nil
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
