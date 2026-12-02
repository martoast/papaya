package threads

import (
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Permission modes, per run (docs/chat/12-review-resolutions.md T1, T6).
//
// The thread's stored PermMode is the mode its owner chose, as the agent last
// confirmed it. A run executes at an EFFECTIVE mode: the thread's mode, capped
// by the run's SenderMode, the highest mode its sender may run. Only a caller
// for whom agent.Caller.MayApprove holds at send time may run full access, so
// a run sent by a worker machine, an agent or an expired session has the
// ceiling agent.ModeAuto. Sending to a thread whose stored mode is full is
// refused for such callers; the ceiling covers a run queued before the thread
// was raised.
//
// Before a run's turn is handed to the agent, the agent is brought to the
// run's effective mode (set_permission_mode) when it may be running higher,
// and back to the thread's mode before a run entitled to it. While such a
// change, or a person's change of the thread's mode, is unconfirmed, no turn
// or steer is handed to the agent. The change counts only when the agent
// confirms exactly the mode asked for (agent.ControlOutcome with OK and
// Verified, and the mode it reports). A change that is refused, unverified,
// confirms another mode or gets no answer within Config.ModeConfirmTimeout
// fails the work waiting behind it, without sending any of it; a person's
// raise that is not confirmed only releases it, since running lower than asked
// gives the agent no authority. A change whose process ends first is void: the
// work waiting behind it starts in a new process launched in its mode.

// Purposes of a permission-mode change, carried in the id of its outbox row.
const (
	modeBySet   = "set"     // a person's thread.set
	modeForRun  = "run"     // lowered for a run whose sender may not run the thread's mode
	modeRestore = "restore" // back to the thread's mode, for a run entitled to it
)

// msgModeUnconfirmed is the failure of work that waited for a permission
// change the agent did not confirm.
const msgModeUnconfirmed = "the agent did not confirm the permission change; nothing was sent"

// reasonModeUnconfirmed is the Reason of a turn or steer row that waited for
// such a change and was never sent.
const reasonModeUnconfirmed = "the agent did not confirm the permission change"

// modeRowID names the outbox row of a permission change after what it asks.
// The row id is the agent's correlation id, so the purpose and the mode asked
// for come back with the agent's answer, and survive a hub restart, without a
// column of their own (store.OutboxEntry has none).
func modeRowID(base, purpose, target string) string {
	return base + "~" + purpose + "~" + target
}

// parseModeRow is the reverse of modeRowID.
func parseModeRow(id string) (purpose, target string, ok bool) {
	rest, target, ok := cutLast(id, "~")
	if !ok {
		return "", "", false
	}
	_, purpose, ok = cutLast(rest, "~")
	if !ok {
		return "", "", false
	}
	switch purpose {
	case modeBySet, modeForRun, modeRestore:
	default:
		return "", "", false
	}
	if agent.ModeRank(target) == 0 && target != agent.ModePlan {
		return "", "", false
	}
	return purpose, target, true
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// ceiling is the highest mode a run's sender may run. A run stored before
// senders were recorded has none and is treated as not entitled.
func ceiling(r agent.Run) string {
	if r.SenderMode == "" {
		return agent.ModeAuto
	}
	return r.SenderMode
}

// senderMode is the ceiling of a run sent by this caller now.
func senderMode(c agent.Caller, nowMs int64) string {
	if c.MayApprove(nowMs) {
		return agent.ModeFull
	}
	return agent.ModeAuto
}

// effectiveMode is the mode a run executes at on a thread in threadMode.
func effectiveMode(threadMode string, r agent.Run) string {
	if c := ceiling(r); agent.ModeRank(c) < agent.ModeRank(threadMode) {
		return c
	}
	return threadMode
}

// higher returns the higher-ranked of two modes; "" counts as unknown and
// loses to any mode.
func higher(a, b string) string {
	if a == "" || agent.ModeRank(b) > agent.ModeRank(a) {
		return b
	}
	return a
}

// modeChange is a permission-mode change written for the agent and not yet
// confirmed.
type modeChange struct {
	id      string // outbox row id; the agent's answer carries it
	purpose string
	target  string
	proc    string // the process it was addressed to
	// fails: when it is not confirmed, the work waiting behind it fails. Every
	// change except a person's raise.
	fails bool
	// lowers: a person's change to a lower mode. When its process ends first,
	// the thread takes the lower mode at once, so the next process starts in
	// it.
	lowers bool
}

// modeState is what the actor knows about the agent's permission mode. It is
// memory only: after a hub restart it is rebuilt from the log, which the
// session replays from the running process's start record, and from the
// outbox.
type modeState struct {
	// agent is the mode the running process is known to run at, or the highest
	// it may run at after an unconfirmed change; "" when unknown.
	agent string
	// perRun: the running process was launched at, or switched to, a mode for
	// one run below the thread's. What it then reports about its mode
	// describes the process, not the thread, and is not stored.
	perRun bool
	// launchUnknown: the process was started by someone else than this actor
	// (a hub before a restart). The first mode it reports is its launch mode:
	// below a full thread's, it was launched for a run (perRun).
	launchUnknown bool
	// wait is the change in flight, if any. At most one is.
	wait *modeChange
}

func newModeChange(id, proc, threadMode string) *modeChange {
	purpose, target, ok := parseModeRow(id)
	if !ok {
		return nil
	}
	lowers := purpose == modeBySet && agent.ModeRank(target) < agent.ModeRank(threadMode)
	raise := purpose == modeBySet && !lowers
	return &modeChange{id: id, purpose: purpose, target: target, proc: proc, fails: !raise, lowers: lowers}
}

// processStarted resets what is known for a new process. launched is the
// mode this actor launched it in, "" when it did not launch it.
func (ms *modeState) processStarted(launched, threadMode string) {
	ms.agent, ms.wait = launched, nil
	ms.perRun = launched != "" && agent.ModeRank(launched) < agent.ModeRank(threadMode)
	ms.launchUnknown = launched == ""
}

// noteReported takes a mode the agent reported about itself (init, a status
// line, the answer to a change) and says whether it describes the thread,
// that is, whether it is stored as the thread's mode.
func (ms *modeState) noteReported(mode, threadMode string, forRun bool) bool {
	if ms.launchUnknown {
		ms.launchUnknown = false
		if threadMode == agent.ModeFull && agent.ModeRank(mode) < agent.ModeRank(threadMode) {
			ms.perRun = true
		}
	}
	ms.agent = mode
	return !ms.perRun && !forRun
}

// modeOutcome is what one runner line says about a permission change.
type modeOutcome struct {
	oc       agent.ControlOutcome
	purpose  string
	target   string
	reported string // the mode the agent reported in the same line, "" if none
}

// modeOutcomeOf finds the answer to a permission change of ours among a line's
// updates, with the mode the agent reported alongside it.
func modeOutcomeOf(ups []agent.Update) *modeOutcome {
	var out *modeOutcome
	reported := ""
	for _, u := range ups {
		if u.Control != nil && u.Control.Subtype == "set_permission_mode" {
			if purpose, target, ok := parseModeRow(u.Control.ID); ok {
				out = &modeOutcome{oc: *u.Control, purpose: purpose, target: target}
			}
		}
		if u.Thread != nil && u.Thread.PermMode != nil {
			reported = *u.Thread.PermMode
		}
	}
	if out != nil {
		out.reported = reported
	}
	return out
}

func (mo *modeOutcome) confirmed() bool {
	return mo.oc.OK && mo.oc.Verified && mo.reported == mo.target
}

// resolveMode applies the agent's answer to a permission change to the
// batch's view of the agent. The change in flight, if this is its answer, is
// over. For a change made for a run, what the agent reports is the process's
// mode, never the thread's. It returns the change the answer settles, nil for
// a late answer to one already given up on.
func (b *batch) resolveMode(mo *modeOutcome) *modeChange {
	ms := &b.mode
	var settled *modeChange
	if ms.wait != nil && ms.wait.id == mo.oc.ID {
		settled, ms.wait = ms.wait, nil
	}
	switch {
	case mo.confirmed():
		ms.agent = mo.target
		switch mo.purpose {
		case modeForRun:
			ms.perRun = true
		default:
			ms.perRun = false
		}
	case mo.oc.OK && mo.reported != "":
		ms.agent = mo.reported // confirmed something else: that is what runs
	case mo.oc.OK:
		ms.agent = higher(ms.agent, mo.target) // said yes without a mode: assume the worst
	}
	b.modeForRun = mo.purpose != modeBySet
	return settled
}

// giveUpMode ends the change in flight as not confirmed (no answer before the
// deadline). The agent may still apply it, so the highest of its modes is
// assumed. A row not yet handed to the runner is never sent.
func (b *batch) giveUpMode() (*modeChange, []mark, error) {
	mc := b.mode.wait
	if mc == nil {
		return nil, nil, nil
	}
	b.mode.wait = nil
	b.mode.agent = higher(b.mode.agent, mc.target)
	rows, err := b.a.store().PendingOutbox(b.a.ctx, b.a.id)
	if err != nil {
		return nil, nil, err
	}
	var marks []mark
	for _, r := range rows {
		if r.ID == mc.id && !b.a.handedToRunner(r.ID) {
			marks = append(marks, mark{row: r, state: store.OutboxUndeliverable, reason: reasonModeUnconfirmed, quiet: true})
		}
	}
	return mc, marks, nil
}

// voidMode ends the change in flight because its process ended or was
// retired: no answer can count any more. A person's lowering takes effect on
// the stored mode, so the next process starts in it; its row is settled
// without a notice of its own.
func (b *batch) voidMode() (voided *modeChange) {
	mc := b.mode.wait
	b.mode.wait = nil
	if mc == nil {
		return nil
	}
	if mc.lowers {
		b.t.PermMode = mc.target
		b.putItem(b.notice(noticeID(b.a.id, "mode-void", mc.id), b.managerPos(), "info",
			"The agent's process ended before it confirmed the permission change; the thread now uses "+mc.target+
				" and the next process starts in it."))
	}
	return mc
}

// endModeWait ends the change in flight when its process ends or is retired.
// A replayed line only forgets it: what that meant was committed with the
// line before.
func (b *batch) endModeWait(replay bool) {
	if replay {
		b.mode.wait = nil
		return
	}
	b.voidMode()
}

// why says, for the person, why an answer did not confirm the change.
func (mo *modeOutcome) why() string {
	switch {
	case !mo.oc.OK && mo.oc.Error != "":
		return "it refused: " + mo.oc.Error
	case !mo.oc.OK:
		return "it refused"
	case mo.reported == "":
		return "it did not say which mode is now in force"
	}
	return "it reports " + mo.reported + " instead of " + mo.target
}

// modeFailed records that a change the work behind it depended on was not
// confirmed: that work is failed, none of it having been sent, and the person
// is told how to retry.
func (b *batch) modeFailed(mc *modeChange, why string) ([]mark, error) {
	a := b.a
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return nil, err
	}
	failure := &agent.Failure{Class: agent.FailUnknown, Message: msgModeUnconfirmed}
	var marks []mark
	activeHeld := false
	active := b.runs[b.t.ActiveRunID]
	for _, r := range rows {
		if (r.Kind != kindTurn && r.Kind != kindSteer) || a.handedToRunner(r.ID) {
			continue
		}
		marks = append(marks, mark{row: r, state: store.OutboxUndeliverable, reason: reasonModeUnconfirmed, quiet: true})
		if r.Kind == kindTurn && active.ID != "" && active.UserItemID == userItemID(a.id, r.ID) {
			activeHeld = true
		}
		if r.Kind == kindSteer {
			if err := b.failSteer(r.ID); err != nil {
				return nil, err
			}
		}
	}
	if activeHeld {
		active.Status, active.CompletedAt, active.Failure = agent.RunFailed, b.now, failure
		b.putRun(active)
		b.steers = slices.DeleteFunc(b.steers, func(s steerRef) bool { return s.runID == active.ID })
		b.t.ActiveRunID, b.t.PendingRequestID, b.t.PendingKind, b.t.Phase = "", "", "", ""
		b.t.Status, b.t.LastError, b.t.LastErrorClass = agent.ThreadFailed, msgModeUnconfirmed, agent.FailUnknown
	}
	for _, r := range b.queued() {
		r.Status, r.QueuePos, r.CompletedAt, r.Failure = agent.RunFailed, 0, b.now, failure
		b.putRun(r)
	}
	text := "The agent did not confirm the permission change (" + why + "), so nothing that was waiting for it was sent. " +
		"Send the message again to retry, or stop the agent so that the next message starts a fresh process in the thread's stored mode."
	b.putItem(b.notice(noticeID(a.id, "mode", mc.id), b.managerPos(), "warn", text))
	return marks, nil
}

// failSteer marks a steer that was never sent as failed.
func (b *batch) failSteer(msgID string) error {
	it, err := b.getItem(userItemID(b.a.id, msgID))
	if err != nil {
		return err
	}
	it.Status, it.UpdatedAt = agent.ItemFailed, b.now
	b.putItem(it)
	b.steers = slices.DeleteFunc(b.steers, func(s steerRef) bool { return s.msgID == msgID })
	return nil
}

// modeNeeded says which change, if any, the agent needs before the turn of
// run is handed to it: down to the run's effective mode when it may be
// running higher, or back up to it after the process was lowered for an
// earlier run.
func (a *actor) modeNeeded(run agent.Run) (purpose, target string) {
	eff := effectiveMode(a.thread.PermMode, run)
	cur := a.mode.agent
	if cur == "" {
		// Unknown: launched in the thread's mode or, for a run, lower.
		cur = a.thread.PermMode
	}
	switch {
	case agent.ModeRank(eff) < agent.ModeRank(cur):
	case a.mode.perRun && a.mode.agent != "" && agent.ModeRank(eff) > agent.ModeRank(a.mode.agent):
	default:
		return "", ""
	}
	if eff == a.thread.PermMode {
		return modeRestore, eff
	}
	return modeForRun, eff
}

// requestMode writes the change the agent needs before run's turn and waits
// for it.
func (a *actor) requestMode(purpose, target string) error {
	b := a.newBatch()
	b.keepStatus = true
	id := modeRowID(a.m.cfg.NewID("o"), purpose, target)
	if err := b.write(kindMode, "", func() error { return a.sess.SetPermissionMode(id, target) }); err != nil {
		// The agent cannot even be asked: the work that needs the mode fails
		// as if it had refused.
		marks, ferr := b.modeFailed(&modeChange{id: id, purpose: purpose, target: target, proc: a.proc, fails: true}, err.Error())
		if ferr != nil {
			return ferr
		}
		if err := b.settleRows(marks, nil); err != nil {
			return err
		}
		return a.commit(b)
	}
	b.mode.wait = newModeChange(id, a.proc, a.thread.PermMode)
	return a.commit(b)
}

// resumeModeWait finds, once the session has caught up after a restart, a
// change written for the running process and never handed to the runner: the
// work behind it waits for it as before the restart. One handed to the runner
// was seen in the log and is already being waited for.
func (a *actor) resumeModeWait() error {
	if a.mode.wait != nil || a.proc == "" {
		return nil
	}
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.Proc != a.proc || a.handedToRunner(r.ID) {
			continue
		}
		if mc := newModeChange(r.ID, r.Proc, a.thread.PermMode); mc != nil {
			a.mode.wait = mc
			a.syncModeTimer()
			return nil
		}
	}
	return nil
}

// syncModeTimer keeps the confirmation deadline in step with the change in
// flight.
func (a *actor) syncModeTimer() {
	id := ""
	if a.mode.wait != nil {
		id = a.mode.wait.id
	}
	if id == a.modeTimerFor {
		return
	}
	if a.modeTimer != nil {
		a.modeTimer.Stop()
		a.modeTimer, a.modeTimerC = nil, nil
	}
	a.modeTimerFor = id
	if id != "" {
		a.modeTimer = a.m.cfg.NewTimer(a.m.cfg.ModeConfirmTimeout)
		a.modeTimerC = a.modeTimer.C()
	}
}

// modeDeadline gives up on a change the agent has not answered in time.
func (a *actor) modeDeadline() {
	a.modeTimer, a.modeTimerC, a.modeTimerFor = nil, nil, ""
	if a.broken != nil || a.mode.wait == nil {
		return
	}
	b := a.newBatch()
	mc, marks, err := b.giveUpMode()
	if err != nil {
		a.fail(err)
		return
	}
	if mc.fails {
		m, err := b.modeFailed(mc, "no answer in time")
		if err != nil {
			a.fail(err)
			return
		}
		marks = append(marks, m...)
	} else {
		b.putItem(b.notice(noticeID(a.id, "mode", mc.id), b.managerPos(), "warn",
			"The agent did not confirm the permission change in time; the thread keeps its previous setting."))
	}
	if err := b.settleRows(marks, nil); err != nil {
		a.fail(err)
		return
	}
	if err := a.commit(b); err != nil {
		a.fail(err)
		return
	}
	a.pump()
}
