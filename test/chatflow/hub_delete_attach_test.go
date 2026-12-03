//go:build linux

package chatflow

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Deleting a thread that has an attachment (release 0.4: chat-core-b11's
// deletion with chat-core-b12's attachments), through the page's route, with
// the real runner: the file the message placed on the machine and the
// machine's attachments directory for the thread are gone with the runner's
// state, and on the hub neither the attachment's record nor its stored file
// is left.
func TestHubDeleteThreadWithAnAttachment(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)

	ref := h.uploadFile(th.ID, "notes.txt", "text/plain", []byte("kept until the thread goes\n"))
	ack := s.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "Read the file.",
		"attachments": []string{ref.ID}})
	require.Truef(t, ack.OK, "send: %s", ack.raw)
	run := s.waitRunEnded(th.ID, ack.RunID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	att, err := h.chat.Store.GetAttachment(h.ctx, ref.ID)
	require.NoError(t, err)
	hubFile := filepath.Join(h.hubState, "chat", "attachments", att.Path)
	_, err = os.Stat(hubFile)
	require.NoError(t, err, "the hub keeps the attachment before the deletion")
	machineDir := filepath.Join(h.runnerDir, "attachments", th.ID)
	ents, err := os.ReadDir(machineDir)
	require.NoError(t, err)
	require.Len(t, ents, 1, "the file is on the machine before the deletion")

	code, body, _ := h.call(phone, "DELETE", "/api/threads/"+th.ID, nil, cookie)
	require.Equalf(t, http.StatusNoContent, code, "delete: %s", body)

	_, err = os.Stat(machineDir)
	require.Truef(t, errors.Is(err, os.ErrNotExist), "the machine's attachments directory is still there: %v", err)
	_, err = os.Stat(filepath.Join(h.runnerDir, "threads", th.ID))
	require.Truef(t, errors.Is(err, os.ErrNotExist), "the runner's state for the thread is still there: %v", err)
	_, err = h.chat.Store.GetAttachment(h.ctx, ref.ID)
	require.ErrorIs(t, err, store.ErrNotFound, "the attachment's record is left")
	all, err := h.chat.Store.ListAttachments(h.ctx, store.AttachmentFilter{ThreadID: th.ID})
	require.NoError(t, err)
	require.Empty(t, all)
	_, err = os.Stat(hubFile)
	require.Truef(t, errors.Is(err, os.ErrNotExist), "the hub's stored file is left: %v", err)
	_, err = h.chat.Store.GetThread(h.ctx, th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
}
