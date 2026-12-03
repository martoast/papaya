package httpapi_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateSessionFromThreadVisibility(t *testing.T) {
	f := newChatFix(t, fixOpts{})

	ta := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	tb := f.createThread(bobPhone, "", map[string]string{"machine": "bobbox"})
	tr := f.createThread(rootPhone, "", map[string]string{"machine": "box", "sshUser": "rootuser"})

	// Missing thread answers 404.
	missCode, missBody, _ := f.call(alicePhone, "POST", "/api/sessions", map[string]any{"thread": "t-missing"}, "")
	require.Equal(t, http.StatusNotFound, missCode)

	// Another member's thread answers identically to a missing thread.
	hideCode, hideBody, _ := f.call(alicePhone, "POST", "/api/sessions", map[string]any{"thread": tb.ID}, "")
	require.Equal(t, missCode, hideCode)
	require.Equal(t, string(missBody), string(hideBody))

	// Another admin's thread answers identically to a missing thread.
	opsPhone := ident{ops, "nOpsPhone", "opsphone"}
	opsCode, opsBody, _ := f.call(opsPhone, "POST", "/api/sessions", map[string]any{"thread": tr.ID}, "")
	require.Equal(t, missCode, opsCode)
	require.Equal(t, string(missBody), string(opsBody))

	// An admin who CAN see a member's thread is still refused a shell as that
	// member's OS account, with ZERO remote exec.
	listCode, listBody, _ := f.call(rootPhone, "GET", "/api/threads", nil, "")
	require.Equal(t, http.StatusOK, listCode)
	require.Contains(t, string(listBody), ta.ID, "admin should have visibility of member thread")

	beforeDials := f.targets.sentTo(ta.Machine)
	adminCode, _, _ := f.call(rootPhone, "POST", "/api/sessions", map[string]any{"thread": ta.ID}, "")
	require.Equal(t, http.StatusForbidden, adminCode)
	require.Equal(t, beforeDials, f.targets.sentTo(ta.Machine), "visible member thread must refuse admin with zero remote exec")

	// Host, user, or cwd combined with thread is refused before thread lookup.
	for _, payload := range []map[string]any{
		{"thread": ta.ID, "host": "box"},
		{"thread": ta.ID, "user": "dev"},
		{"thread": ta.ID, "cwd": "/tmp"},
		{"thread": ta.ID, "host": "bobbox", "user": "bob"},
	} {
		code, _, _ := f.call(alicePhone, "POST", "/api/sessions", payload, "")
		require.Equal(t, http.StatusBadRequest, code)
	}

	// If the remote account remapped to a different effective UID that the
	// caller has NOT claimed, fail closed with 403 and do NOT claim the new UID.
	f.accounts.mu.Lock()
	f.accounts.same[ta.Machine+"/"+ta.SSHUser] = "uid-remapped"
	f.accounts.mu.Unlock()

	remapCode, _, _ := f.call(alicePhone, "POST", "/api/sessions", map[string]any{"thread": ta.ID}, "")
	require.Equal(t, http.StatusForbidden, remapCode)
	_, claimed, err := f.mem.MachineAccountOwner(context.Background(), ta.Machine, "uid-remapped")
	require.NoError(t, err)
	require.False(t, claimed, "remapped UID must never be claimed on terminal open")
}
