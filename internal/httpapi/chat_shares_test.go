package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/stretchr/testify/require"
)

// A chat shared with a person on a linked Papaya (Alex, 2026-12-19): listed
// on their own hub, read live through it; a collaborator writes in it as
// themselves (never the owner) and may stop it, a viewer only reads; taken
// back, it is gone. Nothing else of the owner's crosses.
func TestSharedChatAcrossLinkedPapayas(t *testing.T) {
	a, b, aT, _ := linked(t)
	la := a.links(t)[0]
	lb := b.links(t)[0]
	other := a.f.createThread(rootPhone, a.rootS, map[string]string{"machine": "box", "name": "private"})

	// Not shared yet: b sees nothing, and cannot read it by id.
	code, body, _ := b.f.call(rootPhone, http.MethodGet, "/api/shared", nil, b.rootS)
	require.Equal(t, http.StatusOK, code, string(body))
	require.JSONEq(t, `[]`, string(body))
	code, _, _ = b.f.call(rootPhone, http.MethodGet, "/api/shared/"+lb.ID+"/"+aT.ID+"/items", nil, b.rootS)
	require.Equal(t, http.StatusNotFound, code)

	// a shares helper with b's root as a viewer.
	code, body, _ = a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "viewer"}, a.rootS)
	require.Equal(t, http.StatusCreated, code, string(body))
	var sh agent.Share
	require.NoError(t, json.Unmarshal(body, &sh))
	code, _, _ = a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "collaborator"}, a.rootS)
	require.Equal(t, http.StatusConflict, code)

	code, body, _ = b.f.call(rootPhone, http.MethodGet, "/api/shared", nil, b.rootS)
	require.Equal(t, http.StatusOK, code, string(body))
	require.Contains(t, string(body), aT.ID)
	require.Contains(t, string(body), `"role":"viewer"`)
	require.Contains(t, string(body), `"linkLabel":"ay"`)
	require.NotContains(t, string(body), other.ID, "only what was shared")

	// Its items read through b; a viewer cannot write.
	ack := a.f.dial(rootPhone, dialOpts{cookie: a.rootS}).do(map[string]any{"type": agent.CmdMessageSend, "threadId": aT.ID, "text": "OWNER-WORDS"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		_, body, _ := b.f.call(rootPhone, http.MethodGet, "/api/shared/"+lb.ID+"/"+aT.ID+"/items?since=0", nil, b.rootS)
		return strings.Contains(string(body), "OWNER-WORDS")
	}, 5*time.Second, 20*time.Millisecond)
	code, body, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+aT.ID+"/messages", map[string]any{"text": "hi", "clientId": "c1aaaaaaaaaa"}, b.rootS)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(body))

	// As a collaborator, b's person writes in it, as themselves.
	code, _, _ = a.f.call(rootPhone, http.MethodDelete, "/api/shares/"+sh.ID, nil, a.rootS)
	require.Equal(t, http.StatusNoContent, code)
	code, body, _ = a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "collaborator"}, a.rootS)
	require.Equal(t, http.StatusCreated, code, string(body))
	require.NoError(t, json.Unmarshal(body, &sh))
	code, body, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+aT.ID+"/messages", map[string]any{"text": "COLLAB-WORDS", "clientId": "c2aaaaaaaaaa"}, b.rootS)
	require.Equal(t, http.StatusOK, code, string(body))
	require.True(t, a.f.hubWrote(aT.ID, "COLLAB-WORDS"))
	require.True(t, a.f.hubWrote(aT.ID, "whom your person shared this chat with as a collaborator"))
	// A stop reaches the chat (nothing runs now: refused as such, not as
	// a stranger's).
	_, body, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+aT.ID+"/interrupt", map[string]any{}, b.rootS)
	require.NotContains(t, string(body), "only a message")
	require.NotContains(t, string(body), "no such shared chat")
	// It cannot reach the private chat by its id.
	code, _, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+other.ID+"/messages", map[string]any{"text": "x", "clientId": "c3aaaaaaaaaa"}, b.rootS)
	require.Equal(t, http.StatusNotFound, code)

	// Taken back: gone from b.
	code, _, _ = a.f.call(rootPhone, http.MethodDelete, "/api/shares/"+sh.ID, nil, a.rootS)
	require.Equal(t, http.StatusNoContent, code)
	code, body, _ = b.f.call(rootPhone, http.MethodGet, "/api/shared", nil, b.rootS)
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `[]`, string(body))
	code, _, _ = b.f.call(rootPhone, http.MethodGet, "/api/shared/"+lb.ID+"/"+aT.ID+"/items", nil, b.rootS)
	require.Equal(t, http.StatusNotFound, code)
}

// A chat shared with a teammate on the same Papaya (Alex, 2026-12-19: Vel
// is on his team): she lists it, reads it and, as a collaborator, writes in
// it as herself; none of his other chats.
func TestSharedChatWithATeammate(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "helper"})
	other := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "private"})
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": th.ID, "linkId": "local", "login": "nobody@example.com", "role": "viewer"}, "")
	require.Equal(t, http.StatusBadRequest, code, "not on the team: %s", body)
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": th.ID, "linkId": "local", "login": alice, "role": "collaborator"}, "")
	require.Equal(t, http.StatusCreated, code, string(body))

	code, body, _ = f.call(alicePhone, http.MethodGet, "/api/shared", nil, "")
	require.Equal(t, http.StatusOK, code, string(body))
	require.Contains(t, string(body), th.ID)
	require.Contains(t, string(body), `"link":"local"`)
	require.NotContains(t, string(body), other.ID)
	code, body, _ = f.call(alicePhone, http.MethodPost, "/api/shared/local/"+th.ID+"/messages", map[string]any{"text": "ALICE-WORDS", "clientId": "c9aaaaaaaaaa"}, "")
	require.Equal(t, http.StatusOK, code, string(body))
	require.True(t, f.hubWrote(th.ID, "ALICE-WORDS"))
	require.True(t, f.hubWrote(th.ID, "a teammate on your person's Papaya"))
	require.Eventually(t, func() bool {
		_, body, _ := f.call(alicePhone, http.MethodGet, "/api/shared/local/"+th.ID+"/items?since=0", nil, "")
		return strings.Contains(string(body), "ALICE-WORDS")
	}, 5*time.Second, 20*time.Millisecond)
	code, _, _ = f.call(alicePhone, http.MethodGet, "/api/shared/local/"+other.ID+"/items", nil, "")
	require.Equal(t, http.StatusNotFound, code)
}

// A project shared with a teammate (Alex): she gets the same access to every
// chat in it, ones added later too; a chat that leaves the project leaves
// her list; chats outside it never show.
func TestSharedProjectWithATeammate(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true})
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "Boxly"}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	var p agent.Project
	require.NoError(t, json.Unmarshal(body, &p))
	a1 := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "one", "projectId": p.ID})
	outside := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "outside"})
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "project", "targetId": p.ID, "linkId": "local", "login": alice, "role": "collaborator"}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	// A chat added to the project later is shared too.
	a2 := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "two", "projectId": p.ID})

	list := func() string {
		code, body, _ := f.call(alicePhone, http.MethodGet, "/api/shared", nil, "")
		require.Equal(t, http.StatusOK, code, string(body))
		return string(body)
	}
	got := list()
	require.Contains(t, got, a1.ID)
	require.Contains(t, got, a2.ID)
	require.Contains(t, got, `"project":"Boxly"`)
	require.NotContains(t, got, outside.ID)
	for _, id := range []string{a1.ID, a2.ID} {
		code, body, _ := f.call(alicePhone, http.MethodPost, "/api/shared/local/"+id+"/messages", map[string]any{"text": "HI-" + id, "clientId": "cl" + strings.Repeat("a", 10) + strings.ReplaceAll(id, "_", "")}, "")
		require.Equal(t, http.StatusOK, code, string(body))
		require.True(t, f.hubWrote(id, "HI-"+id))
	}
	code, _, _ = f.call(alicePhone, http.MethodPost, "/api/shared/local/"+outside.ID+"/messages", map[string]any{"text": "x", "clientId": "cxxxxxxxxxxx"}, "")
	require.Equal(t, http.StatusNotFound, code)

	// Moved out of the project: no longer hers to see.
	w := f.dial(rootPhone, dialOpts{})
	none := ""
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": a2.ID, "projectId": none})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return !strings.Contains(list(), a2.ID) }, 5*time.Second, 20*time.Millisecond)
	require.Contains(t, list(), a1.ID)
}
