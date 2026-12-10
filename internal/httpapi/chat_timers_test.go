package httpapi_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// The Conductor sets a reminder; it is listed, survives a restart, fires
// once at its time as a watcher message, and can be cancelled.
func TestConductorReminders(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))

	_, isErr := f.mcp(cond, "remind_me", map[string]any{"text": "x"})
	require.True(t, isErr, "neither in_minutes nor at")
	_, isErr = f.mcp(cond, "remind_me", map[string]any{"in_minutes": 5, "at": "12:00", "text": "x"})
	require.True(t, isErr, "both")
	_, isErr = f.mcp(cond, "remind_me", map[string]any{"at": "25:00", "text": "x"})
	require.True(t, isErr, "a time that is not one")

	text, isErr := f.mcp(cond, "remind_me", map[string]any{"in_minutes": 25, "text": "check Colibri's tier G result"})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond, "remind_me", map[string]any{"in_minutes": 90, "text": "nudge Mercado Libre"})
	require.False(t, isErr, text)
	text, _ = f.mcp(cond, "list_reminders", map[string]any{})
	require.Contains(t, text, "check Colibri's tier G result")
	require.Contains(t, text, "nudge Mercado Libre")
	text, _ = f.mcp(cond, "overview", map[string]any{})
	require.Contains(t, text, "Your reminders:")

	// The second is cancelled; the hub restarts; the first fires at its time, once.
	text, _ = f.mcp(cond, "list_reminders", map[string]any{})
	var second string
	for _, l := range strings.Split(text, "\n") {
		if strings.Contains(l, "nudge Mercado Libre") {
			second = strings.Fields(strings.TrimPrefix(l, "- "))[0]
		}
	}
	text, isErr = f.mcp(cond, "cancel_reminder", map[string]any{"id": mustInt(t, second)})
	require.False(t, isErr, text)
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	httpapi.WatchPass(f.chat)
	require.False(t, f.hubWroteWithin(cond.ID, "Reminder you set", 200*time.Millisecond), "fired early")
	f.clock.advance(26 * time.Minute)
	httpapi.WatchPass(f.chat)
	require.True(t, f.hubWrote(cond.ID, "check Colibri's tier G result"), "the reminder reached the Conductor")
	before := countLines(f, cond.ID, "Reminder you set")
	f.clock.advance(2 * time.Hour)
	httpapi.WatchPass(f.chat)
	require.Equal(t, before, countLines(f, cond.ID, "Reminder you set"), "fired twice, or the cancelled one fired")
	text, _ = f.mcp(cond, "list_reminders", map[string]any{})
	require.Equal(t, "no reminders set", text)
}

func mustInt(t *testing.T, s string) int64 {
	t.Helper()
	var n int64
	for _, r := range s {
		require.True(t, r >= '0' && r <= '9', "not a number: %q", s)
		n = n*10 + int64(r-'0')
	}
	return n
}
