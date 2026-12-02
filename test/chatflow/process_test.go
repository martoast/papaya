//go:build linux

package chatflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// 5. A stop that names a process which has been replaced must not stop the
// replacement, and its outcome must say it was stale.
//
// The manager has no entry point for a stop of a given process (it stops
// only the processes it retires, internally), so the stale stop is issued
// the way a second hub would: through the same runner client, attached as
// the newest writer.
func TestStaleStopLeavesReplacementRunning(t *testing.T) {
	e := newEnv(t)
	// The first process ends by itself right after its turn: the fake exits
	// once it has written all 32 recorded output lines.
	e.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"), "--crash-after", "32")
	th := e.createThread()
	rec := e.subscribe(th.ID)

	run1, _ := e.sendOK(th.ID, "Run ls and tell me how many entries it printed.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run1).Status)
	var oldProc string
	e.eventually("the first process to exit", func() (bool, string) {
		lines := e.runnerLog(th.ID)
		ps := procs(lines)
		if len(ps) == 0 {
			return false, "no process"
		}
		oldProc = ps[0]
		_, ok := exitOf(lines, oldProc)
		return ok, "no exit record"
	})
	e.waitView(rec, "the thread idle", func(v view) bool { return v.thread.ActiveRunID == "" })

	// The next message starts the replacement, resuming the session.
	e.adapter.setExtra("--synthetic")
	run2, _ := e.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run2).Status)
	specs := e.adapter.specs()
	require.Contains(t, specs[len(specs)-1].Argv, "--resume", "the replacement must resume the session")
	ps := procs(e.runnerLog(th.ID))
	require.Len(t, ps, 2)
	newProc := ps[1]
	require.NotEqual(t, oldProc, newProc)
	m, err := e.meta(th.ID)
	require.NoError(t, err)
	require.Equal(t, newProc, m.Proc)
	require.True(t, processAlive(m.AgentPID))

	// The stale stop.
	cur, err := e.st.GetThread(e.ctx, th.ID)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(e.ctx, waitTimeout)
	defer cancel()
	conn, err := e.client.Attach(ctx, e.target, th.ID, cur.RunnerSeq, cur.AttachGen+1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	require.Equal(t, newProc, conn.Hello().Proc)
	_, _, err = nextFrame(ctx, conn, func(f runner.RunnerFrame) bool { return f.Kind == "synced" })
	require.NoError(t, err)
	stopErr := conn.Stop(ctx, oldProc, false)
	// What the runner says about it arrives on the stream.
	octx, ocancel := context.WithTimeout(ctx, 5*time.Second)
	outcome, seen, ferr := nextFrame(octx, conn, func(f runner.RunnerFrame) bool { return f.Kind == "err" || f.Kind == "state" })
	ocancel()

	// The replacement is untouched...
	infos, err := e.client.List(ctx, e.target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, runner.StateRunning, infos[0].State, "the stale stop stopped the replacement")
	assert.Equal(t, m.AgentPID, infos[0].AgentPID)
	assert.True(t, processAlive(m.AgentPID), "the replacement process is gone")
	_, stopped := exitOf(e.runnerLog(th.ID), newProc)
	assert.False(t, stopped, "the replacement has an exit record")

	// ...and the stop is reported stale, not done. runner.Conn.Stop's
	// contract (internal/runner/protocol.go) is ErrStaleProcess for a stop
	// meant for another process.
	if !errors.Is(stopErr, runner.ErrStaleProcess) {
		t.Errorf("Conn.Stop(%q) for a replaced process returned %v, want runner.ErrStaleProcess; "+
			"the runner's answer came on the stream instead, as an untagged frame {k:%q msg:%q} (read error %v, "+
			"%d frames read), which the thread manager treats as a broken connection (actor.handleFrame)",
			oldProc, stopErr, outcome.Kind, outcome.Msg, ferr, len(seen))
	}
	require.NoError(t, conn.Close())

	// The replacement completes a further turn through the manager.
	run3, msg3 := e.sendOK(th.ID, "Say goodbye.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run3).Status)
	lines := e.runnerLog(th.ID)
	require.Len(t, procs(lines), 2, "no further process was started")
	logged := hubLines(lines, msg3)
	require.Len(t, logged, 1)
	require.Equal(t, newProc, logged[0].Proc)
}

// 6. The hub restarts in the middle of a turn: a new manager on the same
// database re-attaches, replays from its stored cursor, duplicates nothing,
// and the turn completes.
func TestHubRestartMidTurn(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, msgID := e.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := e.waitPendingRequest(rec, runID)
	execsBefore := len(e.srv.Execs())

	// The agent is waiting for the answer; the hub goes away and comes back.
	before := e.restartHub(th.ID)
	require.Positive(t, before.RunnerSeq)
	rec = e.subscribe(th.ID)
	v := e.waitView(rec, "the snapshot", func(v view) bool { return v.thread.ID != "" })
	require.Equal(t, agent.ReqPending, v.reqs[req.ID].Status, "the request survives the restart")

	ack := e.respond(robin, req.ID, agent.DecideAllow, "")
	require.Truef(t, ack.OK, "allow after the restart refused: %+v", ack)
	run := e.waitRunEnded(rec, runID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	// It attached after its stored cursor (or the start of the running
	// process, to rebuild the adapter's memory), not from the beginning.
	var afters []int64
	for _, c := range e.srv.Execs()[execsBefore:] {
		if i := strings.Index(c, " attach "); i >= 0 {
			f := strings.Fields(c[i:])
			for j := 0; j+1 < len(f); j++ {
				if f[j] == "--after" {
					n, _ := strconv.ParseInt(f[j+1], 10, 64)
					afters = append(afters, n)
				}
			}
		}
	}
	require.NotEmpty(t, afters, "the new manager never attached")
	require.Positive(t, afters[0], "the new manager replayed the whole log")
	require.LessOrEqual(t, afters[0], before.RunnerSeq)

	// Nothing duplicated: the agent's items are exactly the recording's, one
	// user message, every line for the agent logged once, one process.
	items := e.allItems(th.ID)
	require.Equal(t, shape(golden(t, "02-approve.golden.json")), shape(agentItems(items)))
	users := 0
	for _, it := range items {
		if it.Type == agent.ItemUserMessage {
			users++
		}
	}
	require.Equal(t, 1, users)
	lines := e.runnerLog(th.ID)
	require.Len(t, procs(lines), 1, "the agent was restarted")
	for _, r := range e.outbox(th.ID) {
		require.Equalf(t, store.OutboxSent, r.State, "outbox row %s (%s)", r.ID, r.Kind)
		require.Lenf(t, hubLines(lines, r.ID), 1, "outbox row %s (%s) logged more than once", r.ID, r.Kind)
	}
	require.Len(t, hubLines(lines, msgID), 1)
	// Announcing the request again as a fresh, unanswered one would mean
	// the request line was applied twice. (The answer itself is announced
	// with the request still pending and answeredBy set, until the agent's
	// side of the log shows it delivered.)
	ids := map[string]int{}
	for _, ev := range rec.view().events {
		var rq agent.Request
		if ev.Event.Kind == agent.EventRequest && json.Unmarshal(ev.Event.Payload, &rq) == nil &&
			rq.ID == req.ID && rq.Status == agent.ReqPending && rq.AnsweredBy == "" {
			ids[req.ID]++
		}
	}
	require.Zero(t, ids[req.ID], "the request was announced as new again after the restart")
}

// 7. The agent crashes mid-turn: the run ends failed with the reason, and the
// next message starts a new process that resumes the session and completes.
func TestAgentCrashMidTurn(t *testing.T) {
	e := newEnv(t)
	// Eight output lines in: the initialize answer, two receipts, init,
	// status, a rate-limit note, and the start of the first message.
	e.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"), "--crash-after", "8", "--crash-code", "3")
	th := e.createThread()
	rec := e.subscribe(th.ID)

	run1, _ := e.sendOK(th.ID, "Run ls and tell me how many entries it printed.")
	run := e.waitRunEnded(rec, run1)
	require.Equal(t, agent.RunFailed, run.Status)
	require.NotNil(t, run.Failure)
	require.Equal(t, agent.FailAgentExit, run.Failure.Class)
	require.Contains(t, run.Failure.Message, "code 3")
	first := procs(e.runnerLog(th.ID))
	require.Len(t, first, 1)

	e.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"))
	run2, msg2 := e.sendOK(th.ID, "Run ls and tell me how many entries it printed.")
	run = e.waitRunEnded(rec, run2)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	specs := e.adapter.specs()
	firstArgv, lastArgv := specs[0].Argv, specs[len(specs)-1].Argv
	require.Contains(t, firstArgv, "--session-id")
	i := slices.Index(lastArgv, "--resume")
	require.GreaterOrEqual(t, i, 0, "the new process must resume the session: %q", lastArgv)
	require.Equal(t, th.NativeSessionID, lastArgv[i+1])

	lines := e.runnerLog(th.ID)
	ps := procs(lines)
	require.Len(t, ps, 2)
	require.NotEqual(t, ps[0], ps[1])
	ex, ok := exitOf(lines, ps[0])
	require.True(t, ok)
	require.Equal(t, 3, ex.Code)
	logged := hubLines(lines, msg2)
	require.Len(t, logged, 1)
	require.Equal(t, ps[1], logged[0].Proc)
}

// 8. A graceful stop of an agent that ignores it does not end it within the
// grace period; the thread manager's forced stop (run.interrupt with force)
// does: the run ends interrupted, nothing is left running, and the next
// message starts a new process that completes.
//
// The graceful stop goes through the runner client (papaya-runner stop
// without --force: SIGINT, then SIGTERM after the runner's interrupt wait),
// because the manager's own graceful stop is an agent-level interrupt request,
// not a signal. The forced stop goes through the manager, as a browser's does.
func TestGracefulStopIgnoredThenForce(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("02-approve.ndjson"), "--hang-stop")
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, _ := e.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	e.waitPendingRequest(rec, runID) // mid-turn: the agent waits for an answer
	m, err := e.meta(th.ID)
	require.NoError(t, err)
	require.True(t, processAlive(m.AgentPID))
	require.True(t, processAlive(m.RunnerPID))
	stopped := m.Proc

	// Graceful: the agent ignores SIGINT (and SIGTERM, which the runner sends
	// only after its interrupt wait), so it is still running when the caller
	// gives up.
	gctx, gcancel := context.WithTimeout(e.ctx, 2*time.Second)
	err = e.client.Stop(gctx, e.target, th.ID, false)
	gcancel()
	require.Error(t, err, "a graceful stop of an agent that ignores it reported success")
	require.True(t, processAlive(m.AgentPID), "the agent ended on a graceful stop it ignores")

	// Forced, through the manager: it names the running process.
	ack := e.do(robin, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID, Force: true})
	require.Truef(t, ack.OK, "run.interrupt with force refused: %+v", ack)
	require.Equal(t, runID, ack.RunID)

	run := e.waitRunEnded(rec, runID)
	require.Equal(t, agent.RunInterrupted, run.Status, "run failure: %+v", run.Failure)
	e.eventually("the agent, its group and the runner to be gone", func() (bool, string) {
		left := groupMembers(m.AgentPID)
		switch {
		case processAlive(m.AgentPID):
			return false, "agent alive"
		case len(left) > 0:
			return false, fmt.Sprintf("group members %v", left)
		case processAlive(m.RunnerPID):
			return false, "runner alive"
		}
		return true, ""
	})
	lines := e.runnerLog(th.ID)
	ex, ok := exitOf(lines, stopped)
	require.True(t, ok, "no exit record for the stopped process")
	// Ended by a signal. The reason says "exit", not "killed": the runner
	// keeps the label of the first stop asked for (the graceful one above,
	// cmd/papaya-runner/daemon.go markStoppingLocked).
	require.Equal(t, -1, ex.Code)
	v := e.waitView(rec, "the thread to settle", func(v view) bool {
		return v.thread.ActiveRunID == "" && v.thread.Status != agent.ThreadStopping
	})
	it, ok := v.items[forcedItem(th.ID, stopped)]
	require.True(t, ok, "the forced stop's item is missing")
	require.Equal(t, agent.ItemCompleted, it.Status)
	in := mustPayload[agent.Interrupt](t, it)
	require.True(t, in.Forced && in.Done)
	require.Equal(t, robin.Login, in.By)

	// The next message starts a new process, resuming the session, and
	// completes.
	e.adapter.setExtra("--synthetic")
	run2, msg2 := e.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run2).Status)
	lines = e.runnerLog(th.ID)
	ps := procs(lines)
	require.Len(t, ps, 2)
	require.Equal(t, stopped, ps[0])
	logged := hubLines(lines, msg2)
	require.Len(t, logged, 1)
	require.Equal(t, ps[1], logged[0].Proc)
	specs := e.adapter.specs()
	require.Contains(t, specs[len(specs)-1].Argv, "--resume", "the new process must resume the session")
}

// forcedItem is the item id of a forced stop of proc (threads.forcedItemID).
func forcedItem(threadID, proc string) string {
	return threadID + "/interrupt:force." + proc
}
