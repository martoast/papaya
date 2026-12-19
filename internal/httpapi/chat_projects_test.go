package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// Projects (Alex, 2026-12-19): a person's chats grouped under a brief they
// share. Names are unique per project; an agent's message to a shared name
// reaches the chat in its own project; each chat is told the brief and its
// teammates at its next turn after a change, once.
func TestProjects(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	ctx := context.Background()
	mk := func(name, brief string) agent.Project {
		code, body, _ := f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": name, "brief": brief}, "")
		require.Equal(t, http.StatusCreated, code, string(body))
		var p agent.Project
		require.NoError(t, json.Unmarshal(body, &p))
		return p
	}
	boxly := mk("Boxly", "Ship the XS box product. ALPHA-BRIEF")
	trading := mk("Trading", "Polycopy research only.")
	code, _, _ := f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "boxly"}, "")
	require.Equal(t, http.StatusConflict, code, "names are unique per person")
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "a@b"}, "")
	require.Equal(t, http.StatusBadRequest, code)

	// Alice sees none of root's projects, and cannot touch them.
	code, body, _ := f.call(alicePhone, http.MethodGet, "/api/projects", nil, "")
	require.Equal(t, http.StatusOK, code)
	require.JSONEq(t, `[]`, string(body))
	code, _, _ = f.call(alicePhone, http.MethodPatch, "/api/projects/"+boxly.ID, map[string]any{"brief": "x"}, "")
	require.Equal(t, http.StatusNotFound, code)

	// The same name in two projects; not twice in one.
	b1 := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "projectId": boxly.ID})
	b2 := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "projectId": trading.ID})
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/threads", map[string]string{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "name": "Builder", "projectId": boxly.ID}, "")
	require.Equal(t, http.StatusBadRequest, code, "a second builder in Boxly")
	lead := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "lead", "projectId": boxly.ID})
	require.Equal(t, boxly.ID, b1.ProjectID)

	// A message to "builder" from Boxly's lead reaches Boxly's builder.
	th, _ := f.mem.GetThread(ctx, lead.ID)
	text, isErr := f.mcp(th, "send_message", map[string]any{"to": "builder", "text": "TO-BOXLY-BUILDER", "mode": "queue"})
	require.False(t, isErr, text)
	require.True(t, f.hubWrote(b1.ID, "TO-BOXLY-BUILDER"))
	require.False(t, f.hubWroteWithin(b2.ID, "TO-BOXLY-BUILDER", 300*time.Millisecond))
	// It was told its project, brief and teammates with that first turn.
	require.True(t, f.hubWrote(b1.ID, "this chat is in your person's project"))
	require.True(t, f.hubWrote(b1.ID, "ALPHA-BRIEF"))
	require.True(t, f.hubWrote(b1.ID, `\"lead\"`), "its teammate")

	// list_agents marks project teammates; whoami names the project.
	text, isErr = f.mcp(th, "list_agents", map[string]any{})
	require.False(t, isErr, text)
	var res struct {
		Agents []struct {
			Name        string `json:"name"`
			Project     string `json:"project"`
			SameProject bool   `json:"sameProject"`
		} `json:"agents"`
	}
	require.NoError(t, json.Unmarshal([]byte(text), &res), text)
	same := 0
	for _, a := range res.Agents {
		if a.SameProject {
			same++
		}
	}
	require.Equal(t, 2, same, text) // lead itself and Boxly's builder
	text, _ = f.mcp(th, "whoami", map[string]any{})
	require.Contains(t, text, `"project": "Boxly"`)

	// Outside any project the shared name is ambiguous, with the projects named.
	other := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "loner"})
	oth, _ := f.mem.GetThread(ctx, other.ID)
	text, isErr = f.mcp(oth, "send_message", map[string]any{"to": "builder", "text": "x"})
	require.True(t, isErr)
	require.Contains(t, text, `project "Boxly", id `+b1.ID)

	// Told once: the next turn carries no project note; after the brief
	// changes, the next one does again.
	w := f.dial(rootPhone, dialOpts{})
	count := func() int {
		n := 0
		for _, l := range f.runners.receivedLines() {
			if strings.Contains(string(l), "ALPHA-BRIEF") || strings.Contains(string(l), "BETA-BRIEF") {
				n++
			}
		}
		return n
	}
	before := count()
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": b1.ID, "text": "SECOND-TURN"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(b1.ID, "SECOND-TURN"))
	require.Equal(t, before, count(), "no note again without a change")
	code, _, _ = f.call(rootPhone, http.MethodPatch, "/api/projects/"+boxly.ID, map[string]any{"brief": "Now BETA-BRIEF"}, "")
	require.Equal(t, http.StatusOK, code)
	require.Eventually(t, func() bool {
		th, _ := f.mem.GetThread(ctx, b1.ID)
		return th.ActiveRunID == ""
	}, 5*time.Second, 10*time.Millisecond)
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": b1.ID, "text": "THIRD-TURN"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(b1.ID, "BETA-BRIEF"))

	// Moving: builder can't join Trading (a builder is there); loner can.
	pid := trading.ID
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": b1.ID, "projectId": pid})
	require.False(t, ack.OK, "two builders in Trading")
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": other.ID, "projectId": pid})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(ctx, other.ID); return th.ProjectID == pid }, 5*time.Second, 10*time.Millisecond)

	// Deleting a project leaves its chats in none.
	code, _, _ = f.call(rootPhone, http.MethodDelete, "/api/projects/"+trading.ID, nil, "")
	require.Equal(t, http.StatusNoContent, code)
	for _, id := range []string{b2.ID, other.ID} {
		require.Eventually(t, func() bool { th, _ := f.mem.GetThread(ctx, id); return th.ProjectID == "" }, 5*time.Second, 10*time.Millisecond)
	}
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/projects", nil, "")
	require.Equal(t, http.StatusOK, code)
	require.NotContains(t, string(body), "Trading")
}
