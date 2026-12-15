package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
)

// mcp calls a peers tool as thread th and returns its text and error flag.
func (f *chatFix) mcp(th agent.Thread, tool string, args any) (string, bool) {
	f.t.Helper()
	th, err := f.mem.GetThread(context.Background(), th.ID)
	require.NoError(f.t, err)
	a, _ := json.Marshal(args)
	// Through the guarded path the runner uses (threads.MCPGuardedHandler):
	// an answer whose handoff is refused reads as withheld.
	raw, guard := f.chat.HandleMCPGuarded(context.Background(), th, json.RawMessage(fmt.Sprintf(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, a)))
	if guard != nil {
		release, ok := guard()
		if !ok {
			return "withheld at handoff", true
		}
		release()
	}
	var m struct {
		Result *struct {
			Content []struct{ Text string } `json:"content"`
			IsError bool                    `json:"isError"`
		} `json:"result"`
		Error *struct{ Message string } `json:"error"`
	}
	require.NoErrorf(f.t, json.Unmarshal(raw, &m), "%s", raw)
	if m.Error != nil {
		return m.Error.Message, true
	}
	return m.Result.Content[0].Text, m.Result.IsError
}

func (f *chatFix) createConductor(cookie string) (int, map[string]any) {
	f.t.Helper()
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]any{
		"agent": agent.KindClaude, "cwd": "/work/project", "machine": "box", "conductor": true}, cookie)
	var m map[string]any
	require.NoErrorf(f.t, json.Unmarshal(body, &m), "%s", body)
	return code, m
}

// One Conductor per person; it is named "Conductor"; its tools see only
// its owner's chats; its ledger round-trips and is capped.
func TestConductorCreateScopeAndLedger(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, m := f.createConductor(phone)
	require.Equalf(t, http.StatusCreated, code, "%v", m)
	require.Equal(t, "Conductor", m["name"])
	require.Equal(t, true, m["conductor"])
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)

	code, m = f.createConductor(phone)
	require.Equal(t, http.StatusConflict, code)
	require.Equal(t, "conductor_exists", m["code"])
	require.Equal(t, cond.ID, m["threadId"])

	plain := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "Builder"})
	f.putThread(agent.Thread{ID: "alice-1", Owner: alice, Name: "AliceWork", MachineName: "box", Agent: agent.KindClaude, Status: agent.ThreadIdle, Cwd: "/w"})

	txt, isErr := f.mcp(cond, "overview", map[string]any{})
	require.False(t, isErr, txt)
	require.Contains(t, txt, `"Builder"`)
	require.NotContains(t, txt, "AliceWork", "a teammate's chat")
	_, v := f.chat.Overview(context.Background(), root)
	txt, _ = f.mcp(cond, "overview", map[string]any{"since": v})
	require.Contains(t, txt, "No changes since version")

	list, _ := f.mcp(cond, "list_agents", map[string]any{})
	require.Contains(t, list, "AliceWork", "a teammate's chat is listed (messageable), marked as a teammate's")

	txt, isErr = f.mcp(plain, "overview", map[string]any{})
	require.True(t, isErr, "overview outside a Conductor: %s", txt)

	txt, isErr = f.mcp(cond, "ledger_set", map[string]any{"intents": []string{"ship proof-media"}, "aliases": map[string]string{"the builder": "Builder"}})
	require.False(t, isErr, txt)
	txt, _ = f.mcp(cond, "ledger_get", map[string]any{})
	require.Contains(t, txt, "ship proof-media")
	require.Contains(t, txt, "the builder")
	_, isErr = f.mcp(cond, "ledger_set", map[string]any{"intents": []string{strings.Repeat("x", 9000)}})
	require.True(t, isErr, "an overlong entry")
	seed := f.chat.ConductorSeed(context.Background(), cond)
	require.Contains(t, seed, "ship proof-media")
	require.Contains(t, seed, `"Builder"`)
}

// A message from another agent reaches a working chat in its running turn
// (Alex, 2026-12-08), marked as an agent's; that turn no longer carries the
// person's authority. An idle chat starts a turn; mode queue waits.
func TestAnAgentsMessageJoinsAWorkingChatsTurn(t *testing.T) {
	hold := holdAgent()
	script := func(line json.RawMessage) []json.RawMessage {
		if strings.Contains(string(line), "the API changed") {
			return nil // read mid-turn; the held turn goes on
		}
		return hold(line)
	}
	f := newChatFix(t, fixOpts{script: script})
	phone := f.bootstrap()
	code, m := f.createConductor(phone)
	require.Equal(t, http.StatusCreated, code)
	cond, err := f.mem.GetThread(context.Background(), m["id"].(string))
	require.NoError(t, err)
	builder := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "builder"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	// The person starts a long turn.
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "HOLD build it"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		th, err := f.mem.GetThread(context.Background(), builder.ID)
		return err == nil && th.ActiveRunID != ""
	}, 5*time.Second, 10*time.Millisecond)
	th, _ := f.mem.GetThread(context.Background(), builder.ID)
	require.True(t, httpapi.HoldPersonTurn(f.chat, th), "a person's own turn holds their authority")
	before, err := f.mem.GetRun(context.Background(), th.ActiveRunID)
	require.NoError(t, err)

	// The sender calls from a turn of its own (as an agent always does).
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": cond.ID, "text": "HOLD coordinate"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		c, err := f.mem.GetThread(context.Background(), cond.ID)
		return err == nil && c.ActiveRunID != ""
	}, 5*time.Second, 10*time.Millisecond)

	text, isErr := f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "the API changed, use v2"})
	require.False(t, isErr, "%s", text)
	var d struct{ Delivery, RunID string }
	require.NoError(t, json.Unmarshal([]byte(text), &d))
	require.Equal(t, "steered", d.Delivery, text)
	require.Equal(t, th.ActiveRunID, d.RunID)
	require.Eventually(t, func() bool {
		for _, l := range f.runners.receivedLines() {
			if strings.Contains(string(l), "the API changed, use v2") {
				return strings.Contains(string(l), "sent this message, not the person")
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond, "the agent got the message, marked as an agent's")
	th, _ = f.mem.GetThread(context.Background(), builder.ID)
	require.False(t, httpapi.HoldPersonTurn(f.chat, th), "the turn carries an agent's words now")
	after, err := f.mem.GetRun(context.Background(), th.ActiveRunID)
	require.NoError(t, err)
	require.Equal(t, before.SenderMode, after.SenderMode, "an agent's words do not lower the turn (Full everywhere)")

	// A restart keeps it: the taint is rebuilt from the steer.
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	th, _ = f.mem.GetThread(context.Background(), builder.ID)
	require.NotEmpty(t, th.ActiveRunID)
	require.False(t, httpapi.HoldPersonTurn(f.chat, th), "the taint was lost in a restart")
	phone = f.mint(rootPhone)
	w = f.dial(rootPhone, dialOpts{cookie: phone})

	text, isErr = f.mcp(cond, "send_message", map[string]any{"to": "builder", "text": "then run the tests", "mode": "queue"})
	require.False(t, isErr, "%s", text)
	require.NoError(t, json.Unmarshal([]byte(text), &d))
	require.Equal(t, "queued", d.Delivery)

	// An agent that runs lower (supervised) still sends at auto, so its
	// message joins the working turn (auto) instead of dropping it.
	low := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "careful", "cwd": "/work/careful"})
	ack = w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": low.ID, "permMode": agent.ModeSupervised})
	require.Truef(t, ack.OK, "%s", ack.raw)
	text, isErr = f.mcp(low, "send_message", map[string]any{"to": "builder", "text": "the API changed again"})
	require.False(t, isErr, "%s", text)
	require.NoError(t, json.Unmarshal([]byte(text), &d))
	require.NotEqual(t, "queued", d.Delivery, "an agent's message runs at auto and joins an auto turn")
}
