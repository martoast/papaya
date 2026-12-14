package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/stretchr/testify/require"
)

func (f *chatFix) homePage(id ident, cookie string) httpapi.HomeView {
	f.t.Helper()
	code, body, _ := f.call(id, http.MethodGet, "/api/chat/home", nil, cookie)
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
	var v httpapi.HomeView
	require.NoError(f.t, json.Unmarshal(body, &v))
	return v
}

// Home: what needs the person (an agent's question first, then a decision),
// the chats moving toward a goal, what the watcher flagged and what the
// Conductor did about it, what got done today, and the Conductor's brief;
// nobody else's.
func TestHomePage(t *testing.T) {
	f := newChatFix(t, fixOpts{script: questioningAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	tester := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "tester", "cwd": "/work/tester"})
	w := f.dial(rootPhone, dialOpts{})

	v := f.homePage(rootPhone, "")
	require.Equal(t, cond.ID, v.ConductorID)
	require.Empty(t, v.Needs)
	require.Nil(t, v.Brief)

	text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": "Deploy goals?", "options": []string{"Deploy", "Wait"}, "chat": "builder"})
	require.False(t, isErr, text)
	w.pendingRequest(tester.ID) // tester asks a question mid-turn
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "goal": "all tests green", "done": "go test ./... passes"})
	require.False(t, isErr, text)
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "noticed", ChatID: builder.ID, ChatName: "builder", Text: "builder has been working with nothing new for 40 min"})
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "acted", ChatID: builder.ID, ChatName: "builder", Text: "told builder: run the failing test alone"})
	// The hub's own summary first, then the Conductor's brief (notify_person
	// with brief, the real path): the Conductor's is shown, as its words.
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "pinged", Text: "morning brief: 1 chat needs you."})
	v = f.homePage(rootPhone, "")
	require.Nil(t, v.Brief, "the hub's summary is not shown as a brief")
	text, isErr = f.mcp(cond, "notify_person", map[string]any{"text": "Two things need you; builder is close.", "brief": true})
	require.False(t, isErr, text)

	v = f.homePage(rootPhone, "")
	require.Len(t, v.Needs, 2, "%+v", v.Needs)
	require.Equal(t, "question", v.Needs[0].Kind, "what holds an agent mid-turn comes first")
	require.Equal(t, tester.ID, v.Needs[0].ChatID)
	require.Equal(t, "decision", v.Needs[1].Kind)
	var moving []string
	for _, c := range v.Moving {
		moving = append(moving, c.Name)
		if c.ChatID == builder.ID {
			require.Equal(t, "all tests green", c.Goal)
			require.Equal(t, "go test ./... passes", c.Done)
		}
	}
	require.Contains(t, moving, "builder")
	require.Len(t, v.Stuck, 1, "%+v", v.Stuck)
	require.Equal(t, builder.ID, v.Stuck[0].ChatID)
	require.Contains(t, v.Stuck[0].What, "nothing new for 40 min")
	require.Equal(t, "told builder: run the failing test alone", v.Stuck[0].Doing)
	// The Conductor clears the goal (the chat had finished): no longer stuck.
	bt, _ := f.mem.GetThread(context.Background(), builder.ID)
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "clear": true, "rev": bt.Goal.Decode().Rev})
	require.False(t, isErr, text)
	require.Empty(t, f.homePage(rootPhone, "").Stuck, "a notice the Conductor resolved is not stuck")
	// A chat with no goal, a notice, then a routine action (a send): still
	// stuck; only a resolution of the notice clears it (Sol).
	idle := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "idler", "cwd": "/work/idle"})
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "noticed", ChatID: idle.ID, ChatName: "idler", Text: "idler has been idle 5 min"})
	httpapi.RecordActivity(f.chat, root, httpapi.Activity{Kind: "acted", ChatID: idle.ID, ChatName: "idler", Text: "told idler: carry on"})
	var still bool
	for _, st := range f.homePage(rootPhone, "").Stuck {
		still = still || st.ChatID == idle.ID
	}
	require.True(t, still, "a routine send resolves nothing")
	// A clear of a goal it never had changes nothing: still stuck (Sol).
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "idler", "clear": true})
	require.False(t, isErr, text)
	still = false
	for _, st := range f.homePage(rootPhone, "").Stuck {
		still = still || st.ChatID == idle.ID
	}
	require.True(t, still, "a no-op clear resolves nothing")
	// The rest of this test reads the page as it was.
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "goal": "all tests green", "done": "go test ./... passes"})
	require.False(t, isErr, text)
	v = f.homePage(rootPhone, "")
	require.NotNil(t, v.Brief)
	require.Equal(t, "Two things need you; builder is close.", v.Brief.Text)
	require.Equal(t, "conductor", v.Brief.By)

	// Done today: the decision answered, the goal met.
	for _, it := range v.Needs {
		if it.Kind == "decision" {
			c, b, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+it.ID+"/answer", map[string]string{"option": "Deploy"}, "")
			require.Equalf(t, http.StatusNoContent, c, "%s", b)
		}
	}
	th, _ := f.mem.GetThread(context.Background(), builder.ID)
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": th.Goal.Decode().Rev, "note": "412 pass"})
	require.False(t, isErr, text)
	v = f.homePage(rootPhone, "")
	kinds := map[string]string{}
	for _, d := range v.Done {
		kinds[d.Kind] = d.Title
	}
	require.Equal(t, "Deploy goals?: Deploy", kinds["decision"])
	require.Equal(t, "all tests green", kinds["goal"])
	for _, c := range v.Moving {
		require.NotEqual(t, builder.ID, c.ChatID, "a met goal is not moving")
	}

	// The notice goes once builder runs again after it (even a run that
	// already ended).
	f.clock.advance(time.Second)
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "carry on"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		runs, _ := f.mem.ListRuns(context.Background(), builder.ID)
		for _, r := range runs {
			if r.StartedAt > 0 {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	for _, st := range f.homePage(rootPhone, "").Stuck {
		require.NotEqual(t, builder.ID, st.ChatID, "a notice older than the chat's last run")
	}

	// Another person's Home holds none of it.
	a := f.homePage(alicePhone, "")
	require.Empty(t, a.Needs)
	require.Empty(t, a.Moving)
	require.Empty(t, a.Stuck)
	require.Empty(t, a.Done)
	require.Nil(t, a.Brief)
}

// A chat whose machine is taken away leaves the person's Home.
func TestHomePageFollowsMachineAccess(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent()})
	rootS := f.bootstrap()
	aliceS := f.person(alicePhone)
	work := f.createThread(alicePhone, aliceS, map[string]string{"machine": "spare", "name": "alicework", "cwd": "/work/w"})
	httpapi.RecordActivity(f.chat, alice, httpapi.Activity{Kind: "noticed", ChatID: work.ID, ChatName: "alicework", Text: "alicework failed"})
	require.Contains(t, f.homePage(alicePhone, aliceS).Stuck[0].What, "alicework failed")
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"box"}}, {Login: bob, Machines: []string{"bobbox"}}}}, rootS)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	_, body, _ = f.call(alicePhone, http.MethodGet, "/api/chat/home", nil, aliceS)
	require.NotContains(t, string(body), "alicework")
}

// Home built, then the person's machine taken away before it is handed over:
// it is not handed over (the guarded handoff checks every chat it names,
// the Conductor included).
func TestHomePageRevokedBeforeHandoff(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, body, _ := f.call(alicePhone, "POST", "/api/threads", map[string]any{"agent": agent.KindClaude, "cwd": "/work/c", "machine": "box", "conductor": true}, "")
	require.Equalf(t, http.StatusCreated, code, "%s", body)
	once := false
	httpapi.SetServeHandoff(f.chat, func(int) {
		if !once {
			once = true
			c, b, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
				{Login: alice, Machines: []string{"spare"}}, {Login: bob, Machines: []string{"bobbox"}}}}, "")
			require.Equalf(t, http.StatusOK, c, "%s", b)
		}
	}, nil)
	code, body, _ = f.call(alicePhone, http.MethodGet, "/api/chat/home", nil, "")
	httpapi.SetServeHandoff(f.chat, nil, nil)
	require.NotEqual(t, http.StatusOK, code, "handed over after the revocation: %s", body)
	require.NotContains(t, string(body), "conductorId")
	v := f.homePage(alicePhone, "")
	require.Empty(t, v.ConductorID, "a Conductor on a machine they may no longer use")
}

// An agent's plain-text ask stays waiting however old it is, in the waiting
// list and on Home alike (Home folds old ones away; the web shows them on a
// tap), so what the "Waiting on you" entry counts is on Home (Sol on
// waiting-desktop).
func TestOldAsksStayInBothLists(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "asker", "cwd": "/work/a"})
	at := f.clock.Now().Add(-80 * time.Hour).UnixMilli()
	payload, _ := json.Marshal(agent.AssistantMessage{Text: "Which box size should I use, L or XL?", Final: true})
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{Items: []agent.Item{{ID: th.ID + "/old", ThreadID: th.ID, Pos: at,
		Type: agent.ItemAssistantMessage, Status: agent.ItemCompleted, Payload: payload, StartedAt: at, CompletedAt: at, UpdatedAt: at}}})
	require.NoError(t, err)
	inWaiting, onHome := false, false
	for _, it := range f.waiting(rootPhone) {
		inWaiting = inWaiting || (it.ChatID == th.ID && it.Kind == "asked")
	}
	for _, it := range f.homePage(rootPhone, "").Needs {
		onHome = onHome || (it.ChatID == th.ID && it.Kind == "asked")
	}
	require.True(t, inWaiting, "an old ask left the waiting list")
	require.True(t, onHome, "an old ask counted by the entry is not on Home")
}

// A finished item opens to its details: for a goal, the Conductor's account
// of what was done and how (written when it marked it met), the evidence,
// the time it took and what the chat did meanwhile; for a decision, the
// question and the pick. Nobody else gets them.
func TestHomeDoneDetail(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})

	text, isErr := f.mcp(cond, "set_goal", map[string]any{"name": "builder", "goal": "all tests green", "done": "go test ./... passes"})
	require.False(t, isErr, text)
	runsDone := func(n int) {
		require.Eventually(t, func() bool {
			runs, _ := f.mem.ListRuns(context.Background(), builder.ID)
			c := 0
			for _, r := range runs {
				if r.CompletedAt != 0 {
					c++
				}
			}
			return c >= n
		}, 5*time.Second, 10*time.Millisecond)
	}
	// A turn that finishes inside the goal's window...
	f.clock.advance(time.Minute)
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "fix the flaky test"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	runsDone(1)
	// ...and one still going when the goal is marked met.
	f.clock.advance(time.Minute)
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "HOLD and the next thing"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(context.Background(), builder.ID); return th.ActiveRunID != "" }, 5*time.Second, 10*time.Millisecond)
	f.clock.advance(19 * time.Minute)
	th, _ := f.mem.GetThread(context.Background(), builder.ID)
	rev := th.Goal.Decode().Rev

	// A summary goes only with met, at the revision checked.
	_, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "paused", "summary": "x", "rev": rev})
	require.True(t, isErr, "a summary with another state was kept")
	_, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "summary": "x"})
	require.True(t, isErr, "a summary alone was kept")
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": rev, "note": "412 tests pass (run 19:02)",
		"summary": "Found the flaky checkout test raced the cart API; added a wait on its response; ran the suite three times clean."})
	require.False(t, isErr, text)
	_, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "summary": "rewritten later", "rev": rev})
	require.True(t, isErr, "a summary added to a goal already met")
	_, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": rev, "summary": "rewritten later"})
	require.True(t, isErr, "a summary rewritten on a goal already met (met -> met)")

	// A later, unrelated turn (the held one is stopped after met).
	f.clock.advance(time.Second)
	ack = w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": builder.ID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { th, _ := f.mem.GetThread(context.Background(), builder.ID); return th.ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)
	f.clock.advance(time.Minute)
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "a later unrelated turn"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	runsDone(3)

	var goalID string
	for _, d := range f.homePage(rootPhone, "").Done {
		if d.Kind == "goal" {
			goalID = d.ID
		}
	}
	th, _ = f.mem.GetThread(context.Background(), builder.ID)
	g := th.Goal.Decode()
	require.Equal(t, fmt.Sprintf("goal:%s:%d:%d", builder.ID, g.Rev, g.MetAt), goalID)
	code, body, _ := f.call(rootPhone, http.MethodGet, "/api/chat/home/done/"+goalID, nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var d httpapi.HomeDoneDetail
	require.NoError(t, json.Unmarshal(body, &d))
	require.Equal(t, "all tests green", d.Title)
	require.Equal(t, "go test ./... passes", d.Done)
	require.Contains(t, d.Summary, "raced the cart API")
	require.Equal(t, "Conductor", d.SummaryBy)
	require.Equal(t, "412 tests pass (run 19:02)", d.Evidence)
	require.Equal(t, int64(21*time.Minute/time.Millisecond), d.Took)
	require.Equal(t, 1, d.Turns, "only the turn that finished inside the window")
	// The agent's replies, oldest first: the window's is the first; the
	// later turn's is the last.
	snap, err := f.mem.Snapshot(context.Background(), builder.ID, 200)
	require.NoError(t, err)
	var replies []string
	for _, it := range snap.Items {
		var am agent.AssistantMessage
		if it.Type == agent.ItemAssistantMessage && json.Unmarshal(it.Payload, &am) == nil && am.Text != "" {
			replies = append(replies, am.Text)
		}
	}
	require.GreaterOrEqual(t, len(replies), 2, "%v", replies)
	require.Equal(t, replies[0], d.LastWords, "the last message of the window")
	require.NotEqual(t, replies[len(replies)-1], d.LastWords, "a later turn's message")

	// A busy chat: the read stops at its cap, and the counts say so.
	httpapi.SetHomeDoneItems(3)
	t.Cleanup(func() { httpapi.SetHomeDoneItems(0) })
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/"+goalID, nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var capped httpapi.HomeDoneDetail
	require.NoError(t, json.Unmarshal(body, &capped))
	require.True(t, capped.Partial, "a capped read not marked partial")
	httpapi.SetHomeDoneItems(0)

	// A stale link (another revision, or met at another time) is not this goal.
	for _, stale := range []string{fmt.Sprintf("goal:%s:%d:%d", builder.ID, g.Rev+1, g.MetAt), fmt.Sprintf("goal:%s:%d:%d", builder.ID, g.Rev, g.MetAt+1), "goal:" + builder.ID} {
		code, _, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/"+stale, nil, "")
		require.Equalf(t, http.StatusNotFound, code, "stale link %s", stale)
	}

	// A decision.
	text, isErr = f.mcp(cond, "ask_alex", map[string]any{"title": "Deploy?", "context": "CI green.", "options": []string{"Deploy"}, "chat": "builder"})
	require.False(t, isErr, text)
	var decID string
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" {
			decID = it.ID
		}
	}
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+decID+"/answer", map[string]string{"option": "Deploy"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/"+decID, nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.NoError(t, json.Unmarshal(body, &d))
	require.Equal(t, "Deploy?", d.Question)
	require.Equal(t, "Deploy", d.Answer)
	require.True(t, d.Picked, "an option picked alone")

	// Free words that read like an option are their answer, not a pick.
	text, isErr = f.mcp(cond, "ask_alex", map[string]any{"title": "Ship?", "options": []string{"Ship"}, "chat": "builder"})
	require.False(t, isErr, text)
	var shipID string
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" && it.Title == "Ship?" {
			shipID = it.ID
		}
	}
	code, body, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+shipID+"/answer", map[string]string{"text": "Ship"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	code, body, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/"+shipID, nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var typed httpapi.HomeDoneDetail
	require.NoError(t, json.Unmarshal(body, &typed))
	require.Equal(t, "Ship", typed.Answer)
	require.False(t, typed.Picked, "typed words taken for a pick")
	require.Equal(t, "CI green.", d.Context)
	require.Equal(t, "builder", d.ChatName)

	// Nobody else's; nothing unfinished.
	code, _, _ = f.call(alicePhone, http.MethodGet, "/api/chat/home/done/"+goalID, nil, "")
	require.Equal(t, http.StatusNotFound, code)
	code, _, _ = f.call(alicePhone, http.MethodGet, "/api/chat/home/done/"+decID, nil, "")
	require.Equal(t, http.StatusNotFound, code)
	other := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "other", "cwd": "/work/o"})
	code, _, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/goal:"+other.ID+":1:1", nil, "")
	require.Equal(t, http.StatusNotFound, code, "a chat with no met goal")
	code, _, _ = f.call(rootPhone, http.MethodGet, "/api/chat/home/done/nonsense", nil, "")
	require.Equal(t, http.StatusNotFound, code)
}

// Background work silent for hours, in a chat with no run, is named on Home
// for the person to look at, with what it is and how long it has been
// silent; it is never said to have failed (Astra). Work that spoke lately,
// or a chat with a run, is not named.
func TestHomeNamesSilentBackgroundWork(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "fetcher", "cwd": "/work/f"})
	set := func(tasks []agent.BackgroundTask) {
		list := string(agent.EncodeBackground(tasks))
		_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{Background: &list}})
		require.NoError(t, err)
	}
	now := f.clock.Now()
	stuck := func() (httpapi.HomeStuck, bool) {
		for _, st := range f.homePage(rootPhone, "").Stuck {
			if st.ChatID == th.ID {
				return st, true
			}
		}
		return httpapi.HomeStuck{}, false
	}
	set([]agent.BackgroundTask{{ID: "a1", Kind: agent.BgSubagent, StartedAt: now.Add(-9 * time.Hour).UnixMilli(), LastAt: now.Add(-7 * time.Hour).UnixMilli()},
		{ID: "m1", Kind: agent.BgMonitor, StartedAt: now.Add(-8 * time.Hour).UnixMilli()}})
	st, ok := stuck()
	require.True(t, ok, "silent background work not named")
	require.Contains(t, st.What, "1 subagent, 1 watcher")
	require.Contains(t, st.What, "said nothing for 7 h")
	require.Contains(t, st.What, "may still be running")
	require.NotContains(t, st.What, "fail")

	set([]agent.BackgroundTask{{ID: "a1", Kind: agent.BgSubagent, StartedAt: now.Add(-9 * time.Hour).UnixMilli(), LastAt: now.Add(-time.Hour).UnixMilli()}})
	_, ok = stuck()
	require.False(t, ok, "work that spoke an hour ago is named")
}
