package threads

// Forced stop: run.interrupt with force.
//
// A normal stop asks the agent to interrupt its turn (decideInterrupt). A
// forced stop asks the runner to stop the agent's process: Conn.Stop with
// force, naming the process the active run belongs to, never "whatever is
// running now", so a stop still on its way when that process has ended and
// another has started is refused by the runner (runner.ErrStaleProcess) and
// can never reach the replacement.
//
// It is authorised like a normal stop: the caller must see the thread, and the
// batch that records it carries the policy version the caller was authorised
// under (store.Batch.ExpectPolicy). That commit is where the stop is decided:
// a caller whose authority was revoked meanwhile is refused there, and nothing
// has been fenced, sent or written for it.
//
// Once decided, the stop is an event that must stop dispatch to that process,
// and follows the reservation protocol at the top of actor.go: right after the
// commit, before any call that can block, the process is fenced and the
// sender's reservation captured (fenceNow). Then Stop is sent, on its own
// goroutine, and only then is the outbox read and classified with the
// captured reservation: a row of that process the sender had not reserved is
// undeliverable with reasonStopped, the reserved one (or one the runner has
// logged) is unknown unless its acknowledgement or written record proves it
// sent. The stopped process is the actor's retired process (actor.go), so
// nothing more is dispatched to it, the fence outlives the connection, and
// Stop is asked again on a new connection (stopRetired).
//
// The outcome is whichever comes first of two:
//
//   - the exit of that process in the runner log: the stop is confirmed. The
//     run it stopped ends interrupted (agent.RunInterrupted, shown as "you
//     stopped it"; the run's interrupt item says who stopped it and that it
//     was forced). Only a run whose message never reached the agent ends
//     cancelled (agent.RunCancelled: the contract keeps it for work that
//     never reached the agent). The requests of that process are cancelled
//     as at any process end, and queued work starts in the next process,
//     launched with resume;
//   - the runner refusing the stop as stale: that process had already ended.
//     Nothing about the process running now changes (the fence names only
//     the stopped process; no detach), the run ends as the log says, and the
//     command's answer is ok false, CodeConflict, msgStopStale. Conflict is
//     the existing code for a command that contradicts the current state.
//
// The command is answered when Conn.Stop returns: an attached stop only
// submits the request, so a nil return is "accepted" (ok true) and the
// confirmation comes from the log. With no connection, or with the stop
// already submitted on this connection, it is answered at once (ok true):
// the fence is in force and the stop goes out with the next connection. Its
// receipt is stored with that answer, on its own: the effects (the stop's
// record, its audit entry) were committed at the decision, before the
// outcome could be known. A retry with the same clientId in between finds the
// stop again and waits for the same answer.
//
// If the process has not ended StopConfirmTimeout (15 s, the interrupt
// deadline of docs/chat/10-performance-memory.md and the force-stop delay of
// 03 section 3.4) after the decision, the thread says it could not confirm the
// stop (a notice and its last error); the fence stays until that process
// ends, so nothing is dispatched to it again. A command still waiting is
// answered ok false, CodeConflict, msgStopUnconfirmed.
//
// A second forced stop for the same process, until that process ends, sends
// nothing: it gets the same answer as the first (waiting for it if needed),
// with a receipt and an audit entry of its own.
//
// The stop is durable: its interrupt item (forcedItemID, status running until
// the outcome) is found again by a fresh actor (loadSteers), which fences the
// process when the log shows it running (applyLine) and asks the runner again.

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// defaultStopConfirmTimeout is Config.StopConfirmTimeout when none is given.
const defaultStopConfirmTimeout = 15 * time.Second

// reasonStopped is the reason of a row that a forced stop kept from its
// process (store.OutboxEntry.Reason).
const reasonStopped = "stopped"

const (
	msgStopStale       = "that process already ended"
	msgStopUnconfirmed = "Papaya asked the machine to stop the agent's process and got no confirmation that it ended. " +
		"Nothing more is sent to that process."
)

func isForceStop(cmd agent.ClientCommand) bool { return cmd.Type == agent.CmdRunInterrupt && cmd.Force }

// forcePrefix starts the request id part of a forced stop's item id.
const forcePrefix = "force."

func forcedItemID(threadID, proc string) string { return interruptItemID(threadID, forcePrefix+proc) }

func stopNoticeID(threadID, proc string) string { return noticeID(threadID, "stop", proc) }

// forcedStop is a forced stop of one process, from its decision to the end of
// that process.
type forcedStop struct {
	proc  string     // the process the stop names
	runID string     // the run it stops
	by    string     // who stopped it
	item  agent.Item // its interrupt item, as stored
	// outcome is the answer every command for this stop gets, once known.
	outcome *agent.Ack
	waiters []forceWaiter
	// stale: the runner refused the stop because the process had already
	// ended; its end does not cancel the run.
	stale bool
}

// forceWaiter is a forced stop command waiting for the runner's answer.
type forceWaiter struct {
	c    cmdMsg
	hash string
}

func (f *forcedStop) okAck() agent.Ack {
	return agent.Ack{OK: true, RunID: f.runID, ItemID: f.item.ID}
}

func (f *forcedStop) failAck(msg string) agent.Ack {
	return agent.Ack{Code: CodeConflict, Error: msg, RunID: f.runID, ItemID: f.item.ID}
}

// forcedFromItem returns the forced stop an item records while it is in
// flight, or nil.
func forcedFromItem(threadID string, it agent.Item) *forcedStop {
	prefix := forcedItemID(threadID, "")
	if it.Type != agent.ItemInterrupt || it.Status != agent.ItemRunning || !strings.HasPrefix(it.ID, prefix) {
		return nil
	}
	var in agent.Interrupt
	if json.Unmarshal(it.Payload, &in) != nil || !in.Forced {
		return nil
	}
	return &forcedStop{proc: strings.TrimPrefix(it.ID, prefix), runID: it.RunID, by: in.By, item: it}
}

// resumeForced completes, after a restart, a forced stop found in flight: its
// deadline runs again, unless it passed before (its notice is stored).
func (a *actor) resumeForced() error {
	f := a.forced
	if f == nil {
		return nil
	}
	_, err := a.store().GetItem(a.ctx, stopNoticeID(a.id, f.proc))
	switch {
	case err == nil:
		ack := f.failAck(msgStopUnconfirmed)
		f.outcome = &ack
	case errors.Is(err, store.ErrNotFound):
		a.armStopTimer()
	default:
		return fmt.Errorf("read item: %w", err)
	}
	return nil
}

// forcedOf returns the forced stop of proc, or nil.
func (a *actor) forcedOf(proc string) *forcedStop {
	if f := a.forced; f != nil && proc != "" && f.proc == proc {
		return f
	}
	return nil
}

// forceStop carries out a forced stop command (the top of this file). It
// reports false when the answer is sent later, by forceOutcome.
func (a *actor) forceStop(c cmdMsg, b *batch, hash string) (agent.Ack, bool) {
	active := b.t.ActiveRunID
	switch f := a.forcedOf(a.proc); {
	case active == "":
		return a.conclude(c, b, hash, agent.Ack{OK: true}), true // no run: nothing to stop, as for a normal stop
	case f != nil:
		return a.joinForced(c, b, hash, f)
	case a.proc == "":
		return a.conclude(c, b, hash, a.cancelUnstarted(c, b)), true
	}
	proc := a.proc
	payload, err := marshal(agent.Interrupt{By: c.caller.Login, Forced: true})
	if err != nil {
		return a.conclude(c, b, hash, nack(c.cmd, CodeInvalid, err.Error())), true
	}
	it := agent.Item{
		ID: forcedItemID(a.id, proc), RunID: active, Pos: b.managerPos(), Type: agent.ItemInterrupt,
		Status: agent.ItemRunning, Payload: payload, StartedAt: b.now, UpdatedAt: b.now,
	}
	b.putItem(it)
	b.t.Status = agent.ThreadStopping
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, c.cmd.Type, active))
	if ack, ok := a.commitDecision(c, b, hash); !ok {
		return ack, true
	}
	// Decided: from here dispatch to proc must stop. The fence and the
	// capture of the reservation come before any call that can block.
	fresh := a.retired != proc // a process retired already is fenced, and its rows classified
	if fresh {
		a.fenceNow(proc, reasonStopped)
	}
	f := &forcedStop{proc: proc, runID: active, by: c.caller.Login, item: it, waiters: []forceWaiter{{c: c, hash: hash}}}
	a.forced = f
	a.armStopTimer()
	a.stopRetired()
	a.wantRunner = true
	if fresh {
		if err := a.classifyStopped(proc); err != nil {
			// The fence stays until the actor ends; a fresh one finds the
			// stop's item and completes it. The waiter is answered then.
			a.fail(err)
			return agent.Ack{}, false
		}
	}
	a.answerIfSubmitted(f)
	return agent.Ack{}, false
}

// joinForced answers a forced stop of a process whose stop is decided
// already: with the same outcome, and without asking the runner again.
func (a *actor) joinForced(c cmdMsg, b *batch, hash string, f *forcedStop) (agent.Ack, bool) {
	if f.outcome != nil {
		ack := *f.outcome
		if ack.OK {
			b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, c.cmd.Type, f.runID))
		}
		return a.conclude(c, b, hash, ack), true
	}
	// The caller's authority is checked at a commit of its own; the answer is
	// the first command's, once the runner has given it.
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, c.cmd.Type, f.runID))
	if ack, ok := a.commitDecision(c, b, hash); !ok {
		return ack, true
	}
	f.waiters = append(f.waiters, forceWaiter{c: c, hash: hash})
	a.stopRetired()
	a.answerIfSubmitted(f)
	return agent.Ack{}, false
}

// answerIfSubmitted answers the stop's commands when no Stop is waiting for
// the runner's answer: there is no connection (the stop goes out with the
// next one), or it was submitted on this one already.
func (a *actor) answerIfSubmitted(f *forcedStop) {
	if a.forced == f && f.outcome == nil && !a.stopOut {
		a.forceOutcome(f.okAck())
	}
}

// commitDecision commits b, the decision of command c without its receipt.
// On failure it returns the answer to give.
func (a *actor) commitDecision(c cmdMsg, b *batch, hash string) (agent.Ack, bool) {
	err := a.commit(b)
	switch {
	case err == nil:
		return agent.Ack{}, true
	case errors.Is(err, store.ErrConflict):
		return a.afterConflict(c, hash, b.now), false
	}
	return nack(c.cmd, CodeBusy, "the stop could not be saved: "+err.Error()), false
}

// cancelUnstarted stops a run no process runs: none has started for it (the
// machine may be unreachable). There is nothing to ask the runner; the run
// ends in this batch, cancelled when its message never reached an agent
// (stoppedStatus), and its message, if no runner has it, is never sent.
func (a *actor) cancelUnstarted(c cmdMsg, b *batch) agent.Ack {
	active := b.t.ActiveRunID
	payload, err := marshal(agent.Interrupt{By: c.caller.Login, Forced: true, Done: true})
	if err != nil {
		return nack(c.cmd, CodeInvalid, err.Error())
	}
	it := agent.Item{
		ID: interruptItemID(a.id, a.m.cfg.NewID("o")), RunID: active, Pos: b.managerPos(), Type: agent.ItemInterrupt,
		Status: agent.ItemCompleted, Payload: payload, StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
	}
	b.putItem(it)
	status, err := b.stoppedStatus(active, nil)
	if err != nil {
		return nack(c.cmd, CodeBusy, err.Error())
	}
	if turn := b.stoppedTurn(active); !a.handedToRunner(turn.row.ID) {
		if err := b.settleRows([]mark{turn}, nil); err != nil {
			return nack(c.cmd, CodeBusy, err.Error())
		}
	}
	if err := b.endRun(status, nil, nil); err != nil {
		return nack(c.cmd, CodeBusy, err.Error())
	}
	b.audit = append(b.audit, auditOf(c.caller, a.thread, b.now, c.cmd.Type, active))
	return agent.Ack{OK: true, RunID: active, ItemID: it.ID}
}

// classifyStopped reads the outbox after the fence of proc and commits what
// the stop means for its rows (the top of this file). A permission change in
// flight to proc is void: no answer from it counts any more.
func (a *actor) classifyStopped(proc string) error {
	marks, err := a.fenceWithOutbox(proc, reasonStopped)
	if err != nil {
		return err
	}
	b := a.newBatch()
	b.keepStatus = true
	b.voidMode()
	if err := b.settleRows(marks, nil); err != nil {
		return err
	}
	return a.commit(b)
}

// forcedAnswer takes the runner's answer to a Stop as the outcome of the
// forced stop of that process, if it has none yet.
func (a *actor) forcedAnswer(r stopResult) {
	f := a.forcedOf(r.proc)
	if f == nil || f.outcome != nil {
		return
	}
	switch {
	case r.err == nil:
		a.forceOutcome(f.okAck())
	case errors.Is(r.err, runner.ErrStaleProcess):
		// The process had ended: nothing is left to stop or to confirm. The
		// stop's item says it did not take effect, and the thread no longer
		// shows stopping. The fence on that process stays until its end
		// reaches the log: nothing may be dispatched to it meanwhile.
		f.stale = true
		a.stopStopTimer()
		if a.broken == nil {
			b := a.newBatch()
			it := f.item
			it.Status, it.CompletedAt, it.UpdatedAt = agent.ItemFailed, b.now, b.now
			b.putItem(it)
			if b.t.Status == agent.ThreadStopping {
				b.t.Status = agent.ThreadRunning // syncStatus derives it from the run again
			}
			if err := a.commit(b); err != nil {
				a.fail(err)
			}
		}
		a.forceOutcome(f.failAck(msgStopStale))
	}
	// Any other failure: the stop may not have reached the runner. The
	// connection is dropped (handleStopResult) and the stop asked again on
	// the next one; the commands wait for that answer or the deadline.
}

// forceOutcome answers every command waiting for the forced stop and keeps
// the answer for later ones. Each answer's receipt is stored on its own: the
// stop's effects were committed at its decision.
func (a *actor) forceOutcome(ack agent.Ack) {
	f := a.forced
	if f == nil || f.outcome != nil {
		return
	}
	f.outcome = &ack
	waiters := f.waiters
	f.waiters = nil
	for _, w := range waiters {
		got := ack
		got.Type, got.ClientID = agent.FrameAck, w.c.cmd.ClientID
		rc, err := receiptOf(w.c, w.hash, got, a.m.now())
		if err != nil {
			w.c.reply <- nack(w.c.cmd, CodeInvalid, err.Error())
			continue
		}
		w.c.reply <- a.refuse(w.c, rc, got) // stores the receipt alone, whatever the answer
	}
}

func (a *actor) armStopTimer() {
	a.stopStopTimer()
	a.stopTimer = a.m.cfg.NewTimer(a.m.cfg.StopConfirmTimeout)
	a.stopTimerC = a.stopTimer.C()
}

func (a *actor) stopStopTimer() {
	if a.stopTimer != nil {
		a.stopTimer.Stop()
	}
	a.stopTimer, a.stopTimerC = nil, nil
}

// stopDeadline: the forced process has not ended in time. The thread says so;
// the fence stays until that process ends.
func (a *actor) stopDeadline() {
	a.stopTimer, a.stopTimerC = nil, nil
	f := a.forced
	if f == nil || f.stale || a.broken != nil {
		return
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t.LastError, b.t.LastErrorClass = msgStopUnconfirmed, agent.FailUnknown
	b.putItem(b.notice(stopNoticeID(a.id, f.proc), b.managerPos(), "warn", msgStopUnconfirmed))
	if err := a.commit(b); err != nil {
		a.fail(err)
		return
	}
	a.forceOutcome(f.failAck(msgStopUnconfirmed))
}

// forcedOver forgets the forced stop once its process's end is committed. An
// end that comes before the runner's answer to Stop confirms the stop.
func (a *actor) forcedOver(f *forcedStop) {
	if a.forced != f {
		return
	}
	a.forceOutcome(f.okAck())
	a.stopStopTimer()
	a.forced = nil
}

// settleForced records on the stop's item that its process has ended.
func (b *batch) settleForced(f *forcedStop) {
	if f.stale {
		return // settled when the runner refused it
	}
	it := f.item
	payload, err := marshal(agent.Interrupt{By: f.by, Forced: true, Done: true})
	if err != nil {
		return // three plain fields cannot fail to encode
	}
	it.Payload, it.Status, it.CompletedAt, it.UpdatedAt = payload, agent.ItemCompleted, b.now, b.now
	b.putItem(it)
}

// stoppedTurn is the mark of the message of a run a forced stop ended: a line
// no runner has never will be sent. settleRows leaves it alone when the row
// is no longer pending or is marked already in the batch (logged: unknown).
func (b *batch) stoppedTurn(runID string) mark {
	id := msgOfItem(b.a.id, b.runs[runID].UserItemID)
	return mark{row: store.OutboxEntry{ID: id}, state: store.OutboxUndeliverable, reason: reasonStopped, quiet: true}
}

// stoppedStatus is the final status of run, ended by a forced stop without a
// turn the session saw open: cancelled when its message never reached an
// agent (not with the runner or the sender, not marked unknown in marks, and
// not stored sent or unknown), interrupted otherwise.
func (b *batch) stoppedStatus(runID string, marks []mark) (agent.RunStatus, error) {
	id := msgOfItem(b.a.id, b.runs[runID].UserItemID)
	if b.a.handedToRunner(id) {
		return agent.RunInterrupted, nil
	}
	for _, mk := range marks {
		if mk.row.ID == id && mk.state == store.OutboxUnknown {
			return agent.RunInterrupted, nil
		}
	}
	rows, err := b.a.store().ListOutbox(b.a.ctx, b.a.id)
	if err != nil {
		return "", fmt.Errorf("read outbox: %w", err)
	}
	for _, r := range rows {
		if r.ID == id && (r.State == store.OutboxSent || r.State == store.OutboxUnknown) {
			return agent.RunInterrupted, nil
		}
	}
	return agent.RunCancelled, nil
}

// asInterrupted turns the turn end in ups, the session's account of a process
// end, into the interruption of the run a forced stop ended: its turn was
// open, so it had reached the agent.
func asInterrupted(ups []agent.Update) []agent.Update {
	out := make([]agent.Update, len(ups))
	copy(out, ups)
	for i, u := range out {
		if u.TurnEnd != nil {
			te := *u.TurnEnd
			te.Status, te.Failure = agent.RunInterrupted, nil
			out[i].TurnEnd = &te
		}
	}
	return out
}
