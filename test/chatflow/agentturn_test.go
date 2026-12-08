//go:build linux

package chatflow

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Turns the agent begins by itself (docs/chat/progress/agent-turns.md), end
// to end with the fake agent. The recordings are the adapter's synthetic
// ones: a person's turn starts a background task and ends; the task
// finishes; the agent runs a turn of its own, which asks for approval.

// waitAgentTurn waits for the agent's own run and its pending request, and
// for the run to show it waits (its event can arrive just after the
// request's: slower under -race).
func (e *env) waitAgentTurn(r *recorder) (agent.Run, agent.Request) {
	e.t.Helper()
	var run agent.Run
	var req agent.Request
	e.waitView(r, "the agent's own run with a pending request", func(v view) bool {
		for _, x := range v.runs {
			if x.Origin == agent.OriginSelf {
				run = x
			}
		}
		for _, rq := range v.reqs {
			if run.ID != "" && rq.RunID == run.ID && rq.Status == agent.ReqPending && run.Status == agent.RunWaiting {
				req = rq
				return true
			}
		}
		return false
	})
	return run, req
}

// noLeftOut fails when a line of the agent's was left out of the
// conversation.
func noLeftOut(t *testing.T, items []agent.Item) {
	t.Helper()
	for _, it := range items {
		if it.Type == agent.ItemNotice && it.Status == agent.ItemCompleted {
			var n agent.Notice
			require.NoError(t, json.Unmarshal(it.Payload, &n))
			require.NotEqualf(t, "warn", n.Level, "notice %q", n.Text)
		}
	}
}

// The agent's own turn is a run: shown working, started by the agent, its
// approval answered by a person, a message sent meanwhile queued behind it
// and run when it ends.
func TestAgentTurnEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("agentturns/task-turn-approval.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	first, _ := e.sendOK(th.ID, "Start the build in the background and tell me when it is done.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, first).Status)

	run, req := e.waitAgentTurn(rec)
	require.Equal(t, agent.RunWaiting, run.Status)
	require.Positive(t, run.StartedAt)
	v := rec.view()
	require.Equal(t, run.ID, v.thread.ActiveRunID)
	require.Equal(t, agent.ThreadWaiting, v.thread.Status)
	require.Positive(t, v.thread.ActiveRunStartedAt)
	start, ok := v.items[run.UserItemID]
	require.True(t, ok, "the run's start notice is not in the conversation")
	n := mustPayload[agent.Notice](t, start)
	require.Equal(t, agent.AgentTurnTask, n.Cause)
	require.Equal(t, run.ID, start.RunID)
	require.Equal(t, run.ID, req.RunID)

	// A message sent now waits behind the agent's turn.
	queued, _ := e.sendOK(th.ID, "Thanks. Anything else?")
	v = e.waitView(rec, "the message queued", func(v view) bool { return v.thread.QueuedCount == 1 })
	require.Equal(t, agent.RunQueued, v.runs[queued].Status)

	// A person answers the agent's approval through the usual path.
	ack := e.respond(robin, req.ID, agent.DecideAllow, "")
	require.Truef(t, ack.OK, "allow refused: %+v", ack)
	ended := e.waitRunEnded(rec, run.ID)
	require.Equal(t, agent.RunCompleted, ended.Status, "failure: %+v", ended.Failure)
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, queued).Status)

	v = rec.view()
	require.Zero(t, v.thread.QueuedCount)
	require.Empty(t, v.thread.ActiveRunID)
	require.Equal(t, agent.RunCompleted, v.thread.LastRunStatus)
	items := e.allItems(th.ID)
	noLeftOut(t, items)
	var cleaned bool
	for _, it := range items {
		if it.Type == agent.ItemAssistantMessage && it.RunID == run.ID &&
			strings.Contains(mustPayload[agent.AssistantMessage](t, it).Text, "Cleaned up") {
			cleaned = true
		}
	}
	require.True(t, cleaned, "the agent's own answer is not in its run")
	stored, err := e.st.GetRun(e.ctx, run.ID)
	require.NoError(t, err)
	require.Equal(t, agent.OriginSelf, stored.Origin)
	for _, r := range e.outbox(th.ID) {
		require.Equalf(t, store.OutboxSent, r.State, "outbox row %s (%s)", r.ID, r.Kind)
	}
}

// Stop works on the agent's own turn: the run ends interrupted and its
// request is closed.
func TestStopAgentTurnEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("agentturns/task-turn-stop.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	first, _ := e.sendOK(th.ID, "Start the build in the background and tell me when it is done.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, first).Status)
	run, req := e.waitAgentTurn(rec)

	ack := e.do(robin, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID})
	require.Truef(t, ack.OK, "stop refused: %+v", ack)
	require.Equal(t, run.ID, ack.RunID)
	require.Equal(t, agent.RunInterrupted, e.waitRunEnded(rec, run.ID).Status)
	v := e.waitView(rec, "the request closed", func(v view) bool { return v.reqs[req.ID].Status != agent.ReqPending })
	require.Equal(t, agent.ReqCancelled, v.reqs[req.ID].Status)
	require.Empty(t, v.thread.ActiveRunID)
	require.Equal(t, agent.RunInterrupted, v.thread.LastRunStatus)
	noLeftOut(t, e.allItems(th.ID))
}

// The hub restarts while the agent's own turn waits for approval: the new
// manager replays the log, keeps the run, duplicates nothing, and the turn
// completes.
func TestHubRestartMidAgentTurn(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("agentturns/task-turn-approval.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	first, _ := e.sendOK(th.ID, "Start the build in the background and tell me when it is done.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, first).Status)
	run, req := e.waitAgentTurn(rec)
	before := e.allItems(th.ID)

	e.restartHub(th.ID)
	rec = e.subscribe(th.ID)
	v := e.waitView(rec, "the snapshot", func(v view) bool { return v.thread.ID != "" })
	require.Equal(t, run.ID, v.thread.ActiveRunID, "the agent's run survives the restart")
	require.Equal(t, agent.ReqPending, v.reqs[req.ID].Status)

	ack := e.respond(robin, req.ID, agent.DecideAllow, "")
	require.Truef(t, ack.OK, "allow after the restart refused: %+v", ack)
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run.ID).Status)

	after := e.allItems(th.ID)
	ids := map[string]int{}
	for _, it := range after {
		ids[it.ID]++
	}
	for _, it := range before {
		require.Equalf(t, 1, ids[it.ID], "item %s", it.ID)
	}
	starts := 0
	for _, it := range after {
		if it.Type == agent.ItemNotice && strings.Contains(string(it.Payload), `"cause"`) {
			starts++
		}
	}
	require.Equal(t, 1, starts, "the agent's turn was opened again by the replay")
	noLeftOut(t, after)
	runs, err := e.st.ListRuns(e.ctx, th.ID)
	require.NoError(t, err)
	self := 0
	for _, r := range runs {
		if r.Origin == agent.OriginSelf {
			self++
		}
	}
	require.Equal(t, 1, self)
}
