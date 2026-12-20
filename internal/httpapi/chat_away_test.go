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

// An away seat (P2): a person on a linked Papaya answers in a chat shared
// with them with their own model, on their own hub and machine. Only text
// crosses: the owner's chat gets their question and answer as an away
// answer, told to the owner's agent at its next turn.
func TestAwayTurnRoundTrip(t *testing.T) {
	httpapi.AwayPollEvery = 20 * time.Millisecond
	a, b, aT, _ := linked(t)
	la, lb := a.links(t)[0], b.links(t)[0]
	ctx := context.Background()

	// A viewer cannot take a turn.
	code, body, _ := a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "viewer"}, a.rootS)
	require.Equal(t, http.StatusCreated, code, string(body))
	var sh agent.Share
	require.NoError(t, json.Unmarshal(body, &sh))
	code, body, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+aT.ID+"/away", map[string]any{"text": "hi", "machine": "box"}, b.rootS)
	require.Equal(t, http.StatusUnprocessableEntity, code, string(body))
	code, _, _ = a.f.call(rootPhone, http.MethodDelete, "/api/shares/"+sh.ID, nil, a.rootS)
	require.Equal(t, http.StatusNoContent, code)

	// The owner's chat has said something, and run a command on its machine.
	w := a.f.dial(rootPhone, dialOpts{cookie: a.rootS})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": aT.ID, "text": "OWNER-CONTEXT about the box"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { th, _ := a.f.mem.GetThread(ctx, aT.ID); return th.ActiveRunID == "" }, 5*time.Second, 10*time.Millisecond)

	code, body, _ = a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "collaborator"}, a.rootS)
	require.Equal(t, http.StatusCreated, code, string(body))
	code, body, _ = b.f.call(rootPhone, http.MethodPost, "/api/shared/"+lb.ID+"/"+aT.ID+"/away", map[string]any{"text": "AWAY-QUESTION", "machine": "box"}, b.rootS)
	require.Equal(t, http.StatusOK, code, string(body))
	var got struct{ Lease, Mirror, RunID string }
	require.NoError(t, json.Unmarshal(body, &got))

	// The turn ran on b's own chat, given the conversation as text.
	require.True(t, b.f.hubWrote(got.Mirror, "OWNER-CONTEXT about the box"))
	require.True(t, b.f.hubWrote(got.Mirror, "AWAY-QUESTION"))
	require.True(t, b.f.hubWrote(got.Mirror, "NO access to that chat's machine or files"))
	mirror, err := b.f.mem.GetThread(ctx, got.Mirror)
	require.NoError(t, err)
	require.Equal(t, root, mirror.Owner)

	// Its answer came back into the owner's chat as an away answer.
	var aw agent.AwayAnswer
	require.Eventually(t, func() bool {
		items, _, _ := a.f.mem.ListItems(ctx, aT.ID, 0, "")
		for _, it := range items {
			if it.Type == agent.ItemAway {
				_ = json.Unmarshal(it.Payload, &aw)
				return true
			}
		}
		return false
	}, 10*time.Second, 20*time.Millisecond)
	require.Equal(t, root, aw.From)
	require.Equal(t, "AWAY-QUESTION", aw.Question)
	require.NotEmpty(t, aw.Answer)

	// The owner's agent is told at its next turn, as context without authority.
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": aT.ID, "text": "next"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, a.f.hubWrote(aT.ID, "since your last turn, in this chat shared with them"))
	require.True(t, a.f.hubWrote(aT.ID, "AWAY-QUESTION"))
}

// The lease: one away turn at a time per chat; a lapsed lease frees the
// chat and drops a late answer; a share taken back mid-turn drops it too.
func TestAwayLease(t *testing.T) {
	defer func(d time.Duration) { httpapi.AwayLeaseTTL = d }(httpapi.AwayLeaseTTL)
	httpapi.AwayLeaseTTL = 300 * time.Millisecond
	a, b, aT, _ := linked(t)
	la := a.links(t)[0]
	code, body, _ := a.f.call(rootPhone, http.MethodPost, "/api/shares", map[string]any{"kind": "thread", "targetId": aT.ID, "linkId": la.ID, "login": root, "role": "collaborator"}, a.rootS)
	require.Equal(t, http.StatusCreated, code, string(body))
	var sh agent.Share
	require.NoError(t, json.Unmarshal(body, &sh))
	claim := func() (int, string) {
		code, body := b.raw(t, http.MethodPost, "/api/federation/v1/shared/"+aT.ID+"/away", map[string]string{"for": root, "question": "q"}, nil)
		var c struct{ Lease string }
		_ = json.Unmarshal(body, &c)
		return code, c.Lease
	}
	code, first := claim()
	require.Equal(t, http.StatusOK, code)
	code, _ = claim()
	require.Equal(t, http.StatusConflict, code, "one at a time")
	a.f.clock.advance(time.Second) // the owner hub's clock
	code, second := claim()
	require.Equal(t, http.StatusOK, code, "a lapsed lease frees the chat")
	code, _ = b.raw(t, http.MethodPost, "/api/federation/v1/shared/"+aT.ID+"/away/"+first, map[string]string{"for": root, "answer": "late", "model": "x"}, nil)
	require.Equal(t, http.StatusUnprocessableEntity, code, "a lapsed lease's answer is dropped")

	// The share taken back mid-turn: the answer is dropped.
	code, _, _ = a.f.call(rootPhone, http.MethodDelete, "/api/shares/"+sh.ID, nil, a.rootS)
	require.Equal(t, http.StatusNoContent, code)
	code, body = b.raw(t, http.MethodPost, "/api/federation/v1/shared/"+aT.ID+"/away/"+second, map[string]string{"for": root, "answer": "after revoke", "model": "x"}, nil)
	require.NotEqual(t, http.StatusOK, code, string(body))
	items, _, err := a.f.mem.ListItems(context.Background(), aT.ID, 0, "")
	require.NoError(t, err)
	for _, it := range items {
		require.NotEqual(t, agent.ItemAway, it.Type, "no answer kept: %s", it.Payload)
		require.False(t, strings.Contains(string(it.Payload), "after revoke"))
	}
}
