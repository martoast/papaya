//go:build linux

package chatflow

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// An idle agent is closed: once the thread has been idle for the idle time,
// the hub hints the real runner, which closes the process (its exit record
// says "idle", and the runner itself reports no agent). Nothing is said in
// the thread. The next message starts a new process that resumes the
// session, its turn completes, and the history of the first turn is intact.
func TestIdleCloseEndToEnd(t *testing.T) {
	e := newEnv(t, withIdleClose(300*time.Millisecond))
	e.adapter.setExtra("--synthetic")
	th := e.createThread()
	rec := e.subscribe(th.ID)

	run1, msg1 := e.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run1).Status)
	before := agentItems(e.allItems(th.ID))
	require.NotEmpty(t, before)
	m, err := e.meta(th.ID)
	require.NoError(t, err)
	require.Positive(t, m.AgentPID)

	var first string
	e.eventually("the idle agent closed by the runner", func() (bool, string) {
		lines := e.runnerLog(th.ID)
		ps := procs(lines)
		if len(ps) != 1 {
			return false, fmt.Sprintf("%d processes", len(ps))
		}
		first = ps[0]
		ev, ok := exitOf(lines, first)
		if !ok {
			return false, "no exit record"
		}
		return ev.Reason == "idle", "exit reason " + ev.Reason
	})
	// The runner's own state: no agent process left.
	infos, err := e.client.List(e.ctx, e.target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, runner.StateStopped, infos[0].State, "the runner still reports an agent")
	e.eventually("the agent process gone", func() (bool, string) {
		return !processAlive(m.AgentPID), fmt.Sprintf("pid %d alive", m.AgentPID)
	})
	e.eventually("the hub to apply the exit", func() (bool, string) {
		cur, err := e.st.GetThread(e.ctx, th.ID)
		if err != nil {
			return false, err.Error()
		}
		return cur.RunnerProc == "", "stored process " + cur.RunnerProc
	})
	cur, err := e.st.GetThread(e.ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, agent.ThreadIdle, cur.Status)
	require.Empty(t, cur.LastError)
	require.Equal(t, agent.RunCompleted, cur.LastRunStatus)
	// The runner ended the connection with its process: that is no outage.
	// Wait past the hub's first retry, then look again.
	time.Sleep(500 * time.Millisecond)
	cur, err = e.st.GetThread(e.ctx, th.ID)
	require.NoError(t, err)
	require.False(t, cur.Offline, "an idle-closed thread is reported offline")

	// The next message resumes the session in a new process.
	run2, msg2 := e.sendOK(th.ID, "Say goodbye.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run2).Status)
	lines := e.runnerLog(th.ID)
	ps := procs(lines)
	require.Len(t, ps, 2)
	require.NotEqual(t, first, ps[1])
	specs := e.adapter.specs()
	require.Contains(t, specs[len(specs)-1].Argv, "--resume", "the new process must resume the session")
	require.Len(t, hubLines(lines, msg1), 1)
	require.Len(t, hubLines(lines, msg2), 1, "the second message is delivered once")
	require.Equal(t, ps[1], hubLines(lines, msg2)[0].Proc)

	// The history: the first turn's items as they were, the second's after
	// them, and no notice about the close.
	all := e.allItems(th.ID)
	after := agentItems(all)
	require.Greater(t, len(after), len(before))
	for i, it := range before {
		assert.Equal(t, it.ID, after[i].ID)
		assert.JSONEq(t, string(it.Payload), string(after[i].Payload))
	}
	assert.False(t, slices.ContainsFunc(all, func(it agent.Item) bool { return it.Type == agent.ItemNotice }),
		"the thread says something about the close")
}

// The idle close through the real hub (found walking a release candidate:
// every idle-closed chat read "Offline"). After the runner has closed the
// agent and ended its connection, the thread as GET /api/threads serves it
// is idle and not offline; the next message resumes and completes.
func TestHubIdleCloseIsNotOffline(t *testing.T) {
	h := newHubEnv(t, withHubIdleClose(300*time.Millisecond))
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, s.waitRunEnded(th.ID, a.RunID).Status)

	h.eventually("the idle agent closed by the runner", func() (bool, string) {
		lines := h.runnerLog(th.ID)
		ps := procs(lines)
		if len(ps) != 1 {
			return false, fmt.Sprintf("%d processes", len(ps))
		}
		ev, ok := exitOf(lines, ps[0])
		if !ok {
			return false, "no exit record"
		}
		return ev.Reason == "idle", "exit reason " + ev.Reason
	})
	served := func() map[string]any {
		code, body, _ := h.call(phone, "GET", "/api/threads", nil, cookie)
		require.Equalf(t, http.StatusOK, code, "GET /api/threads: %s", body)
		var list struct {
			Threads []map[string]any `json:"threads"`
		}
		require.NoError(t, json.Unmarshal(body, &list))
		for _, got := range list.Threads {
			if got["id"] == th.ID {
				return got
			}
		}
		t.Fatalf("thread %s not listed: %s", th.ID, body)
		return nil
	}
	h.eventually("the hub to apply the exit", func() (bool, string) {
		cur, err := h.chat.Store.GetThread(h.ctx, th.ID)
		if err != nil {
			return false, err.Error()
		}
		return cur.RunnerProc == "", "stored process " + cur.RunnerProc
	})
	// Past the hub's retry wait (50 ms here), so an outage would show.
	time.Sleep(500 * time.Millisecond)
	got := served()
	require.Equal(t, string(agent.ThreadIdle), got["status"], "served: %v", got)
	if off, ok := got["offline"]; ok {
		require.Equal(t, false, off, "an idle-closed thread is served offline: %v", got)
	}
	require.Nil(t, got["lastError"], "served: %v", got)
	require.Nil(t, got["attention"], "served: %v", got)

	b := s.sendOK(th.ID, "Say goodbye.")
	require.Equal(t, agent.RunCompleted, s.waitRunEnded(th.ID, b.RunID).Status)
	require.Len(t, procs(h.runnerLog(th.ID)), 2, "the message resumed in a new process")
	got = served()
	if off, ok := got["offline"]; ok {
		require.Equal(t, false, off, "served after the resumed turn: %v", got)
	}
}
