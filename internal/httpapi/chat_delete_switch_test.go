package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
)

// With the deletion switch off, DELETE /api/threads/{id} is refused with 403
// delete_off before anything else: a thread that exists, one that does not
// and someone else's all answer the same, nothing is written, nothing
// reaches a machine, and the hello says deletion is off.
func TestDeleteSwitchedOffChangesNothing(t *testing.T) {
	f := newChatFix(t, fixOpts{deleteOff: true})
	ctx := context.Background()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	gen := int64(1) // launched once, so a deletion would reach the machine
	_, err := f.mem.CommitBatch(ctx, th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}})
	require.NoError(t, err)
	before, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	audits, err := f.mem.ListAudit(ctx, store.AuditFilter{ThreadID: th.ID})
	require.NoError(t, err)
	calls := len(f.runners.callsOf())

	for _, c := range []struct {
		who ident
		id  string
	}{{alicePhone, th.ID}, {alicePhone, "no-such-thread"}, {bobPhone, th.ID}} {
		code, body, _ := f.call(c.who, "DELETE", "/api/threads/"+c.id, nil, "")
		require.Equalf(t, http.StatusForbidden, code, "%s", body)
		require.JSONEq(t, `{"error":"deleting chats is switched off on this hub","code":"delete_off"}`, string(body))
	}

	after, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, before, after, "a refused delete changed the thread")
	again, err := f.mem.ListAudit(ctx, store.AuditFilter{ThreadID: th.ID})
	require.NoError(t, err)
	require.Len(t, again, len(audits), "a refused delete wrote to the audit trail")
	require.Len(t, f.runners.callsOf(), calls, "a refused delete reached the machine")

	w := f.dial(alicePhone, dialOpts{})
	require.False(t, w.hello.Capabilities.DeleteThread, "the hello offers deletion while it is off")
}

// With the switch on, the hello offers deletion and the owner's DELETE
// deletes.
func TestDeleteSwitchedOnDeletes(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	w := f.dial(alicePhone, dialOpts{})
	require.True(t, w.hello.Capabilities.DeleteThread, "the override does not reach the hello")
	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	_, err := f.mem.GetThread(context.Background(), th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// Without an override the hub's own switch applies, to the hello and to the
// route alike.
func TestDeleteSwitchDefault(t *testing.T) {
	f := newChatFix(t, fixOpts{deleteDefault: true})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	w := f.dial(alicePhone, dialOpts{})
	require.Equal(t, httpapi.PilotDeleteThread, w.hello.Capabilities.DeleteThread)
	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	if httpapi.PilotDeleteThread {
		require.Equalf(t, http.StatusNoContent, code, "%s", body)
	} else {
		require.Equalf(t, http.StatusForbidden, code, "%s", body)
		require.Contains(t, string(body), `"delete_off"`)
	}
}

// The switch gates new requests only: a deletion accepted while it was on
// and still pending when a hub starts with it off completes, while the
// owner's new DELETE is refused.
func TestDeleteSwitchedOffLetsAPendingDeletionComplete(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	ctx := context.Background()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	gen := int64(1)
	_, err := f.mem.CommitBatch(ctx, th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}})
	require.NoError(t, err)
	f.runners.setUnreachable(true)
	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusAccepted, code, "%s", body)
	var p httpapi.DeletePending
	require.NoError(t, json.Unmarshal(body, &p))
	require.Equal(t, "deleting", p.Status)

	// A hub restarted with deletion off.
	f.opts.deleteOff = true
	f.restart()
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	require.Contains(t, string(body), `"delete_off"`)
	still, err := f.mem.GetThread(ctx, th.ID)
	require.NoError(t, err, "the refusal undid or completed the deletion")
	require.NotZero(t, still.DeletingAt, "the thread is still being deleted")

	// The machine answers again: the deletion the hub resumes completes.
	f.runners.setUnreachable(false)
	require.NoError(t, f.mgr.Resume(ctx))
	require.Eventually(t, func() bool {
		_, err := f.mem.GetThread(ctx, th.ID)
		return err != nil
	}, 10*time.Second, 10*time.Millisecond, "the pending deletion did not complete with the switch off")
	_, err = f.mem.GetThread(ctx, th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}

// Attachments and deletion are never on together in this release
// (reviews/hub-attach-ci-0cc0889.md: a started download can survive a
// thread's deletion). With attachments on, deletion is off whatever the
// deletion switch or its override says: the hello does not offer it and the
// route refuses with delete_off, changing nothing.
func TestDeleteOffWhileAttachmentsOn(t *testing.T) {
	for _, c := range []struct {
		name string
		o    fixOpts
	}{
		{"default switch", fixOpts{attachments: true, deleteDefault: true}},
		{"override on", fixOpts{attachments: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newChatFix(t, c.o)
			th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
			w := f.dial(alicePhone, dialOpts{})
			require.True(t, w.hello.Capabilities.Attachments, "the fixture did not turn attachments on")
			require.False(t, w.hello.Capabilities.DeleteThread, "the hello offers deletion while attachments are on")
			code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
			require.Equalf(t, http.StatusForbidden, code, "%s", body)
			require.Contains(t, string(body), `"delete_off"`)
			_, err := f.mem.GetThread(context.Background(), th.ID)
			require.NoError(t, err, "the thread was deleted while attachments are on")
		})
	}
}
