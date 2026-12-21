package httpapi_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// The Conductor relays the person's go from a turn they started: the
// receiving chat reads Papaya's verified header with their words, taken from
// the store; a turn an agent joined, or one the person did not start, has no
// go to relay; send_message never carries one.
func TestRelayApproval(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	cond := func() agent.Thread {
		th, err := f.mem.GetThread(context.Background(), condID)
		require.NoError(t, err)
		return th
	}

	// No turn at all: nothing to relay.
	text, isErr := f.mcp(cond(), "relay_approval", map[string]any{"to": "builder", "text": "deploy it"})
	require.True(t, isErr, text)

	// The person's own turn.
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": condID, "text": "HOLD tell builder to deploy goals now"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return cond().ActiveRunID != "" }, 5*time.Second, 10*time.Millisecond)

	text, isErr = f.mcp(cond(), "send_message", map[string]any{"to": "builder", "text": "plain message", "mode": "queue"})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond(), "relay_approval", map[string]any{"to": "builder", "text": "Alex says go: deploy goals to main."})
	require.False(t, isErr, text)
	require.True(t, f.hubWrote(builder.ID, `Papaya verified quote, relayed by the Conductor`), "the verified header")
	require.True(t, f.hubWrote(builder.ID, `root@example.com said to their Conductor`), "who said it")
	require.True(t, f.hubWrote(builder.ID, `HOLD tell builder to deploy goals now`), "with the person's own words")
	for _, l := range f.runners.receivedLines() {
		if strings.Contains(string(l), "plain message") {
			require.NotContains(t, string(l), "Papaya verified quote", "send_message carried a stamp")
		}
	}

	// Another chat, whose turn is the person's alone (builder may still hold
	// the turn the relayed words opened: they say HOLD).
	helper := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "helper", "cwd": "/work/helper"})
	// An agent's message joins the Conductor's turn: the person's authority
	// is gone, and so is any go to relay.
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": helper.ID, "text": "HOLD work"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	b, _ := f.mem.GetThread(context.Background(), helper.ID)
	text, isErr = f.mcp(b, "send_message", map[string]any{"to": "Conductor", "text": "news from builder"})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond(), "relay_approval", map[string]any{"to": "builder", "text": "deploy again"})
	require.True(t, isErr, "relayed from a turn an agent joined: %s", text)

	// Any agent relays its person's go from a turn they started (Alex,
	// 2026-12-16): helper's turn is the person's own.
	b, _ = f.mem.GetThread(context.Background(), helper.ID)
	text, isErr = f.mcp(b, "relay_approval", map[string]any{"to": "Conductor", "text": "Alex says go"})
	require.False(t, isErr, text)
	require.True(t, f.hubWrote(condID, `Papaya verified quote, relayed by the agent `), "the verified header from an agent")
	require.True(t, f.hubWrote(condID, `said to their agent `), "who said it to whom")
	// A waiting-list decision stays the Conductor's.
	_, isErr = f.mcp(b, "relay_approval", map[string]any{"to": "Conductor", "text": "x", "decision": 1})
	require.True(t, isErr)
}
