package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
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

// Sol, conductor-plus-dce3213: an answer reserved after a dismissal fails
// and sends nothing; a decision answered in the list is composed, so the
// Conductor cannot certify it as the person's words.
func TestWaitingAnswerRacesAndIsNotQuotable(t *testing.T) {
	f := newChatFix(t, fixOpts{script: holdAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond, _ := f.mem.GetThread(context.Background(), condID)
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "name": "builder", "cwd": "/work/builder"})

	text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": "Ship it?", "options": []string{"Yes", "No"}})
	require.False(t, isErr, text)
	var id string
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" {
			id = it.ID
		}
	}
	require.NotEmpty(t, id)
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/dismiss", nil, "")
	require.Equal(t, http.StatusNoContent, code)
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "Yes"}, "")
	require.NotEqual(t, http.StatusNoContent, code, "answered after it was dismissed")
	code, _, _ = f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/dismiss", nil, "")
	require.NotEqual(t, http.StatusNoContent, code, "dismissed twice")

	text, _ = f.mcp(cond, "ask_alex", map[string]any{"title": "HOLD deploy?", "options": []string{"HOLD yes"}})
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" {
			id = it.ID
		}
	}
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "HOLD yes"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s %s", body, text)
	require.Eventually(t, func() bool {
		c, _ := f.mem.GetThread(context.Background(), condID)
		return c.ActiveRunID != ""
	}, 5e9, 1e7)
	cond, _ = f.mem.GetThread(context.Background(), condID)
	text, isErr = f.mcp(cond, "relay_approval", map[string]any{"to": "builder", "text": "go"})
	require.True(t, isErr, "certified a message Papaya composed: %s", text)
	require.Contains(t, text, "put together by Papaya")
}

// An answer reserved but never sent (a crash right after the reservation)
// is sent by the watcher, once, as reserved; and answering races a
// dismissal: exactly one wins, and an answer is sent only when it won.
func TestWaitingPendingRecoveryAndRace(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond, _ := f.mem.GetThread(context.Background(), condID)
	ask := func(title string) (string, int64) {
		text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": title, "options": []string{"Yes", "No"}})
		require.False(t, isErr, text)
		for _, it := range f.waiting(rootPhone) {
			if it.Kind == "decision" && it.Title == title {
				var n int64
				_, _ = fmt.Sscanf(it.ID, "decision:%d", &n)
				return it.ID, n
			}
		}
		t.Fatalf("decision %q not listed", title)
		return "", 0
	}

	// A crash between the reservation and the send.
	_, n := ask("Crash test?")
	policy, err := f.mem.PolicyVersion(context.Background())
	require.NoError(t, err)
	caller := agent.Caller{Login: root, Admin: true, Node: rootPhone.node, NodeRole: agent.NodePerson, SessionExpiresAt: 1 << 62, Policy: policy, Composed: true}
	cj, _ := json.Marshal(caller)
	ok, err := f.mem.ReserveDecision(context.Background(), root, n, "Yes", "", 0, condID, string(cj), "a1", f.clock.Now().UnixMilli())
	require.NoError(t, err)
	require.True(t, ok)
	for _, it := range f.waiting(rootPhone) {
		require.NotEqual(t, "Crash test?", it.Title, "a pending answer is not waiting on the person")
	}
	f.clock.advance(time.Minute)
	httpapi.WatchPass(f.chat)
	httpapi.WatchPass(f.chat)
	require.True(t, f.hubWrote(condID, `My decision on \"Crash test?\": Yes`))
	require.Equal(t, 1, countLines(f, condID, `My decision on \"Crash test?\"`), "sent once")
	text, _ := f.mcp(cond, "list_decisions", map[string]any{})
	require.Equal(t, "no decisions wait on the person", text)

	// Answer and dismiss at the same time, several times over.
	for i := 0; i < 6; i++ {
		id, _ := ask(fmt.Sprintf("Race %d?", i))
		var wg sync.WaitGroup
		var answered, dismissed int
		var mu sync.Mutex
		wg.Add(2)
		go func() {
			defer wg.Done()
			c, _, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "Yes"}, "")
			mu.Lock()
			defer mu.Unlock()
			if c == http.StatusNoContent || c == http.StatusAccepted {
				answered++
			}
		}()
		go func() {
			defer wg.Done()
			c, _, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/dismiss", nil, "")
			mu.Lock()
			defer mu.Unlock()
			if c == http.StatusNoContent {
				dismissed++
			}
		}()
		wg.Wait()
		require.Equal(t, 1, answered+dismissed, "exactly one wins (round %d)", i)
		sent := f.hubWroteWithin(condID, fmt.Sprintf(`My decision on \"Race %d?\"`, i), 300*time.Millisecond)
		require.Equal(t, answered == 1, sent, "an answer is sent exactly when it won (round %d)", i)
	}
}

// A team member's decision linked to a chat on a machine they lose: gone
// from their list and not answerable; and a revocation that lands while the
// list is being handed over withholds it.
func TestWaitingLinkedDecisionAfterRevocation(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, body, _ := f.call(alicePhone, "POST", "/api/threads", map[string]any{
		"agent": agent.KindClaude, "cwd": "/work/project", "machine": "box", "conductor": true}, "")
	require.Equalf(t, http.StatusCreated, code, "%s", body)
	var m map[string]any
	require.NoError(t, json.Unmarshal(body, &m))
	cond, _ := f.mem.GetThread(context.Background(), m["id"].(string))
	f.createThread(alicePhone, "", map[string]string{"machine": "spare", "name": "spare-work", "cwd": "/work/spare"})
	text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": "Ship spare?", "options": []string{"Yes"}, "chat": "spare-work"})
	require.False(t, isErr, text)
	var id string
	for _, it := range f.waiting(alicePhone) {
		if it.Kind == "decision" {
			id = it.ID
		}
	}
	require.NotEmpty(t, id)

	revoke := func() {
		c, b, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
			{Login: alice, Machines: []string{"box"}}, {Login: bob, Machines: []string{"bobbox"}}}}, "")
		require.Equalf(t, http.StatusOK, c, "%s", b)
	}

	// Mid-flight: the list is built, then the machine is taken away before
	// it is handed over.
	once := false
	httpapi.SetServeHandoff(f.chat, func(n int) {
		if !once {
			once = true
			revoke()
		}
	}, nil)
	code, body, _ = f.call(alicePhone, http.MethodGet, "/api/chat/waiting", nil, "")
	httpapi.SetServeHandoff(f.chat, nil, nil)
	require.NotEqual(t, http.StatusOK, code, "handed over after the revocation: %s", body)
	require.NotContains(t, string(body), "Ship spare?")

	// After: not listed, not answerable, not in the Conductor's list.
	for _, it := range f.waiting(alicePhone) {
		require.NotEqual(t, "Ship spare?", it.Title)
	}
	code, _, _ = f.call(alicePhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "Yes"}, "")
	require.Equal(t, http.StatusNotFound, code)
	text, _ = f.mcp(cond, "list_decisions", map[string]any{})
	require.Equal(t, "no decisions wait on the person", text)
}

// Sol, conductor-plus-745aa3b: an earlier attempt refused (its receipt
// recorded) does not answer a new attempt; an earlier attempt's late
// outcome does not settle or release a newer reservation.
func TestWaitingAttemptsAreTheirOwn(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent(), anyDevice: true, extra: func(o *httpapi.ChatOptions) { o.WatchEvery = -1 }})
	code, m := f.createConductor("")
	require.Equalf(t, 201, code, "%v", m)
	condID := m["id"].(string)
	cond, _ := f.mem.GetThread(context.Background(), condID)
	text, isErr := f.mcp(cond, "ask_alex", map[string]any{"title": "Retry me?", "options": []string{"Yes"}})
	require.False(t, isErr, text)
	var id string
	var n int64
	for _, it := range f.waiting(rootPhone) {
		if it.Kind == "decision" {
			id = it.ID
			_, _ = fmt.Sscanf(it.ID, "decision:%d", &n)
		}
	}
	// The Conductor runs with full access; attempt a1 is made as a caller
	// that may not use it: the manager refuses it for good (its receipt in
	// the Conductor is that refusal), and the watcher releases it.
	w := f.dial(rootPhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": condID, "permMode": agent.ModeFull})
	require.Truef(t, ack.OK, "%s", ack.raw)
	policy, _ := f.mem.PolicyVersion(context.Background())
	stale := agent.Caller{Login: root, Admin: true, Node: "nWorker", NodeRole: agent.NodeWorker, Policy: policy, Composed: true}
	cj, _ := json.Marshal(stale)
	ok, err := f.mem.ReserveDecision(context.Background(), root, n, "Yes", "", 0, condID, string(cj), "a1", f.clock.Now().UnixMilli())
	require.NoError(t, err)
	require.True(t, ok)
	f.clock.advance(time.Minute)
	httpapi.WatchPass(f.chat)
	d, err := f.mem.GetDecision(context.Background(), n)
	require.NoError(t, err)
	require.Zero(t, d.PendingAt, "the refused attempt was released")
	require.False(t, f.hubWroteWithin(condID, `My decision on \"Retry me?\"`, 200*time.Millisecond))

	// A new answer from the page: its own attempt, not answered by a1's
	// recorded refusal.
	code, body, _ := f.call(rootPhone, http.MethodPost, "/api/chat/waiting/"+id+"/answer", map[string]string{"option": "Yes"}, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	require.True(t, f.hubWrote(condID, `My decision on \"Retry me?\": Yes`))

	// A late outcome of an older attempt changes nothing of a newer one.
	text, _ = f.mcp(cond, "ask_alex", map[string]any{"title": "Late?", "options": []string{"Yes"}})
	var n2 int64
	for _, it := range f.waiting(rootPhone) {
		if it.Title == "Late?" {
			_, _ = fmt.Sscanf(it.ID, "decision:%d", &n2)
		}
	}
	require.NotZero(t, n2, text)
	ok, _ = f.mem.ReserveDecision(context.Background(), root, n2, "Yes", "", 0, condID, string(cj), "new", f.clock.Now().UnixMilli())
	require.True(t, ok)
	require.NoError(t, f.mem.ReleaseDecision(context.Background(), root, n2, "old"))
	require.NoError(t, f.mem.SettleDecision(context.Background(), root, n2, "old", 1))
	d, _ = f.mem.GetDecision(context.Background(), n2)
	require.NotZero(t, d.PendingAt, "still the newer attempt's")
	require.Zero(t, d.ClosedAt)
	require.Equal(t, "new", d.PendingAttempt)
}
