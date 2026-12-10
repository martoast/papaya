package httpapi_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// The Conductor's memory: seeded from its ledger on first use; a fact it
// remembers is recalled, a keyed fact replaces the old value (newest wins),
// spellings of a known name are one entity, relations answer; each person's
// memory is their own; another agent has no memory tools.
func TestConductorMemory(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond := func() agent.Thread { th, _ := f.mem.GetThread(context.Background(), condID); return th }

	// The ledger exists before the memory is first opened: it seeds it.
	text, isErr := f.mcp(cond(), "ledger_set", map[string]any{"intents": []string{}, "standing": []string{"Deploy Papaya once the tests pass"}, "aliases": map[string]string{}, "agents": map[string]string{"Neon": "builds the landing pages, slow on CSS"}})
	require.False(t, isErr, text)

	text, isErr = f.mcp(cond(), "memory_recall", map[string]any{"query": "deploy Papaya"})
	require.False(t, isErr, text)
	require.Contains(t, text, "once the tests pass", "the standing instruction was not seeded")
	text, _ = f.mcp(cond(), "memory_timeline", map[string]any{"name": "Neon"})
	require.Contains(t, text, "slow on CSS", "the agent note was not seeded")

	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "Casa Lux", "type": "project", "fact": "Casa Lux launch deadline is March 3.", "key": "deadline", "date": "2026-12-01",
		"relations": []map[string]any{{"rel": "built_by", "name": "Neon", "type": "agent"}}})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "casa lux", "type": "project", "fact": "Casa Lux launch deadline moved to March 20.", "key": "deadline", "date": "2026-12-10"})
	require.False(t, isErr, text)
	require.Contains(t, text, "replaces")

	text, _ = f.mcp(cond(), "memory_recall", map[string]any{"query": "when is the Casa Lux deadline"})
	require.Contains(t, text, "March 20")
	require.NotContains(t, text, "March 3.", "a replaced value recalled as current")
	require.LessOrEqual(t, len(text), 1400, "recall over budget")

	text, _ = f.mcp(cond(), "memory_resolve", map[string]any{"name": "Casa Lus"})
	require.Contains(t, text, "Casa Lux", "a close spelling did not resolve")
	text, _ = f.mcp(cond(), "memory_related", map[string]any{"name": "Neon", "rel": "built_by", "direction": "in"})
	require.Contains(t, text, "Casa Lux")

	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "x"})
	require.True(t, isErr, "a fact-less remember was kept: %s", text)

	// Alice's Conductor sees none of it.
	code, body, _ := f.call(alicePhone, "POST", "/api/threads", map[string]any{"agent": agent.KindClaude, "cwd": "/work/alice", "machine": "spare", "conductor": true}, "")
	var am map[string]any
	require.NoErrorf(t, json.Unmarshal(body, &am), "%s", body)
	require.Equalf(t, 201, code, "%s", body)
	hers, _ := f.mem.GetThread(context.Background(), am["id"].(string))
	text, isErr = f.mcp(hers, "memory_recall", map[string]any{"query": "Casa Lux deadline"})
	require.False(t, isErr, text)
	require.NotContains(t, text, "March")

	// A worker chat has no memory tools.
	worker := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	_, isErr = f.mcp(worker, "memory_recall", map[string]any{"query": "Casa Lux"})
	require.True(t, isErr, "a worker read the Conductor's memory")
}
