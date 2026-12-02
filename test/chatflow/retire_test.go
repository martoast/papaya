//go:build linux

package chatflow

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// 4. No approval is dispatched after retirement. The agent asks for one tool
// under request id reused-1; the person allows it while the line before the
// answer (a steer) is still on its way, so the answer waits in the outbox,
// not reserved; then the agent asks for another tool under the same open id.
// The adapter reports that as fatal and the manager retires the process: the
// answer must never be written, and its row ends undeliverable.
func TestNoApprovalDispatchedAfterRetirement(t *testing.T) {
	e := newEnv(t, withGate())
	e.adapter.setExtra("--fixture", localFixture("reused-request-id.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, _ := e.sendOK(th.ID, "Touch a.txt and b.txt.")
	req := e.waitPendingRequest(rec, runID)
	firstProc := procs(e.runnerLog(th.ID))[0]

	// The steer is held on its way to the runner: the manager's sender is
	// busy with it, so the answer that follows cannot be reserved.
	steer := e.gate.arm(t, func(line []byte) bool { return bytes.Contains(line, []byte(`"priority":"next"`)) })
	ack := e.send(th.ID, "Also touch c.txt.", agent.SendSteer)
	require.Truef(t, ack.OK, "steer refused: %+v", ack)
	select {
	case <-steer.entered:
	case <-time.After(waitTimeout):
		t.Fatal("the steer never reached the runner client")
	}
	ack = e.respond(robin, req.ID, agent.DecideAllow, "")
	require.Truef(t, ack.OK, "the answer must be accepted while the process is still trusted: %+v", ack)
	respID := "resp:" + req.ID
	row, ok := e.outboxRow(th.ID, respID)
	require.True(t, ok)
	require.Equal(t, store.OutboxPending, row.State, "the answer is queued behind the steer")
	require.Equal(t, firstProc, row.Proc)

	// The next process (the steer becomes its run) answers anything.
	e.adapter.setExtra("--synthetic")

	// The steer reaches the agent, which then reuses the open request id.
	steer.letThrough()
	e.eventually("the answer to be settled", func() (bool, string) {
		r, _ := e.outboxRow(th.ID, respID)
		return r.State != store.OutboxPending, r.State
	})
	row, _ = e.outboxRow(th.ID, respID)
	require.Equalf(t, store.OutboxUndeliverable, row.State, "the unreserved answer of a retired process (reason %q)", row.Reason)
	require.Contains(t, row.Reason, "retired")
	steer.letAnswer()
	select {
	case <-steer.written:
		require.NoError(t, steer.err, "the steer itself was written before the retirement")
	case <-time.After(waitTimeout):
		t.Fatal("the held steer never completed")
	}

	// The retired process is stopped, and the runner log never shows the
	// answer: not logged, not written.
	e.eventually("the retired process to exit", func() (bool, string) {
		_, ok := exitOf(e.runnerLog(th.ID), firstProc)
		return ok, "no exit record"
	})
	lines := e.runnerLog(th.ID)
	ex, _ := exitOf(lines, firstProc)
	require.Equal(t, "killed", ex.Reason, "the manager stops a retired process by force")
	require.Empty(t, hubLines(lines, respID), "the answer was logged for the agent after the retirement")
	for _, l := range lines {
		require.NotContainsf(t, string(l.Line), respID, "line %d mentions the answer", l.Seq)
		require.Falsef(t, l.Src == runner.SrcHub && bytes.Contains(l.Line, []byte(`"behavior":"allow"`)),
			"line %d: an allow reached the runner", l.Seq)
	}
	stored, err := e.st.GetRequest(e.ctx, req.ID)
	require.NoError(t, err)
	require.NotEqual(t, agent.ReqResolved, stored.Status, "a request of a retired process must not be resolved")
	// The thread carries the notice. (Not thread.LastError: the held steer
	// becomes a run in the next process, and a run that starts clears the
	// thread's last error, so reading it here raced with that start.)
	notice, err := e.st.GetItem(e.ctx, th.ID+"/notice:fatal:"+firstProc)
	require.NoError(t, err, "no notice of the retirement")
	require.Contains(t, string(notice.Payload), "approval protocol")

	// Work continues in a new process.
	e.waitView(rec, "no run active", func(v view) bool { return v.thread.ActiveRunID == "" && len(v.runs) > 0 })
	next, msgID := e.sendOK(th.ID, "Carry on.")
	run := e.waitRunEnded(rec, next)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
	lines = e.runnerLog(th.ID)
	logged := hubLines(lines, msgID)
	require.Len(t, logged, 1)
	require.NotEqual(t, firstProc, logged[0].Proc, "the new message went to the retired process")
}
