package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCreateSessionFromThreadVisibility(t *testing.T) {
	f := newChatFix(t, fixOpts{linkedTerminal: true}) // the test override: off in this release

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

// The linked terminal is off in this release (pilotLinkedTerminal): the
// route refuses {thread} with 403 linked_terminal_off before anything else
// (no lookup, so a missing thread and a malformed request answer the same),
// with zero remote exec and no claim; the hello says it is off. With the
// test override on, the hello says it is on.
func TestLinkedTerminalOff(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	ta := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	before := f.targets.sentTo(ta.Machine)
	for _, payload := range []map[string]any{
		{"thread": ta.ID},
		{"thread": "t-missing"},
		{"thread": ta.ID, "host": "box"},
	} {
		code, body, _ := f.call(alicePhone, "POST", "/api/sessions", payload, "")
		require.Equalf(t, http.StatusForbidden, code, "%v: %s", payload, body)
		var refusal map[string]string
		require.NoError(t, json.Unmarshal(body, &refusal))
		require.Equal(t, "linked_terminal_off", refusal["code"], "%s", body)
		require.NotEmpty(t, refusal["error"])
	}
	require.Equal(t, before, f.targets.sentTo(ta.Machine), "a refused linked terminal reached the machine")
	w := f.dial(alicePhone, dialOpts{})
	require.False(t, w.hello.Capabilities.LinkedTerminal, "the hello offers the linked terminal")

	on := newChatFix(t, fixOpts{linkedTerminal: true})
	w = on.dial(alicePhone, dialOpts{})
	require.True(t, w.hello.Capabilities.LinkedTerminal, "the override does not reach the hello")
}
