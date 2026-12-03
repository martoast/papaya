package httpapi_test

import (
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

	// Host or user combined with thread is refused before thread lookup.
	for _, payload := range []map[string]any{
		{"thread": ta.ID, "host": "box"},
		{"thread": ta.ID, "user": "dev"},
		{"thread": ta.ID, "host": "bobbox", "user": "bob"},
	} {
		code, _, _ := f.call(alicePhone, "POST", "/api/sessions", payload, "")
		require.Equal(t, http.StatusBadRequest, code)
	}
}
