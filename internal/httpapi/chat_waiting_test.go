package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/stretchr/testify/require"
)

func (f *chatFix) waiting(id ident) []httpapi.WaitingItem {
	f.t.Helper()
	code, body, _ := f.call(id, http.MethodGet, "/api/chat/waiting", nil, "")
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
	var v struct{ Items []httpapi.WaitingItem }
	require.NoError(f.t, json.Unmarshal(body, &v))
	return v.Items
}

// The queue holds a chat's question card and a decision the Conductor put
// to the person; the person answers the decision in the list and their
// answer reaches the Conductor as their own message; nobody else sees or
// answers it.
func TestWaitingQueue(t *testing.T) {
	f := newChatFix(t, fixOpts{script: questioningAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	builder := f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})
	w := f.dial(rootPhone, dialOpts{})
	w.pendingRequest(builder.ID)

	text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": "Deploy goals to main?", "context": "Signed off by Sol; try-out healthy.", "options": []string{"Deploy", "Wait"}, "chat": "builder"})
	require.False(t, isErr, text)

	items := f.waiting(rootPhone)
	kinds := map[string]httpapi.WaitingItem{}
	for _, it := range items {
		kinds[it.Kind] = it
	}
	require.Contains(t, kinds, "question")
	require.Equal(t, "builder", kinds["question"].ChatName)
	require.Contains(t, kinds["question"].Context, "Which environment?")
	dec, ok := kinds["decision"]
	require.True(t, ok, "%+v", items)
	require.Equal(t, "Deploy goals to main?", dec.Title)
	require.Len(t, dec.Options, 2)
	require.Equal(t, builder.ID, dec.ChatID)

	require.Empty(t, f.waiting(alicePhone), "another person's queue")
	code, _, _ = f.call(alicePhone, http.MethodPost, "/api/chat/waiting/"+dec.ID+"/answer", map[string]string{"option": "Deploy"}, "")
	require.Equal(t, http.StatusNotFound, code, "another person answered it")
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+dec.ID+"/answer", map[string]string{"option": "Ship it"}, "")
	require.Equal(t, http.StatusBadRequest, code, "not one of its options")

	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+dec.ID+"/answer", map[string]string{"option": "Deploy"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	require.True(t, f.hubWrote(cond.ID, `My decision on \"Deploy goals to main?\": Deploy`), "the answer reached the Conductor")
	runs := f.waitRunsOf(cond.ID)
	require.Equal(t, agent.OriginHuman, runs[len(runs)-1].Origin, "as the person's own turn")
	for _, it := range f.waiting(rootPhone) {
		require.NotEqual(t, "decision", it.Kind, "answered decisions leave the list")
	}

	text, _ = f.mcp(cond, "ask_alex", map[string]any{"title": "Rename the repo?"})
	items = f.waiting(rootPhone)
	var again string
	for _, it := range items {
		if it.Kind == "decision" {
			again = it.ID
		}
	}
	require.NotEmpty(t, again, text)
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+again+"/dismiss", nil, "")
	require.Equal(t, http.StatusNoContent, code)
	text, _ = f.mcp(cond, "list_decisions", map[string]any{})
	require.Equal(t, "no decisions wait on the person", text)
}

func (f *chatFix) waitRunsOf(threadID string) []agent.Run {
	f.t.Helper()
	var runs []agent.Run
	require.Eventually(f.t, func() bool {
		var err error
		runs, err = f.mem.ListRuns(context.Background(), threadID)
		return err == nil && len(runs) > 0
	}, 5e9, 1e7)
	return runs
}
