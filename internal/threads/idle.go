package threads

// Closing an idle agent process (docs/chat/10-performance-memory.md 10.2;
// docs/chat/12-review-resolutions.md R6).
//
// An agent process with nothing to do still holds its memory: a claude
// process and its tool servers, a few hundred MB. Once a thread has been idle
// for Config.IdleCloseAfter its process is closed, and the next message starts
// process N+1, which resumes the session by its native id (the adapter
// resumes once the thread's NativeOpened is set).
//
// Who decides. The hub decides WHEN: it measures the idle time from the last
// activity on the thread (a runner line it had not applied, a command, any
// change that moves the thread; noteActivity), and after a restart from the
// last activity recorded in the store (the thread's UpdatedAt), not from the
// restart. The runner decides WHETHER: the hub only sends the idle hint
// {v: true, proc, seq} (runner.Conn.SetIdleOK), naming the process it means
// and the last log sequence it had applied. The runner honours it only while
// that process runs, its log still ends at seq and nothing is being read or
// written, and then closes the process after its own short wait
// (Spec.IdleCloseSec, which the manager sets to idleGraceSec: the hub has
// waited already), unless something arrives first: a write it accepts or a
// line from the agent clears the hint before it is processed. A refused hint
// is not answered. The hub learns of it from what made it stale, a line it
// had not applied yet, which is activity: the wait starts again and a new
// hint follows it. The idle hint is enough to close, so nothing here ever
// stops a process itself, gracefully or not.
//
// A thread is idle (idleReady) when all of these hold:
//   - the runner log shows an agent process, on a connection that has
//     replayed the log to its end, and the session has caught up with it;
//   - the process has no background task running (a subagent, a workflow, a
//     background command or watcher): its end is a line, which is activity,
//     so the idle time starts again from it;
//   - no run is active or queued, and no request is pending;
//   - nothing is with the sender (inflight: about to be reserved, or
//     reserved and not answered), no hub line is logged without its written
//     record, delivery is not on hold, and (read from the store before the
//     hint) no outbox row is pending;
//   - no start is asked for or under way, no permission change waits for
//     its confirmation, no forced stop or retirement is in progress, and the
//     actor is not broken.
//
// A message racing the close. The linearisation point is the runner's: its
// check of a write and its idle close take the same lock (12 R6, completed).
// A write accepted first clears the hint, so the process is not closed and
// the message is delivered to it, alive. A close first refuses the write with
// runner.ErrClosing before anything is logged, so the line never reaches the
// dying process: the row was reserved and its refusal is definite (it is
// never recorded unknown; the reservation protocol at the top of actor.go),
// delivery holds until the log's exit record (holdLifecycle), and the turn,
// addressed to no process in particular, then starts process N+1 and is
// delivered to it exactly once. The run of a turn that never reached the
// ended process is not failed by that exit (batch.processEnded).
//
// A settled thread (thread.settle) is closed the same way, at once rather
// than after the idle time, whether or not idle close is on.
//
// What the person sees: nothing. The exit of an idle process has nothing open
// to settle, so it carries no notice, error or run outcome; the thread keeps
// its status, and no event is committed for it, so no sidebar row moves and
// no unread marker appears.

import (
	"fmt"
	"time"

	"github.com/martoast/papaya/internal/agent"
)

const (
	// defaultIdleCloseAfter is Config.IdleCloseAfter when none is given.
	defaultIdleCloseAfter = 2 * time.Minute
	// idleGraceSec is the runner's own wait between honouring an idle hint
	// and closing the process (runner.Spec.IdleCloseSec, in seconds; the
	// runner's smallest). The hub has measured the idle time already; this
	// only lets a line the agent is producing right then win.
	idleGraceSec = 1
)

// idleMark names the link and the activity epoch the idle time was dealt
// with for.
type idleMark struct {
	link  int64
	epoch uint64
}

// noteActivity records that something happened on the thread at at (unix
// milliseconds): the idle time is measured from the latest, and anything
// already decided about the idle time no longer holds.
func (a *actor) noteActivity(at int64) {
	a.idleEpoch++
	a.idleAt = max(a.idleAt, at)
}

// idleReady reports whether the thread is idle as far as the actor's memory
// tells: every condition at the top of this file but the store's outbox.
func (a *actor) idleReady() bool {
	// A switch of agent waits for the process to close (switch.go): the
	// runs queued for the next agent do not keep it open.
	// A process on a teammate's own account (Thread.Payer) closes once its
	// run ends: their credential is held no longer than their turn.
	switching := switchPending(a.thread) || a.rotateDue(a.thread) || a.thread.Payer != ""
	// Background work the agent started (subagents, a swarm, a background
	// command, a watcher) runs inside its process: closing it for being idle
	// would kill that work (Alex, 2026-12-14: a chat's helpers and builds kept
	// being cut off). An idle close waits for it to end; settling the thread
	// or switching its agent, which the person asked for, still closes.
	idleClose := a.m.cfg.IdleCloseAfter > 0 && !a.bgRunning()
	return (idleClose || a.thread.SettledAt != 0 || switching) && a.link != nil && a.linkSynced && a.warm &&
		a.proc != "" && !a.retiredRunning() && a.forced == nil &&
		a.thread.ActiveRunID == "" && (a.thread.QueuedCount == 0 || switching) && a.thread.PendingRequestID == "" &&
		a.inflight == nil && len(a.logged) == 0 && a.hold == holdNone &&
		!a.connecting && !a.startAsked && a.mode.wait == nil && a.givenUp == nil &&
		a.broken == nil && !a.foreignLog && !a.finished
}

// bgRunning reports whether the live process has background tasks running.
func (a *actor) bgRunning() bool {
	br, ok := a.sess.(agent.BackgroundReporter)
	return ok && a.proc != "" && br.BackgroundTasks() > 0
}

// syncIdle keeps the idle timer in step with the thread. It runs after
// everything the actor does: the timer is armed while the thread is idle,
// for what remains of IdleCloseAfter since the last activity, and stopped as
// soon as the thread is not idle.
func (a *actor) syncIdle() {
	if !a.idleReady() {
		a.stopIdleTimer()
		return
	}
	if a.idleDone == (idleMark{a.link.id, a.idleEpoch}) {
		return // dealt with: the runner closes the process, or a line comes
	}
	if a.idleTimer != nil && a.idleFor == a.idleEpoch {
		return
	}
	a.stopIdleTimer()
	wait := a.m.cfg.IdleCloseAfter - time.Duration(a.m.now()-a.idleAt)*time.Millisecond
	if wait <= 0 || a.thread.SettledAt != 0 || switchPending(a.thread) || a.rotateDue(a.thread) || a.thread.Payer != "" {
		// A settled thread's agent is closed at once (thread.settle).
		a.idleDue()
		return
	}
	a.idleTimer, a.idleFor = a.m.cfg.NewTimer(wait), a.idleEpoch
	a.idleC = a.idleTimer.C()
}

func (a *actor) stopIdleTimer() {
	if a.idleTimer != nil {
		a.idleTimer.Stop()
		a.idleTimer, a.idleC = nil, nil
	}
}

// idleDue sends the idle hint once the idle time has passed, after checking
// again, the store's outbox included, that the thread is idle.
func (a *actor) idleDue() {
	a.stopIdleTimer()
	if !a.idleReady() {
		return
	}
	l := a.link
	a.idleDone = idleMark{l.id, a.idleEpoch}
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		a.fail(fmt.Errorf("read outbox: %w", err))
		return
	}
	if len(rows) > 0 {
		// Settling them is activity, and the wait starts again then.
		return
	}
	proc, seq := a.proc, a.applied
	l.wg.Add(1)
	go func() {
		defer l.wg.Done()
		// Nothing comes back for a hint: the runner closes the process (its
		// exit record follows) or ignores the hint because something the hub
		// has not applied yet arrived (that line follows). A hint that
		// cannot be sent goes with its connection, which the reader sees
		// fail; the next connection is a new link, hinted again.
		_ = l.conn.SetIdleOK(l.ctx, true, proc, seq)
	}()
}

// forgetProc stores that no agent process runs, when the store still names
// one, so a restart does not reattach the thread for nothing.
func (a *actor) forgetProc() {
	if a.thread.RunnerProc == "" || a.broken != nil {
		return
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t.RunnerProc = ""
	if err := a.commit(b); err != nil {
		a.fail(err)
	}
}
