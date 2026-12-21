package httpapi_test

import (
	"context"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// chat_state through the hub: an agent keeps its own chat's notes, reads the
// state back, and finds the chat in chat_history; a page cannot write them.
func TestChatStateTool(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	me := func() agent.Thread {
		got, err := f.mem.GetThread(context.Background(), th.ID)
		require.NoError(t, err)
		return got
	}
	text, isErr := f.mcp(me(), "chat_state", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "Nothing is kept yet")
	_, isErr = f.mcp(me(), "chat_state", map[string]any{"notes": "  "})
	require.True(t, isErr)

	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "paint it blue"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return me().ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)
	text, isErr = f.mcp(me(), "chat_state", map[string]any{"notes": "Decided: blue"})
	require.False(t, isErr, text)
	require.Equal(t, "Decided: blue", me().Notes)
	text, isErr = f.mcp(me(), "chat_state", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "Decided: blue")
	require.Contains(t, text, "message 1 of 1")
	text, isErr = f.mcp(me(), "chat_history", map[string]any{"query": "PAINT it"})
	require.False(t, isErr, text)
	require.Contains(t, text, "paint it blue")

	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "title": "x", "notes": "from a page", "Notes": "from a page"})
	require.Truef(t, ack.OK || ack.Code != "", "%s", ack.raw)
	require.Equal(t, "Decided: blue", me().Notes)
}
