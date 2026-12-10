package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/stretchr/testify/require"
)

// The Conductor's memory: seeded once from a snapshot of its ledger, each
// line tagged with its origin (a proposal never reads as the person's
// instruction); a remembered fact is recalled as the Conductor's note; a
// keyed fact replaces the old value; a known name's other spelling is the
// same entity; relations answer; each person's memory is their own; a
// worker has no memory tools.
func TestConductorMemory(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond := func() agent.Thread { th, _ := f.mem.GetThread(context.Background(), condID); return th }

	// The ledger exists before the memory is first opened: it seeds it.
	text, isErr := f.mcp(cond(), "ledger_set", map[string]any{"intents": []string{}, "standing": []string{"Deploy Papaya once the tests pass"},
		"aliases": map[string]string{}, "agents": map[string]string{"Neon": "builds the landing pages, slow on CSS"}, "proposals": []string{"Always ping Henry before restarting the box"}})
	require.False(t, isErr, text)

	text, isErr = f.mcp(cond(), "memory_recall", map[string]any{"query": "deploy Papaya"})
	require.False(t, isErr, text)
	require.Contains(t, text, "(ledger snapshot: a standing instruction; the ledger is current)")
	require.Contains(t, text, "once the tests pass", "the standing instruction was not seeded")
	text, _ = f.mcp(cond(), "memory_recall", map[string]any{"query": "ping Henry restarting"})
	require.Contains(t, text, "UNCONFIRMED proposal, not the person's instruction) ")
	text, _ = f.mcp(cond(), "memory_timeline", map[string]any{"name": "Neon"})
	require.Contains(t, text, "slow on CSS", "the agent note was not seeded")

	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "Casa Lux", "type": "project", "fact": "Casa Lux launch deadline is March 3.", "key": "deadline", "date": "2026-12-01",
		"source": "Alex in this chat", "relations": []map[string]any{{"rel": "built_by", "name": "Neon", "type": "agent"}}})
	require.False(t, isErr, text)
	require.Contains(t, text, "(new)")
	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "casa lux", "type": "project", "fact": "Casa Lux launch deadline moved to March 20.", "key": "deadline", "date": "2026-12-10"})
	require.False(t, isErr, text)
	require.Contains(t, text, "replaces")
	text, _ = f.mcp(cond(), "memory_remember", map[string]any{"name": "Casa Lux", "fact": "Casa Lux launch deadline was Feb 1 at first.", "key": "deadline", "date": "2026-11-01"})
	require.Contains(t, text, "an earlier value", "an older backfill became current")

	text, _ = f.mcp(cond(), "memory_recall", map[string]any{"query": "when is the Casa Lux deadline"})
	require.Contains(t, text, "March 20")
	require.Contains(t, text, "(your note)")
	require.NotContains(t, text, "March 3.", "a replaced value recalled as current")
	require.NotContains(t, text, "Feb 1", "an older value recalled as current")
	require.LessOrEqual(t, len(text), 1400, "recall over budget")
	text, _ = f.mcp(cond(), "memory_recall", map[string]any{"query": "Casa Lux deadline", "history": true})
	require.Contains(t, text, "(your note, citing Alex in this chat)")

	text, _ = f.mcp(cond(), "memory_resolve", map[string]any{"name": "Casa Lus"})
	require.Contains(t, text, "* Casa Lux (project", "a close spelling did not resolve, or the name was rewritten")
	text, _ = f.mcp(cond(), "memory_related", map[string]any{"name": "Neon", "rel": "built_by", "direction": "in"})
	require.Contains(t, text, "Casa Lux")

	// A name two entities share is refused until the type says which.
	_, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "Neon", "type": "company", "fact": "Neon is also a sign maker in town."})
	require.False(t, isErr)
	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "Neon", "fact": "Neon finished the hero section."})
	require.True(t, isErr, text)
	require.Contains(t, text, "names more than one")
	text, isErr = f.mcp(cond(), "memory_remember", map[string]any{"name": "Neon", "type": "agent", "fact": "Neon finished the hero section."})
	require.False(t, isErr, text)

	for name, args := range map[string]map[string]any{
		"no fact":  {"name": "x"},
		"bad date": {"name": "x", "fact": "y", "date": "next tuesday"},
		"bad kind": {"name": "x", "fact": "y", "kind": "standing"},
		"too long": {"name": "x", "fact": strings.Repeat("y", 1001)},
		"aliases":  {"name": "x", "fact": "y", "aliases": strings.Split(strings.Repeat("a,", 17), ",")},
	} {
		text, isErr = f.mcp(cond(), "memory_remember", args)
		require.Truef(t, isErr, "%s was kept: %s", name, text)
	}

	// Alice's Conductor sees none of it, and her store is her own file.
	code, body, _ := f.call(alicePhone, "POST", "/api/threads", map[string]any{"agent": agent.KindClaude, "cwd": "/work/alice", "machine": "spare", "conductor": true}, "")
	require.Equalf(t, 201, code, "%s", body)
	var am map[string]any
	require.NoError(t, json.Unmarshal(body, &am))
	hers, _ := f.mem.GetThread(context.Background(), am["id"].(string))
	text, isErr = f.mcp(hers, "memory_recall", map[string]any{"query": "Casa Lux deadline"})
	require.False(t, isErr, text)
	require.NotContains(t, text, "March")
	files, _ := filepath.Glob(filepath.Join(f.stateDir, "memory-*.db"))
	require.Len(t, files, 2)

	// A worker chat has no memory tools.
	worker := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	_, isErr = f.mcp(worker, "memory_recall", map[string]any{"query": "Casa Lux"})
	require.True(t, isErr, "a worker read the Conductor's memory")
}

// A Conductor on a machine its owner may no longer use reads and writes
// nothing of their memory, before the store was ever opened and after.
func TestConductorMemoryFollowsMachineAccess(t *testing.T) {
	for _, seededFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "never opened", true: "opened"}[seededFirst], func(t *testing.T) {
			emb := &countingEmbedder{}
			f := newChatFix(t, fixOpts{script: holdAgent(), extra: func(o *httpapi.ChatOptions) { o.Embedder = emb }})
			rootS := f.bootstrap()
			aliceS := f.person(alicePhone)
			code, body, _ := f.call(alicePhone, "POST", "/api/threads", map[string]any{"machine": "box", "agent": agent.KindClaude, "cwd": "/work/c", "conductor": true}, aliceS)
			require.Equalf(t, http.StatusCreated, code, "%s", body)
			var cond agent.Thread
			require.NoError(t, json.Unmarshal(body, &cond))
			if seededFirst {
				text, isErr := f.mcp(cond, "memory_remember", map[string]any{"name": "Casa Lux", "fact": "Casa Lux ships in March."})
				require.False(t, isErr, text)
				text, isErr = f.mcp(cond, "memory_recall", map[string]any{"query": "Casa Lux"})
				require.False(t, isErr, text)
				require.Positive(t, emb.queries.Load(), "the counter sees an allowed query")
			}
			code, body, _ = f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
				{Login: alice, Machines: []string{"spare"}}, {Login: bob, Machines: []string{"bobbox"}}}}, rootS)
			require.Equalf(t, http.StatusOK, code, "%s", body)
			emb.queries.Store(0)
			text, isErr := f.mcp(cond, "memory_recall", map[string]any{"query": "Casa Lux"})
			require.True(t, isErr, text)
			require.Zero(t, emb.queries.Load(), "a revoked Conductor's query reached the embedder")
			require.NotContains(t, text, "March")
			text, isErr = f.mcp(cond, "memory_remember", map[string]any{"name": "Casa Lux", "fact": "Casa Lux ships in April."})
			require.True(t, isErr, text)
			if !seededFirst {
				files, _ := filepath.Glob(filepath.Join(f.stateDir, "memory-*.db"))
				require.Empty(t, files, "a revoked Conductor opened a store")
			}
		})
	}
}

// A store whose seed failed (the ledger unreadable) has no seed marker
// and is seeded on a later call; a store file bound to someone else is not
// opened for another login.
func TestConductorMemorySeedRetriesAndBinding(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	text, isErr := f.mcp(cond, "ledger_set", map[string]any{"intents": []string{}, "standing": []string{"Keep replies short"}, "aliases": map[string]string{}})
	require.False(t, isErr, text)

	httpapi.SetLedgerReadErr(f.chat, true)
	text, isErr = f.mcp(cond, "memory_recall", map[string]any{"query": "replies short"})
	require.False(t, isErr, text)
	require.NotContains(t, text, "Keep replies short")
	httpapi.SetLedgerReadErr(f.chat, false)
	text, _ = f.mcp(cond, "memory_recall", map[string]any{"query": "replies short"})
	require.Contains(t, text, "Keep replies short", "the failed seed was not retried")

	// Closing the Chat closes the memory: a late call opens nothing.
	require.NoError(t, f.chat.Close())
	text, isErr = f.mcp(cond, "memory_recall", map[string]any{"query": "replies short"})
	require.True(t, isErr, text)
}

// countingEmbedder counts the queries (single texts) it is asked to embed.
type countingEmbedder struct{ queries atomic.Int64 }

func (e *countingEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		if !strings.Contains(t, ": ") { // facts are sent as "Name: text"
			e.queries.Add(1)
		}
		out[i] = []float32{1, 0}
	}
	return out, nil
}
