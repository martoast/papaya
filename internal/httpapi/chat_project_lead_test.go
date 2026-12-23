package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/stretchr/testify/require"
)

// A project is made with its lead chat (Alex, 2026-12-19): no brief at
// creation; the lead writes it, starts and gathers the project's chats and
// sets their goals; nobody else's chats, and one lead per project.
func TestProjectLead(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	ctx := context.Background()
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "Boxly"}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	var p agent.Project
	require.NoError(t, json.Unmarshal(body, &p))
	require.Empty(t, p.Brief)

	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/threads", map[string]any{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "name": "Boxly", "projectId": p.ID, "projectLead": true}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	var leadT agent.Thread
	require.NoError(t, json.Unmarshal(body, &leadT))
	require.True(t, leadT.ProjectLead)
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/threads", map[string]any{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "name": "second", "projectId": p.ID, "projectLead": true}, "")
	require.Equal(t, http.StatusConflict, code, "one lead per project")
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/projects", nil, "")
	require.Equal(t, http.StatusOK, code)
	require.Contains(t, string(body), `"leadId":"`+leadT.ID+`"`)

	lead, _ := f.mem.GetThread(ctx, leadT.ID)
	// Its tools are listed; an ordinary chat's are not.
	text, isErr := f.mcp(lead, "set_project_brief", map[string]any{"brief": "Ship the XS box. LEAD-BRIEF"})
	require.False(t, isErr, text)
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/projects", nil, "")
	require.Contains(t, string(body), "LEAD-BRIEF")
	require.Contains(t, string(body), `"briefBy":"Boxly"`)

	// A chat it starts is in its project and reads the brief.
	text, isErr = f.mcp(lead, "start_chat", map[string]any{"machine": "box", "task": "hello worker", "name": "worker"})
	require.False(t, isErr, text)
	var worker agent.Thread
	require.Eventually(t, func() bool {
		ts, _ := f.mem.ListThreads(ctx, store.ThreadFilter{Owners: []string{root}, IncludeSettled: true})
		for _, th := range ts {
			if th.Name == "worker" {
				worker = th
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, p.ID, worker.ProjectID)
	require.True(t, f.hubWrote(worker.ID, "LEAD-BRIEF"))
	require.True(t, f.hubWrote(worker.ID, "as its lead"))

	// It gathers a loose chat, sets its goal, and lets it go; it cannot take
	// a chat of another project, nor change goals outside its project.
	loose := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "loose"})
	text, isErr = f.mcp(lead, "add_to_project", map[string]any{"name": "loose"})
	require.False(t, isErr, text)
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(ctx, loose.ID); return th.ProjectID == p.ID }, 5*time.Second, 10*time.Millisecond)
	text, isErr = f.mcp(lead, "set_goal", map[string]any{"name": "loose", "goal": "Price the XS box"})
	require.False(t, isErr, text)
	text, isErr = f.mcp(lead, "remove_from_project", map[string]any{"name": "loose"})
	require.False(t, isErr, text)
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(ctx, loose.ID); return th.ProjectID == "" }, 5*time.Second, 10*time.Millisecond)
	text, isErr = f.mcp(lead, "set_goal", map[string]any{"name": "loose", "goal": "x"})
	require.True(t, isErr, "outside its project: %s", text)

	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "Other"}, "")
	require.Equal(t, http.StatusCreated, code)
	var o agent.Project
	require.NoError(t, json.Unmarshal(body, &o))
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "theirs", "projectId": o.ID})
	text, isErr = f.mcp(lead, "add_to_project", map[string]any{"name": "theirs"})
	require.True(t, isErr, "a chat of another project: %s", text)

	// A chat a member starts is in the project too, and leads nothing; one
	// started from outside any project is in none.
	started := func(by agent.Thread, name string) agent.Thread {
		by, _ = f.mem.GetThread(ctx, by.ID)
		text, isErr := f.mcp(by, "start_chat", map[string]any{"machine": "box", "task": "look at this", "name": name})
		require.False(t, isErr, text)
		ts, _ := f.mem.ListThreads(ctx, store.ThreadFilter{Owners: []string{root}, IncludeSettled: true})
		for _, th := range ts {
			if th.Name == name {
				return th
			}
		}
		t.Fatalf("no chat %q", name)
		return agent.Thread{}
	}
	helper := started(worker, "helper")
	require.Equal(t, p.ID, helper.ProjectID)
	require.False(t, helper.ProjectLead)
	require.Empty(t, started(loose, "elsewhere").ProjectID)

	// An ordinary chat has none of the lead's tools.
	w, _ := f.mem.GetThread(ctx, worker.ID)
	_, isErr = f.mcp(w, "set_project_brief", map[string]any{"brief": "x"})
	require.True(t, isErr)
}

// The person swaps a project's lead: the old one taken back, a worker
// promoted; never two leads, and never by an agent.
func TestProjectLeadSwap(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	ctx := context.Background()
	_, body, _ := f.call(rootPhone, http.MethodPost, "/api/projects", map[string]any{"name": "Boxly"}, "")
	var p agent.Project
	require.NoError(t, json.Unmarshal(body, &p))
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/threads", map[string]any{"machine": "box", "agent": agent.KindClaude, "cwd": "/w", "name": "old", "projectId": p.ID, "projectLead": true}, "")
	require.Equal(t, http.StatusCreated, code, string(body))
	var old agent.Thread
	require.NoError(t, json.Unmarshal(body, &old))
	worker := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "worker", "projectId": p.ID})
	w := f.dial(rootPhone, dialOpts{})
	yes, no := true, false
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": worker.ID, "projectLead": yes})
	require.False(t, ack.OK, "two leads")
	// An agent cannot do it, not even the lead.
	lead, _ := f.mem.GetThread(ctx, old.ID)
	text, isErr := f.mcp(lead, "set_goal", map[string]any{"name": "worker", "goal": "ok"})
	require.False(t, isErr, text)
	// The old lead had a turn as the lead.
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": old.ID, "text": "lead turn"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(old.ID, "you are the LEAD"))
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(ctx, old.ID); return th.ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": old.ID, "projectLead": no})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": worker.ID, "projectLead": yes})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		a, _ := f.mem.GetThread(ctx, old.ID)
		b, _ := f.mem.GetThread(ctx, worker.ID)
		return !a.ProjectLead && b.ProjectLead
	}, 5*time.Second, 10*time.Millisecond)
	nw, _ := f.mem.GetThread(ctx, worker.ID)
	text, isErr = f.mcp(nw, "set_project_brief", map[string]any{"brief": "new lead brief"})
	require.False(t, isErr, text)
	od, _ := f.mem.GetThread(ctx, old.ID)
	_, isErr = f.mcp(od, "set_project_brief", map[string]any{"brief": "x"})
	require.True(t, isErr, "the old lead no longer writes it")
	// The old one is told at its next turn.
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": old.ID, "text": "hi"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(old.ID, "no longer this project's lead"))
}
