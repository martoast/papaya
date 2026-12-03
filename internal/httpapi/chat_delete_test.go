package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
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

// Deletion needs owner authority (reviews/chat-core-b11-921c8e5.md finding
// 1): an admin who sees a member's thread is answered as for a missing one,
// with nothing reaching the machine and nothing written.
func TestDeleteThreadNeedsTheOwner(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	ctx := context.Background()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	code, body, _ := f.call(rootPhone, "GET", "/api/threads", nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Contains(t, string(body), th.ID, "the admin must see the thread for this case")
	before, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	audits, err := f.mem.ListAudit(ctx, store.AuditFilter{ThreadID: th.ID})
	require.NoError(t, err)

	code, body, _ = f.call(rootPhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusNotFound, code, "%s", body)
	require.JSONEq(t, `{"error":"no such thread"}`, string(body))

	after, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "a refused delete changed the thread")
	again, err := f.mem.ListAudit(ctx, store.AuditFilter{ThreadID: th.ID})
	require.NoError(t, err)
	require.Len(t, again, len(audits), "a refused delete wrote to the audit trail")
	require.Empty(t, f.runners.callsOf(), "a refused delete reached the machine")
}

// A deletion that cannot complete is accepted and pending: 202 with a small
// body naming the machine, the thread listed as being deleted (its
// attention), not reachable otherwise; the owner's repeated DELETE retries
// and, once the machine answers, completes with 204 and the removal frame.
func TestDeleteThreadPendingIsAccepted(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	ctx := context.Background()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	gen := int64(1) // launched once: a runner may hold state for it
	_, err := f.mem.CommitBatch(ctx, th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}})
	require.NoError(t, err)
	f.runners.setUnreachable(true)

	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusAccepted, code, "%s", body)
	var p httpapi.DeletePending
	require.NoError(t, json.Unmarshal(body, &p))
	require.Equal(t, "deleting", p.Status)
	require.NotEmpty(t, p.Machine)
	require.Equal(t, "Deleting: waiting for "+p.Machine, p.Text)

	code, body, _ = f.call(alicePhone, "GET", "/api/threads", nil, "")
	require.Equal(t, http.StatusOK, code)
	var list httpapi.ThreadList
	require.NoError(t, json.Unmarshal(body, &list))
	var listed *agent.Thread
	for i := range list.Threads {
		if list.Threads[i].ID == th.ID {
			listed = &list.Threads[i]
		}
	}
	require.NotNil(t, listed, "a thread being deleted is listed")
	require.Equal(t, agent.Attention{Kind: agent.AttentionDeleting, Text: p.Text}, listed.Attention)
	code, _, _ = f.call(alicePhone, "GET", "/api/threads/"+th.ID+"/history", nil, "")
	require.Equal(t, http.StatusNotFound, code, "the history of a thread being deleted")

	w := f.dial(alicePhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdShellSubscribe})
	snap := w.next()
	require.Equal(t, agent.FrameShellSnapshot, snap.Type)
	tick := <-f.tickers

	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusAccepted, code, "a repeat while unreachable: %s", body)

	f.runners.setUnreachable(false)
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	tick <- time.Now()
	fr := w.next()
	require.Equal(t, agent.FrameShellRemoved, fr.Type, "%s", fr.raw)
	require.Equal(t, th.ID, fr.ThreadID)
	_, err = f.mem.GetThread(ctx, th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	code, _, _ = f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equal(t, http.StatusNotFound, code)
}
