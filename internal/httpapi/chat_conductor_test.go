package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
)

// mcp calls a peers tool as thread th and returns its text and error flag.
func (f *chatFix) mcp(th agent.Thread, tool string, args any) (string, bool) {
	f.t.Helper()
	th, err := f.mem.GetThread(context.Background(), th.ID)
	require.NoError(f.t, err)
	a, _ := json.Marshal(args)
	raw := f.chat.HandleMCP(context.Background(), th, json.RawMessage(fmt.Sprintf(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, a)))
	var m struct {
		Result *struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		} `json:"result"`
		Error *struct{ Message string } `json:"error"`
	}
	require.NoErrorf(f.t, json.Unmarshal(raw, &m), "%s", raw)
	if m.Error != nil {
		return m.Error.Message, true
	}
	return m.Result.Content[0].Text, m.Result.IsError
}

func (f *chatFix) createConductor(cookie string) (int, map[string]any) {
	f.t.Helper()
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]any{
		"agent": agent.KindClaude, "cwd": "/work/project", "machine": "box", "conductor": true}, cookie)
	var m map[string]any
	require.NoErrorf(f.t, json.Unmarshal(body, &m), "%s", body)
	return code, m
}

// One Conductor per person; it is named "Conductor"; its tools see only
// its owner's chats; its ledger round-trips and is capped.
func TestConductorCreateScopeAndLedger(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, m := f.createConductor(phone)
	require.Equalf(t, http.StatusCreated, code, "%v", m)
	require.Equal(t, "Conductor", m["name"])
	require.Equal(t, true, m["conductor"])
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)

	code, m = f.createConductor(phone)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "conductor_exists", m["code"])
	require.Equal(t, cond.ID, m["threadId"])

	plain := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "Builder"})
	f.putThread(agent.Thread{ID: "alice-1", Owner: alice, Name: "AliceWork", MachineName: "box", Agent: agent.KindClaude, Status: agent.ThreadIdle, Cwd: "/w"})

	txt, isErr := f.mcp(cond, "overview", map[string]any{})
	require.False(t, isErr, txt)
	require.Contains(t, txt, `"Builder"`)
	require.NotContains(t, txt, "AliceWork", "a teammate's chat")
	_, v := f.chat.Overview(context.Background(), root)
	txt, _ = f.mcp(cond, "overview", map[string]any{"since": v})
	require.Contains(t, txt, "No changes since version")

	list, _ := f.mcp(cond, "list_agents", map[string]any{})
	require.NotContains(t, list, "AliceWork", "the Conductor's peers scope is its owner's own")

	txt, isErr = f.mcp(plain, "overview", map[string]any{})
	require.True(t, isErr, "overview outside a Conductor: %s", txt)

	txt, isErr = f.mcp(cond, "ledger_set", map[string]any{"intents": []string{"ship proof-media"}, "aliases": map[string]string{"the builder": "Builder"}})
	require.False(t, isErr, txt)
	txt, _ = f.mcp(cond, "ledger_get", map[string]any{})
	require.Contains(t, txt, "ship proof-media")
	require.Contains(t, txt, "the builder")
	_, isErr = f.mcp(cond, "ledger_set", map[string]any{"intents": []string{strings.Repeat("x", 9000)}})
	require.True(t, isErr, "an overlong entry")
	seed := f.chat.ConductorSeed(context.Background(), cond)
	require.Contains(t, seed, "ship proof-media")
	require.Contains(t, seed, `"Builder"`)
}

// watch_agent: when the watched chat's run ends, the Conductor gets a
// message from Papaya itself (a wake run) and the page a conductor.notice.
func TestConductorWatchAgent(t *testing.T) {
	httpapi.SetWatchTick(20 * time.Millisecond)
	t.Cleanup(func() { httpapi.SetWatchTick(2 * time.Second) })
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, m := f.createConductor(phone)
	require.Equal(t, http.StatusCreated, code)
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)
	f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "Builder"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	txt, isErr := f.mcp(cond, "send_message", map[string]any{"to": "Builder", "text": "build it"})
	require.False(t, isErr, txt)
	var d struct{ RunID string }
	require.NoError(t, json.Unmarshal([]byte(txt), &d))
	txt, isErr = f.mcp(cond, "watch_agent", map[string]any{"name": "Builder", "runId": d.RunID})
	require.False(t, isErr, txt)

	fr := w.until(func(fr frame) bool { return fr.Type == "conductor.notice" })
	var n struct{ ThreadID, About, Kind, Text string }
	require.NoError(t, json.Unmarshal(fr.raw, &n))
	require.Equal(t, cond.ID, n.ThreadID)
	require.Equal(t, "Builder", n.About)
	require.Equal(t, "done", n.Kind)

	require.Eventually(t, func() bool {
		runs, err := f.mem.ListRuns(context.Background(), cond.ID)
		if err != nil {
			return false
		}
		for _, r := range runs {
			if r.Origin == agent.OriginWake {
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "no wake run on the Conductor")
	items, _, err := f.mem.ListItems(context.Background(), cond.ID, 0, "")
	require.NoError(t, err)
	found := false
	for _, it := range items {
		if it.Type != agent.ItemUserMessage {
			continue
		}
		var um agent.UserMessage
		require.NoError(t, json.Unmarshal(it.Payload, &um))
		if um.Sender.Kind == agent.SenderSystem {
			found = true
			require.Contains(t, um.Text, "Builder")
		}
	}
	require.True(t, found, "no message from Papaya in the Conductor")

	_, isErr = f.mcp(cond, "watch_agent", map[string]any{"name": "Nobody"})
	require.True(t, isErr)
}
