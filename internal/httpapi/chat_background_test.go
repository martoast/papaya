package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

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

	// The chat's own stream (who may open it) has the details.
	var got agent.Thread
	got, err = f.mem.GetThread(context.Background(), th.ID)
	require.NoError(t, err)
	var full []agent.BackgroundTask
	require.NoError(t, json.Unmarshal([]byte(got.Background), &full))
	require.Equal(t, secret, full[0].Command)
}
