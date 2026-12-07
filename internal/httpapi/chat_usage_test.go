package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/usage"
)

// limitAgent is echoAgent that reports Claude's rate_limit_event (as
// recorded from Claude Code) before each answer.
func limitAgent() func(json.RawMessage) []json.RawMessage {
	echo := echoAgent()
	return func(line json.RawMessage) []json.RawMessage {
		out := echo(line)
		var m struct{ Type string }
		_ = json.Unmarshal(line, &m)
		if m.Type != "user" || len(out) == 0 {
			return out
		}
		ev := jsonLine(map[string]any{"type": "rate_limit_event", "rate_limit_info": map[string]any{
			"status": "allowed", "resetsAt": 1796418000, "rateLimitType": "seven_day",
			"unifiedWindows": map[string]any{"seven_day": map[string]any{"utilization": 0.53, "resetsAt": 1796418000}},
		}})
		return append([]json.RawMessage{out[0], ev}, out[1:]...)
	}
}

// An agent's reported limits land on the account its chat runs on; admins
// get every account's limits in their hello and in "usage" frames; members
// get none (the hub's accounts are the admin's).
func TestUsageReachesAdminsOnly(t *testing.T) {
	var f *chatFix
	st := usage.NewStore(func() {
		if f != nil && f.chat != nil {
			f.chat.UsageChanged()
		}
	})
	f = newChatFix(t, fixOpts{script: limitAgent(), usage: st})
	rootS := f.bootstrap()
	aliceS := f.person(alicePhone)
	wRoot := f.dial(rootPhone, dialOpts{cookie: rootS})
	wAlice := f.dial(alicePhone, dialOpts{cookie: aliceS})
	require.NotEmpty(t, wRoot.hello.Capabilities.Usage, "the admin's hello has the usage")
	require.Empty(t, wAlice.hello.Capabilities.Usage, "a member's hello has none")

	th := f.createThread(rootPhone, rootS, map[string]string{"machine": "box"})
	ack := wRoot.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "hi"})
	require.True(t, ack.OK, "%s", ack.raw)

	fr := wRoot.until(func(fr frame) bool { return fr.Type == agent.FrameUsage })
	var got struct {
		Usage map[string]usage.Limits `json:"usage"`
	}
	require.NoError(t, json.Unmarshal(fr.raw, &got))
	l, ok := got.Usage[usage.MachineKey("box", agent.KindClaude)]
	require.True(t, ok, "keyed by the machine's own sign-in: %v", got.Usage)
	require.Len(t, l.Windows, 1)
	require.Equal(t, "seven_day", l.Windows[0].ID)
	require.InDelta(t, 53, l.Windows[0].UsedPercent, 0.001)
	require.Equal(t, int64(1796418000000), l.Windows[0].ResetsAt)

	code, body, _ := f.call(rootPhone, "GET", "/api/chat/usage", nil, rootS)
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(body), "seven_day")
	code, _, _ = f.call(alicePhone, "GET", "/api/chat/usage", nil, aliceS)
	require.Equal(t, http.StatusForbidden, code)
	code, _, _ = f.call(alicePhone, "POST", "/api/chat/usage/refresh", nil, aliceS)
	require.Equal(t, http.StatusForbidden, code)
	noFrame(t, wAlice, 500*time.Millisecond, func(fr frame) bool { return fr.Type == agent.FrameUsage })
}

// A chat on a hub account reports under that account's key.
func TestUsageKeyFollowsTheAccount(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	require.Equal(t, "hub:acct1", f.chat.UsageKey(agent.Thread{Account: agent.HubAccountPrefix + "acct1", Agent: agent.KindClaude}))
	k := f.chat.UsageKey(agent.Thread{Machine: "node:nBox", Agent: agent.KindCodex})
	require.True(t, strings.HasPrefix(k, "machine:") && strings.HasSuffix(k, ":codex"), k)
}
