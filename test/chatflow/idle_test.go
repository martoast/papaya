//go:build linux

package chatflow

import (
	"fmt"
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
