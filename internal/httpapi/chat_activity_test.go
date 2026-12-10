package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
)

type activityPage struct {
	Entries []httpapi.ActivityView `json:"entries"`
	More    bool                   `json:"more"`
}

func (f *chatFix) activity(id ident, query string) activityPage {
	f.t.Helper()
	code, body, _ := f.call(id, http.MethodGet, "/api/chat/conductor/activity"+query, nil, "")
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
	var p activityPage
	require.NoError(f.t, json.Unmarshal(body, &p))
	return p
}

// A Conductor's tool call that succeeds is recorded in its owner's feed at
// the one place every tool call passes (HandleMCP); a call that fails, a
// tool that only reads, and another chat's call are not.
func TestConductorToolCallsAreRecorded(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, m := f.createConductor(phone)
	require.Equal(t, http.StatusCreated, code)
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)
	builder := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "builder"})

	text, isErr := f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "run the tests again, then tell me what failed"})
	require.False(t, isErr, text)
	_, isErr = f.mcp(cond, "send_message", map[string]any{"to": "nobody", "text": "hello"})
	require.True(t, isErr)
	_, isErr = f.mcp(cond, "overview", map[string]any{})
	require.False(t, isErr)
	text, isErr = f.mcp(builder, "send_message", map[string]any{"to": "Conductor", "text": "done"})
	require.False(t, isErr, text)

	p := f.activity(rootPhone, "")
	require.Len(t, p.Entries, 1, "%+v", p.Entries)
	e := p.Entries[0]
	require.Equal(t, "acted", e.Kind)
	require.Equal(t, "told builder: run the tests again, then tell me what failed", e.Text)
	require.Equal(t, builder.ID, e.ChatID)
	require.Equal(t, "builder", e.ChatName)
	require.Equal(t, f.clock.Now().UnixMilli(), e.At)
}

// The line of each tool, in words.
func TestConductorActivityWords(t *testing.T) {
	for _, c := range []struct{ tool, args, result, kind, text string }{
		{"interrupt_agent", `{"name":"chat:builder"}`, "interrupted", "acted", "stopped builder"},
		{"start_chat", `{"machine":"box","task":"fix the login page","name":"fixer"}`, `{"to":"fixer","kind":"chat","delivery":"started"}`, "acted", "started fixer on box: fix the login page"},
		{"notify_person", `{"text":"builder needs your approval","chat":"builder"}`, "sent to 1 device(s)", "pinged", "pinged you: builder needs your approval"},
		{"notify_person", `{"text":"hello"}`, "not delivered: no device", "pinged", "tried to ping you (no device has notifications on): hello"},
		{"answer_request", `{"chat":"builder","answer":"yes, use v2"}`, "ok", "acted", "answered builder: yes, use v2"},
	} {
		a, ok := httpapi.ConductorActivity(c.tool, c.args, c.result)
		require.True(t, ok, c.tool)
		require.Equal(t, c.kind, a.Kind, c.tool)
		require.Equal(t, c.text, a.Text, c.tool)
	}
	for _, tool := range []string{"overview", "read_agent", "ledger_get", "ledger_set", "wait_for_agent", "watch_agent", "list_agents"} {
		_, ok := httpapi.ConductorActivity(tool, `{}`, "")
		require.False(t, ok, tool)
	}
}

// The route answers the caller's own lines only, newest first, in pages.
func TestConductorActivityRoute(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	for i := range 5 {
		httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "noticed", Text: "root " + strconv.Itoa(i)})
		f.clock.advance(time.Second)
	}
	httpapi.RecordActivity(f.chat, alice, httpapi.Activity{Kind: "noticed", Text: "alice's"})

	p := f.activity(rootPhone, "?limit=2")
	require.Len(t, p.Entries, 2)
	require.True(t, p.More)
	require.Equal(t, "root 4", p.Entries[0].Text)
	require.Equal(t, "root 3", p.Entries[1].Text)
	p = f.activity(rootPhone, "?limit=50&before="+strconv.FormatInt(p.Entries[1].ID, 10))
	require.Len(t, p.Entries, 3)
	require.False(t, p.More)
	require.Equal(t, "root 0", p.Entries[2].Text)

	p = f.activity(alicePhone, "")
	require.Len(t, p.Entries, 1)
	require.Equal(t, "alice's", p.Entries[0].Text)
	require.Empty(t, f.activity(bobPhone, "").Entries)
}

// What the watcher notices goes in the feed, one line per signal.
func TestWatcherSignalsAreRecorded(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	w.pendingRequest(th.ID)
	httpapi.WatchPass(f.chat)
	f.clock.advance(6 * time.Minute)
	httpapi.WatchPass(f.chat)
	got := f.activity(rootPhone, "").Entries
	require.Len(t, got, 1)
	require.Equal(t, "noticed", got[0].Kind)
	require.Equal(t, "builder has waited on you for 6 min", got[0].Text)
	require.Equal(t, th.ID, got[0].ChatID)
}

// The morning brief goes to the Conductor at the hour in the person's own
// zone (their newest browser's), once a day, with the activity since.
func TestMorningBriefWakesTheConductor(t *testing.T) {
	f := newChatFix(t, fixOpts{anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	// The fixture's clock is 08:00 UTC: 02:00 in Mexico City.
	require.NoError(t, f.mem.PutPushSubscription(context.Background(), store.PushSubscription{Login: root, Endpoint: "https://p/1", P256dh: "k", Auth: "a", CreatedAt: 1, TZ: "America/Mexico_City"}))
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "noticed", Text: "builder has waited on you for 6 min"})

	httpapi.BriefPass(f.chat)
	require.False(t, f.hubWroteWithin(condID, "morning brief", 200*time.Millisecond), "too early in the person's zone")

	f.clock.advance(6*time.Hour + time.Minute) // 08:01 in Mexico City
	httpapi.BriefPass(f.chat)
	require.True(t, f.hubWrote(condID, "time for their morning brief"))
	require.True(t, f.hubWrote(condID, "noticed: builder has waited on you for 6 min"))
	require.True(t, f.hubWrote(condID, "notify_person"))
	before := countLines(f, condID, "time for their morning brief")

	// Not twice the same morning, even after a restart (the time is stored).
	f.clock.advance(10 * time.Minute)
	httpapi.BriefPass(f.chat)
	time.Sleep(200 * time.Millisecond)
	require.Equal(t, before, countLines(f, condID, "time for their morning brief"))
	at, err := f.mem.GetBriefAt(context.Background(), root)
	require.NoError(t, err)
	require.NotZero(t, at)

	// The next morning, again.
	f.clock.advance(24 * time.Hour)
	httpapi.BriefPass(f.chat)
	require.Eventually(t, func() bool { return countLines(f, condID, "time for their morning brief") > before }, 10*time.Second, 20*time.Millisecond)
}

// With no Conductor the person's phone gets a plain summary; with nothing
// to say, nothing; "off" sends none.
func TestMorningBriefWithoutAConductor(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder"})
	httpapi.BriefPass(f.chat) // 08:00 in the hub's zone in tests (UTC), or not yet
	f.clock.advance(time.Minute)
	httpapi.BriefPass(f.chat)
	require.Empty(t, p.all(), "nothing happened: no notification")

	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "noticed", Text: "builder failed"})
	require.NoError(t, f.mem.PutPushSubscription(context.Background(), store.PushSubscription{Login: root, Endpoint: "https://p/1", P256dh: "k", Auth: "a", CreatedAt: 1, TZ: "UTC"}))
	f.clock.advance(24 * time.Hour)
	httpapi.BriefPass(f.chat)
	require.Equal(t, []string{root + "|Morning brief||Overnight Papaya noticed 1 thing(s): builder failed."}, p.all())
	httpapi.BriefPass(f.chat)
	require.Len(t, p.all(), 1, "once a day")
	got := f.activity(rootPhone, "").Entries
	require.Equal(t, "pinged", got[0].Kind)
	require.Contains(t, got[0].Text, "builder failed")

	var q pushLog
	off := newChatFix(t, fixOpts{extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = q.push; o.BriefAt = "off" }})
	off.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder"})
	httpapi.RecordActivity(off.chat, root, httpapi.Activity{Kind: "noticed", Text: "builder failed"})
	httpapi.BriefPass(off.chat)
	require.Empty(t, q.all())
}

// A browser sends its time zone when it subscribes; one the hub does not
// know is dropped.
func TestPushKeepsTheTimeZone(t *testing.T) {
	f, _, _ := pushFix(t)
	p256dh, auth := receiverKeys(t)
	for _, c := range []struct{ tz, want string }{{"Europe/Madrid", "Europe/Madrid"}, {"Mars/Olympus", ""}, {"", ""}} {
		sub := map[string]any{"endpoint": "https://web.push.apple.com/tz", "keys": map[string]string{"p256dh": p256dh, "auth": auth}, "label": "x", "tz": c.tz}
		code, body, _ := f.call(alicePhone, http.MethodPut, "/api/chat/push", sub, "")
		require.Equal(t, http.StatusNoContent, code, string(body))
		got, err := f.mem.ListPushSubscriptions(context.Background(), alice)
		require.NoError(t, err)
		require.Equal(t, c.want, got[0].TZ, c.tz)
	}
}

var _ = agent.KindClaude
