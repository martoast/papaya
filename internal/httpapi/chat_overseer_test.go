package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// questioningAgent asks one question card (AskUserQuestion) every turn; the
// answer finishes the turn.
func questioningAgent() func(json.RawMessage) []json.RawMessage {
	var mu sync.Mutex
	turns := 0
	pending := map[string]string{}
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
			Request   struct {
				Subtype string `json:"subtype"`
				Mode    string `json:"mode"`
			} `json:"request"`
			Response struct {
				RequestID string `json:"request_id"`
			} `json:"response"`
		}
		_ = json.Unmarshal(line, &m)
		mu.Lock()
		defer mu.Unlock()
		switch m.Type {
		case "control_request":
			resp := map[string]any{}
			if m.Request.Subtype == "set_permission_mode" {
				resp["mode"] = m.Request.Mode
			}
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": resp}})}
		case "control_response":
			uuid, ok := pending[m.Response.RequestID]
			if !ok {
				return nil
			}
			delete(pending, m.Response.RequestID)
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + uuid, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": "done"}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": uuid}),
			}
		case "user":
			turns++
			rid := fmt.Sprintf("q%d", turns)
			pending[rid] = m.UUID
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "control_request", "request_id": rid, "request": map[string]any{
					"subtype": "can_use_tool", "tool_name": "AskUserQuestion", "tool_use_id": "tu" + rid,
					"input": map[string]any{"questions": []any{map[string]any{"question": "Which environment?", "header": "Env",
						"options": []any{map[string]any{"label": "staging"}, map[string]any{"label": "prod"}}}}}}}),
			}
		}
		return nil
	}
}

// The Conductor answers a question card for the person (exact question
// texts, never an approval), sets goals the overview shows, and keeps agent
// notes; ledger_set without them keeps both.
func TestConductorAnswersSetsGoalsAndKeepsNotes(t *testing.T) {
	f := newChatFix(t, fixOpts{script: questioningAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	req := w.pendingRequest(builder.ID)
	require.Equal(t, agent.ReqQuestion, req.Kind)

	text, isErr := f.mcp(cond, "answer_question", map[string]any{"name": "builder", "answers": map[string]string{"which env": "staging"}})
	require.True(t, isErr, text)
	require.Contains(t, text, `"Which environment?"`, "the refusal gives the exact text")

	text, isErr = f.mcp(cond, "answer_question", map[string]any{"name": "builder", "answers": map[string]string{"Which environment?": "staging"}})
	require.False(t, isErr, text)
	require.Eventually(t, func() bool {
		for _, l := range f.runners.receivedLines() {
			if strings.Contains(string(l), "control_response") && strings.Contains(string(l), "staging") {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the answer reached the agent")
	require.Eventually(t, func() bool {
		th, _ := f.mem.GetThread(context.Background(), builder.ID)
		return th.PendingRequestID == ""
	}, 5*time.Second, 10*time.Millisecond)

	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "goal": "all tests green on main", "done": "go test ./... passes", "budgetMinutes": 120})
	require.False(t, isErr, text)
	th, _ := f.mem.GetThread(context.Background(), builder.ID)
	g := th.Goal.Decode()
	require.NotNil(t, g, "the goal is on the chat")
	require.Equal(t, "all tests green on main", g.Text)
	require.Equal(t, "go test ./... passes", g.Done)
	require.Equal(t, 120, g.BudgetMin)
	require.Equal(t, agent.GoalActive, g.State)
	require.Equal(t, "Conductor", g.SetBy)
	text, isErr = f.mcp(cond, "note_agent", map[string]any{"name": "builder", "note": "waits for go-aheads; nudge it"})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond, "overview", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, fmt.Sprintf("goal (rev %d): all tests green on main; done when: go test ./... passes", g.Rev))

	text, isErr = f.mcp(cond, "ledger_set", map[string]any{"intents": []string{"x"}, "standing": []string{"straight to main"}, "aliases": map[string]string{}})
	require.False(t, isErr, text)
	text, isErr = f.mcp(cond, "ledger_get", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "waits for go-aheads", "ledger_set kept the agent notes")

	// Met needs the revision checked; a stale one is refused.
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "note": "412 tests pass (run 19:02)"})
	require.True(t, isErr, "met without a revision: %s", text)
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": g.Rev + 7, "note": "x"})
	require.True(t, isErr, "met for another revision: %s", text)
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": g.Rev, "note": "412 tests pass (run 19:02)"})
	require.False(t, isErr, text)
	th, _ = f.mem.GetThread(context.Background(), builder.ID)
	g = th.Goal.Decode()
	require.Equal(t, agent.GoalMet, g.State)
	require.Equal(t, "412 tests pass (run 19:02)", g.Note)
	require.NotZero(t, g.MetAt)

	_, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "nobody", "goal": "x"})
	require.True(t, isErr, "a goal for an agent that does not exist")
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "clear": true, "rev": g.Rev})
	require.False(t, isErr, text)
	th, _ = f.mem.GetThread(context.Background(), builder.ID)
	require.Nil(t, th.Goal.Decode(), "cleared")
}

// The person sets a goal from the page; pressing Stop pauses it; resuming
// moves its start on by the paused time.
func TestGoalFromThePageAndStopPausesIt(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship the page", "done": "live on main", "budgetMin": 60}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": ""}})
	require.False(t, ack.OK, "an empty goal text is refused (clear removes it)")
	w.pendingRequest(th.ID) // a turn is running
	ack = w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), th.ID)
	g := x.Goal.Decode()
	require.NotNil(t, g)
	require.Equal(t, agent.GoalPaused, g.State)
	require.Equal(t, "you", g.SetBy)
	require.Contains(t, g.Note, "stopped")
	setAt := g.SetAt
	f.clock.advance(10 * time.Minute)
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "active"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	g = x.Goal.Decode()
	require.Equal(t, agent.GoalActive, g.State)
	require.Equal(t, setAt+(10*time.Minute).Milliseconds(), g.SetAt, "the budget did not run while paused")
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"clear": true}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	require.Nil(t, x.Goal.Decode())
}

// A turn that ends on a question asked in plain text wakes the Conductor
// with the agent's last words.
func TestWatcherCatchesAQuestionLeftInAReply(t *testing.T) {
	f := newChatFix(t, fixOpts{script: replyingAgent("Tests pass.\n\nWant me to deploy it to main?"), anyDevice: true,
		extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	httpapi.WatchPass(f.chat) // seen before the turn: its ending is news
	w := f.dial(rootPhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "run the tests"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		x, _ := f.mem.GetThread(context.Background(), th.ID)
		return x.ActiveRunID == "" && x.LastSeq > 0
	}, 5*time.Second, 10*time.Millisecond)
	httpapi.WatchPass(f.chat)
	f.clock.advance(3 * time.Minute)
	httpapi.WatchPass(f.chat)
	require.True(t, f.hubWrote(condID, "asked a question in its reply"), "the Conductor was told")
	require.True(t, f.hubWrote(condID, "deploy it to main?"), "with the agent's last words")
}

// replyingAgent finishes every turn at once with text.
func replyingAgent(text string) func(json.RawMessage) []json.RawMessage {
	return func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type      string `json:"type"`
			UUID      string `json:"uuid"`
			RequestID string `json:"request_id"`
		}
		_ = json.Unmarshal(line, &m)
		switch m.Type {
		case "control_request":
			return []json.RawMessage{jsonLine(map[string]any{"type": "control_response", "response": map[string]any{
				"subtype": "success", "request_id": m.RequestID, "response": map[string]any{}}})}
		case "user":
			return []json.RawMessage{
				jsonLine(map[string]any{"type": "command_lifecycle", "command_uuid": m.UUID, "state": "started"}),
				jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "msg-" + m.UUID, "role": "assistant",
					"content": []any{map[string]any{"type": "text", "text": text}}}}),
				jsonLine(map[string]any{"type": "result", "subtype": "success", "result": "done", "user_message_uuid": m.UUID}),
			}
		}
		return nil
	}
}

// Sol, goals-9aad0e9: only the owner or their Conductor sets a goal; any
// stop pauses it; the Conductor cannot override a pause the person made;
// a change to a goal that does not exist is refused; inactive time never
// counts against the budget.
func TestGoalAuthorityStopsAndClock(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})

	// A goal change with no goal is refused, not acknowledged.
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "met"}})
	require.False(t, ack.OK, "%s", ack.raw)

	// Another person (an admin too) cannot set the owner's goal.
	ali := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "name": "alis", "cwd": "/work/alis"})
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": ali.ID, "goal": map[string]any{"text": "mine now"}})
	require.False(t, ack.OK, "an admin set a teammate's goal: %s", ack.raw)

	// A forced stop pauses the goal, by the person; the Conductor cannot resume it.
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it", "budgetMin": 60}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	mine.pendingRequest(th.ID)
	ack = mine.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID, "force": true})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), th.ID)
	g := x.Goal.Decode()
	require.Equal(t, agent.GoalPaused, g.State, "a forced stop pauses the goal")
	require.Equal(t, "you", g.PausedBy)
	text, isErr := f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "active"})
	require.True(t, isErr, "the Conductor resumed a goal the person paused: %s", text)
	require.Contains(t, text, "the person paused")

	// Paused then met: the pause does not count; met then active: nor does
	// the time it was met.
	setAt := g.SetAt
	f.clock.advance(10 * time.Minute)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "met"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	f.clock.advance(5 * time.Minute)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "active"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	g = x.Goal.Decode()
	require.Equal(t, setAt+(15*time.Minute).Milliseconds(), g.SetAt, "15 inactive minutes moved the start on")
	rev := g.Rev

	// New done criteria make a new revision; so does clearing and setting
	// the same words again: a check of the old one never marks it met.
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"done": "live on main"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	require.Greater(t, x.Goal.Decode().Rev, rev, "done criteria changed: new revision")
	rev = x.Goal.Decode().Rev
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"clear": true}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	require.Greater(t, x.Goal.Decode().Rev, rev, "cleared and set again: a revision never used")
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "state": "met", "rev": rev})
	require.True(t, isErr, "an old revision marked the new goal met: %s", text)

	// A stop with nothing running pauses it too.
	ack = mine.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	require.Equal(t, agent.GoalPaused, x.Goal.Decode().State)
}

// Sol, goals-d09a899 2: the Conductor's messages do not restart a chat whose
// goal its owner paused; another person stopping it does not pause the
// owner's goal.
func TestOwnerPauseFencesTheConductor(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	text, isErr := f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "keep going"})
	require.False(t, isErr, "an active goal takes the Conductor's messages: %s", text)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "paused"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	text, isErr = f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "keep going", "mode": "queue"})
	require.True(t, isErr, "the Conductor restarted a chat its owner paused: %s", text)

	// Alice's chat, stopped by root (an admin): her goal stays active.
	ali := f.createThread(alicePhone, "", map[string]string{"machine": "spare", "name": "alis", "cwd": "/work/alis"})
	hers := f.dial(alicePhone, dialOpts{})
	ack = hers.do(map[string]any{"type": agent.CmdThreadSet, "threadId": ali.ID, "goal": map[string]any{"text": "her goal"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = mine.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": ali.ID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), ali.ID)
	require.Equal(t, agent.GoalActive, x.Goal.Decode().State, "another person's stop paused her goal")
}

// Sol, goals-d09a899 3: the budget notice is given once per goal revision,
// across a restart and a budget edit.
func TestBudgetNoticeOncePerRevision(t *testing.T) {
	var p pushLog
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1; o.PushHook = p.push }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it", "budgetMin": 30}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	httpapi.WatchPass(f.chat)
	f.clock.advance(31 * time.Minute)
	httpapi.WatchPass(f.chat)
	count := func() int {
		n := 0
		for _, s := range p.all() {
			if strings.Contains(s, "past its goal's budget") {
				n++
			}
		}
		return n
	}
	require.Equal(t, 1, count(), "%v", p.all())
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"budgetMin": 20}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	httpapi.WatchPass(f.chat)
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	httpapi.WatchPass(f.chat)
	require.Equal(t, 1, count(), "repeated after a budget edit or a restart: %v", p.all())
}

// Sol, goals-4a0987a: an unattended met never rides on a new goal or new
// criteria in the same edit, an unattended clear names the revision, and a
// Conductor message queued before the owner paused the goal never starts.
func TestGoalMetClearAndQueuedAfterPause(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), th.ID)
	rev := x.Goal.Decode().Rev
	text, isErr := f.mcp(cond, "set_goal", map[string]any{"name": "builder", "goal": "something else", "state": "met", "rev": rev})
	require.True(t, isErr, "met rode on a new goal: %s", text)
	text, isErr = f.mcp(cond, "set_goal", map[string]any{"name": "builder", "clear": true})
	require.True(t, isErr, "an unattended clear without a revision: %s", text)

	// A turn runs; the Conductor queues a message; the owner pauses; the
	// turn ends: the queued message is dropped, not started.
	mine.pendingRequest(th.ID)
	text, isErr = f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "QUEUED-NEXT-STEP", "mode": "queue"})
	require.False(t, isErr, text)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "paused"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = mine.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.False(t, f.hubWroteWithin(th.ID, "QUEUED-NEXT-STEP", 500*time.Millisecond), "the queued message started after the pause")
}

// Sol, goals-d047e21: the budget mark is the watcher's alone; new done
// criteria take a met goal back to active.
func TestBudgetMarkAndCriteriaAfterMet(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it", "done": "on main"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), th.ID)
	rev := x.Goal.Decode().Rev
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"budgetNoticed": true, "rev": rev}})
	require.False(t, ack.OK, "a person set the watcher's budget mark: %s", ack.raw)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "met", "note": "it is on main"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"done": "on main and announced"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	g := x.Goal.Decode()
	require.Equal(t, agent.GoalActive, g.State, "new criteria are not checked yet")
	require.Empty(t, g.Note, "the old evidence went with the old criteria")
	require.Greater(t, g.Rev, rev)
}

// Sol, goals-bb72dc3d: reopening a met goal by new criteria does not charge
// the time it stood met.
func TestReopenedGoalKeepsItsClock(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	mine := f.dial(rootPhone, dialOpts{})
	ack := mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship it", "budgetMin": 60}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ := f.mem.GetThread(context.Background(), th.ID)
	setAt := x.Goal.Decode().SetAt
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"state": "met"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	f.clock.advance(20 * time.Minute)
	ack = mine.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"done": "and announced"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	x, _ = f.mem.GetThread(context.Background(), th.ID)
	require.Equal(t, setAt+(20*time.Minute).Milliseconds(), x.Goal.Decode().SetAt)
}
