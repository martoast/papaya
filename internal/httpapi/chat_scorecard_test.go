package httpapi_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

// A correction is logged from a turn the person started, once per their
// message; its rule joins the standing instructions as the Conductor's
// proposal; the same rule from a later correction is a repeated mistake;
// outside a person's turn nothing is logged; the scorecard counts them.
func TestLogCorrectionAndScorecard(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond := func() agent.Thread { th, _ := f.mem.GetThread(context.Background(), condID); return th }
	w := f.dial(rootPhone, dialOpts{})
	personTurn := func(text string) {
		ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": condID, "text": text})
		require.Truef(t, ack.OK, "%s", ack.raw)
		require.Eventually(t, func() bool { return cond().ActiveRunID != "" }, 5*time.Second, 10*time.Millisecond)
	}

	_, isErr := f.mcp(cond(), "log_correction", map[string]any{"what": "made up", "rule": "x"})
	require.True(t, isErr, "logged with no person's turn")

	personTurn("HOLD no, deploy Papaya straight to main once Sol signs off")
	text, isErr := f.mcp(cond(), "log_correction", map[string]any{"what": "held the deploy", "rule": "Papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "kept as your proposal")
	text, _ = f.mcp(cond(), "log_correction", map[string]any{"what": "held the deploy", "rule": "Papaya deploys go to main once Sol signs off"})
	require.Contains(t, text, "already logged", "the same message counted twice")
	text, _ = f.mcp(cond(), "ledger_get", map[string]any{})
	require.Contains(t, text, "Papaya deploys go to main once Sol signs off")
	require.Contains(t, text, "proposed by the Conductor from your correction")

	next := func(text string) {
		ack := w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": condID})
		require.Truef(t, ack.OK, "%s", ack.raw)
		require.Eventually(t, func() bool { return cond().ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)
		personTurn(text)
	}

	// Said again while it is only a proposal: awaiting confirmation, not a
	// repeated mistake.
	next("HOLD again: deploy it, Sol signed off")
	text, isErr = f.mcp(cond(), "log_correction", map[string]any{"what": "held a deploy again", "rule": "papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "still awaiting their confirmation")

	// Once the person confirmed it (it is in standing), the same correction
	// is a repeated mistake.
	text, isErr = f.mcp(cond(), "ledger_set", map[string]any{"intents": []string{}, "standing": []string{"Papaya deploys go to main once Sol signs off"}, "aliases": map[string]string{}, "proposals": []string{}})
	require.False(t, isErr, text)
	next("HOLD you held it AGAIN")
	text, isErr = f.mcp(cond(), "log_correction", map[string]any{"what": "held a deploy a third time", "rule": "papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "REPEATED mistake")

	text, isErr = f.mcp(cond(), "scorecard", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "Corrections from the person (as the Conductor logged them): 3")
	require.Contains(t, text, "Repeated mistakes (a correction a rule already covered): 1")
}

// A turn Papaya composed for the person (a decision answered in the
// waiting list) is not a correction's source.
func TestLogCorrectionRefusesAComposedTurn(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond := func() agent.Thread { th, _ := f.mem.GetThread(context.Background(), condID); return th }
	text, isErr := f.mcp(cond(), "ask_alex", map[string]any{"title": "HOLD ship?", "options": []string{"HOLD yes"}})
	require.False(t, isErr, text)
	var id string
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" {
			id = it.ID
		}
	}
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "HOLD yes"}, "")
	require.Equalf(t, 204, code, "%s", body)
	require.Eventually(t, func() bool { return cond().ActiveRunID != "" }, 5*time.Second, 10*time.Millisecond)
	text, isErr = f.mcp(cond(), "log_correction", map[string]any{"what": "x", "rule": "y"})
	require.True(t, isErr, "logged from a composed turn: %s", text)
}

// The tool text the Conductor reads says a learned rule is a proposal,
// promoted only on the person's explicit confirmation.
func TestCorrectionPromptsSayProposal(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	raw := f.chat.HandleMCP(context.Background(), cond, json.RawMessage(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	require.Contains(t, string(raw), "kept as your PROPOSAL")
	raw = f.chat.HandleMCP(context.Background(), cond, json.RawMessage(`{"jsonrpc":"2.0","id":2,"method":"initialize","params":{}}`))
	require.Contains(t, string(raw), "only when they explicitly confirm it")
	require.NotContains(t, string(raw), "adds the rule to your standing instructions")
}

// A goal earns its score only on the Conductor's real change to met, in the
// goal's own transaction: not when the person marked it met and the
// Conductor's call changes nothing, not twice for one revision.
func TestGoalMetScoredFromTheCommittedChange(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	a := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "alpha", "cwd": "/work/alpha"})
	b := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "beta", "cwd": "/work/beta"})
	w := f.dial(rootPhone, dialOpts{})
	for _, th := range []agent.Thread{a, b} {
		ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "goal": map[string]any{"text": "ship"}})
		require.Truef(t, ack.OK, "%s", ack.raw)
	}
	rev := func(id string) int64 { th, _ := f.mem.GetThread(context.Background(), id); return th.Goal.Decode().Rev }
	count := func() int {
		n, err := f.mem.CountScores(context.Background(), root, 0, 1<<62)
		require.NoError(t, err)
		return n["goal-met"]
	}
	// alpha: the person marks it met; the Conductor's met is a no-op.
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": a.ID, "goal": map[string]any{"state": "met"}})
	require.Truef(t, ack.OK, "%s", ack.raw)
	_, _ = f.mcp(cond, "set_goal", map[string]any{"name": "alpha", "state": "met", "rev": rev(a.ID)})
	require.Equal(t, 0, count(), "scored a goal the person marked met")
	// beta: the Conductor marks it met, then again.
	text, isErr := f.mcp(cond, "set_goal", map[string]any{"name": "beta", "state": "met", "rev": rev(b.ID), "note": "shipped"})
	require.False(t, isErr, text)
	require.Equal(t, 1, count())
	_, _ = f.mcp(cond, "set_goal", map[string]any{"name": "beta", "state": "met", "rev": rev(b.ID)})
	require.Equal(t, 1, count(), "scored twice")
}
