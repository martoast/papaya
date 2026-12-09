package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// What runs in the background reaches the sidebar only by kind (GET
// /api/threads, shell.snapshot, shell.thread), for the owner, a member and
// the admin alike; its description and command go with the chat's own
// stream (Sol on c16f85b).
func TestSidebarCarriesOnlyTheKindsOfBackgroundWork(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent()})
	rootS := f.bootstrap()
	aliceS := f.person(alicePhone)
	team := []setup.Member{{Login: alice, Machines: []string{"spare"}}, {Login: bob, Machines: []string{"bobbox"}}}
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": team}, rootS)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	th := f.createThread(alicePhone, aliceS, map[string]string{"machine": "spare", "name": "trainer", "cwd": "/work/t"})
	secret := "SECRET-CMD python train.py --token"
	list := string(agent.EncodeBackground([]agent.BackgroundTask{{ID: "b1", Kind: agent.BgMonitor, Description: "B4 training", Command: secret}}))
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{Background: &list}})
	require.NoError(t, err)

	for _, who := range []struct {
		id     ident
		cookie string
	}{{alicePhone, aliceS}, {rootPhone, rootS}} {
		code, body, _ := f.call(who.id, "GET", "/api/threads", nil, who.cookie)
		require.Equalf(t, http.StatusOK, code, "%s", body)
		require.NotContains(t, string(body), "SECRET-CMD")
		require.NotContains(t, string(body), "B4 training")
		require.Contains(t, string(body), `"background":[{"id":"","kind":"monitor"}]`)

		w := f.dial(who.id, dialOpts{cookie: who.cookie})
		w.send(map[string]any{"type": agent.CmdShellSubscribe})
		fr := w.until(func(fr frame) bool { return fr.Type == agent.FrameShellSnapshot })
		require.NotContains(t, string(fr.raw), "SECRET-CMD")
		require.True(t, strings.Contains(string(fr.raw), `"kind":"monitor"`), "%s", fr.raw)
	}

}

// An update reaches the sidebar redacted too (shell.thread); the chat's own
// stream, for its owner, carries the details.
func TestBackgroundUpdatesRedactedInTheSidebarDetailedInTheChat(t *testing.T) {
	echo := echoAgent()
	f := newChatFix(t, fixOpts{script: func(line json.RawMessage) []json.RawMessage {
		var m struct{ Type, UUID string }
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && strings.Contains(string(line), "BG") {
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "system", "subtype": "background_tasks_changed", "tasks": []any{
					map[string]any{"task_id": "b2", "task_type": "local_bash", "description": "SECRET-TWO copy", "start_time": 5}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "ok", "user_message_uuid": m.UUID}),
			}
		}
		return echo(line)
	}})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "trainer"})
	sub := subscribeShell(t, f, rootPhone)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "BG go"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		got, err := f.mem.GetThread(context.Background(), th.ID)
		return err == nil && strings.Contains(string(got.Background), "SECRET-TWO")
	}, 5*time.Second, 10*time.Millisecond)
	fr := sub.poll(func(fr frame) bool { return isRowOf(th.ID)(fr) && strings.Contains(string(fr.raw), `"background"`) })
	require.NotContains(t, string(fr.raw), "SECRET-TWO")
	require.Contains(t, string(fr.raw), `"kind":"command"`)

	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	snap := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadSnapshot && fr.ThreadID == th.ID })
	require.Contains(t, string(snap.raw), "SECRET-TWO copy", "the open chat has the details")
}
