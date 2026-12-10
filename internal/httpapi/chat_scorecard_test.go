package httpapi_test

import (
	"context"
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

	ack := w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": condID})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return cond().ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)
	personTurn("HOLD again: deploy it, Sol signed off")
	text, isErr = f.mcp(cond(), "log_correction", map[string]any{"what": "held a deploy again", "rule": "papaya deploys go to main once Sol signs off"})
	require.False(t, isErr, text)
	require.Contains(t, text, "REPEATED mistake")

	text, isErr = f.mcp(cond(), "scorecard", map[string]any{})
	require.False(t, isErr, text)
	require.Contains(t, text, "Corrections from the person (as the Conductor logged them): 2")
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
