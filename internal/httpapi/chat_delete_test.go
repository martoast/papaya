package httpapi_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
)

// DELETE /api/threads/{id}: someone who may not see the thread gets the
// answer for a missing one; its owner deletes it, every open sidebar that
// showed it gets the removal, a second delete answers not found, and the
// account claim is released with the owner's last thread on that machine
// (not before).
func TestDeleteThreadRoute(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	ctx := context.Background()
	first := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	second := f.createThread(alicePhone, "", map[string]string{"machine": "box"})

	w := f.dial(alicePhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdShellSubscribe})
	snap := w.next()
	require.Equal(t, agent.FrameShellSnapshot, snap.Type)
	require.Len(t, snap.Threads, 2)
	tick := <-f.tickers

	code, body, _ := f.call(bobPhone, "DELETE", "/api/threads/"+first.ID, nil, "")
	require.Equalf(t, http.StatusNotFound, code, "%s", body)
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/no-such-thread", nil, "")
	require.Equalf(t, http.StatusNotFound, code, "%s", body)

	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+first.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	tick <- time.Now()
	fr := w.next()
	require.Equal(t, agent.FrameShellRemoved, fr.Type, "%s", fr.raw)
	require.Equal(t, first.ID, fr.ThreadID)
	code, _, _ = f.call(alicePhone, "DELETE", "/api/threads/"+first.ID, nil, "")
	require.Equal(t, http.StatusNotFound, code, "a second delete")

	// Her other thread on the machine still needs the account.
	uid := "uid-" + first.SSHUser
	_, taken, err := f.mem.ClaimMachineAccount(ctx, first.Machine, uid, "someone-else")
	require.NoError(t, err)
	require.False(t, taken, "the claim was released while another thread uses the account")
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+second.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	_, taken, err = f.mem.ClaimMachineAccount(ctx, first.Machine, uid, "someone-else")
	require.NoError(t, err)
	require.True(t, taken, "the claim outlived the owner's last thread on the machine")
}

// The route is for the Papaya page only, like every other change.
func TestDeleteThreadNeedsThePage(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	code, _, _ := f.callOrigin(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "", false)
	require.Equal(t, http.StatusForbidden, code)
	_, err := f.mem.GetThread(context.Background(), th.ID)
	require.NoError(t, err, "a refused delete removed the thread")
}
