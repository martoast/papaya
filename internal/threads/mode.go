package threads

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Permission modes, per run (docs/chat/12-review-resolutions.md T1, T6).
//
// Two modes are kept apart:
//
//   - The SETTING is the thread's stored PermMode: the mode its owner chose and
//     is entitled to. It changes only when the agent confirms exactly the mode
//     a person asked for (agent.ControlOutcome with OK and Verified, and that
//     mode reported), or at once when nothing runs, since the next process is
//     launched in it. What the agent reports about its mode by itself (init, a
//     status line, an answer that names another mode, an answer that comes
//     after Papaya stopped waiting) is never stored as the setting.
//   - The OBSERVED mode (modeState.agent) is what the running process last
//     confirmed, or the highest it may be at after a change that was handed
//     over and not confirmed. It lives in memory, per process, and is rebuilt
//     from the log after a restart.
//
// A run executes at an EFFECTIVE mode: the setting, capped by the run's
// SenderMode, the highest mode its sender may run. Only a caller for whom
// agent.Caller.MayApprove holds at send time may run full access, so a run
// sent by a worker machine, an agent or an expired session has the ceiling
// agent.ModeAuto. Sending to a thread whose setting is full is refused for
// such callers; the ceiling covers a run queued before the thread was raised.
//
// Before a run's turn is handed to the agent, the agent is brought to the
// run's effective mode (set_permission_mode) when it may be running higher,
// and back to the setting before a run entitled to it. While such a change,
// or a person's change of the setting, is unconfirmed, no turn or steer is
// handed to the agent. A change that is refused, unverified, confirms another
// mode or gets no answer within Config.ModeConfirmTimeout counts as not made:
//
//   - When the process may now run above what it is allowed (the observed mode
//     exceeds, by agent.ModeRank, the setting, or for a change made for a run
//     that run's effective mode), the process is fenced like a process that
//     broke the protocol (actor.go, the reservation): nothing more is
//     dispatched to it and it is stopped with a stop that names it. Work
//     waiting for a change made for a run then starts in a new process,
//     launched in the run's effective mode.
//   - Otherwise a person's lowering, or a change made for a run, fails the work
//     waiting behind it, without sending any of it; a person's raise that is
//     not confirmed only releases it, since running lower than asked gives the
//     agent no authority.
//
// The same fence applies whenever the observed mode exceeds the setting with
// no change in flight, whatever the agent reported it for. A change whose
// process ends first is void: the work waiting behind it starts in a new
// process launched in its mode.
//
// A change given up on at its deadline is withdrawn if the sender has not yet
// reserved it (handoff.cancel): it is never written and its row is
// undeliverable. If the sender reserved it first, it may reach the agent: its
// row is unknown unless an acknowledgement proves it sent, and the observed
// mode is the higher of the two. An answer that arrives later never changes
// the setting and never lifts a fence; it only tells the observed mode.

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
// such a change and was never sent, and of a change withdrawn at its deadline
// before it was handed over.
const reasonModeUnconfirmed = "the agent did not confirm the permission change"

// reasonModeGivenUp is the Reason of a permission change that was handed to
// the transport before its deadline passed: it may have reached the agent.
const reasonModeGivenUp = "handed to the runner before Papaya stopped waiting for the agent to confirm it"

// msgModeTimedOut is the notice of a person's raise given up on at its
// deadline, and of any change whose give-up a failed actor could not commit.
const msgModeTimedOut = "The agent did not confirm the permission change in time; the thread keeps its previous setting."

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
	if c.Linked != nil {
		// Another person's agent on a linked Papaya: "Full everywhere" was
		// this hub's person's word about their own agents, not about
		// someone else's, so its run never goes above auto (a full-access
		// chat is brought down for it, as for a run queued before a raise).
		return agent.ModeAuto
	}
	if c.AgentOf == agent.AwaySender {
		// An away turn (P2): untrusted text from another Papaya's chat; a
		// tool waits for the person's yes, whatever the chat's setting.
		return agent.ModeSupervised
	}
	if c.AgentOf != "" {
		// An agent's message runs at the thread's own setting, full access
		// included (Alex, 2026-12-09: "Full everywhere"): a message from
		// another agent must never turn the chat's commands into approvals.
		return agent.ModeFull
	}
	if c.MayApprove(nowMs) {
		return agent.ModeFull
	}
	return agent.ModeAuto
}

// EffectiveMode is the mode run r executes at on a thread in threadMode (its
// ceiling caps the setting): what an agent calling from r may lend.
func EffectiveMode(threadMode string, r agent.Run) string { return effectiveMode(threadMode, r) }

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
	// agent is the observed mode: the mode the running process is known to
	// run at, or the highest it may run at after an unconfirmed change; ""
	// when unknown. It is never stored as the thread's setting.
	agent string
	// perRun: the running process was launched at, or switched to, a mode for
	// one run below the setting, so a later run entitled to the setting
	// brings it back up first (modeNeeded).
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
// line, the answer to a change) as the observed mode. It is never the
// setting.
func (ms *modeState) noteReported(mode, threadMode string) {
	if ms.launchUnknown {
		ms.launchUnknown = false
		if threadMode == agent.ModeFull && agent.ModeRank(mode) < agent.ModeRank(threadMode) {
			ms.perRun = true
		}
	}
	ms.agent = mode
}

// assumeWorst is the observed mode after a change to target that may or may
// not have taken effect: the higher of the two. An unknown observed mode
// counts as the setting, the highest the process may have been launched in.
func (b *batch) assumeWorst(target string) string {
	cur := b.mode.agent
	if cur == "" {
		cur = b.t.PermMode
	}
	return higher(cur, target)
}

// over reports whether the running process may run above limit.
func (b *batch) over(limit string) bool {
	return agent.ModeRank(b.mode.agent) > agent.ModeRank(limit)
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
// batch's view of the agent: the observed mode. The change in flight, if this
// is its answer, is over. The setting follows only a live, verified answer
// that matches a person's change still awaited; a replayed answer was
// committed with its line before, and a late one, to a change already given
// up on, never moves it. It returns the change the answer settles, nil for a
// late answer.
func (b *batch) resolveMode(mo *modeOutcome, live bool) *modeChange {
	ms := &b.mode
	var settled *modeChange
	if ms.wait != nil && ms.wait.id == mo.oc.ID {
		settled, ms.wait = ms.wait, nil
	}
	switch {
	case mo.confirmed():
		ms.agent = mo.target
		ms.perRun = mo.purpose == modeForRun
		if live && settled != nil && mo.purpose == modeBySet {
			b.t.PermMode = mo.target
		}
	case mo.oc.OK && mo.reported != "":
		ms.agent = mo.reported // confirmed something else: that is what runs
	case mo.oc.OK:
		ms.agent = b.assumeWorst(mo.target) // said yes without a mode
	}
	return settled
}

// giveUpMode ends the change in flight as not confirmed (no answer before the
// deadline). First, before any call that can block, its row is withdrawn
// from the sender by its id (withdraw; the reservation protocol at the top of
// actor.go): if the sender has not reserved it, it is never written and is
// undeliverable, and the observed mode stays. A row already handed to the
// transport (reserved, logged or acknowledged) may reach the agent: it is
// unknown unless an acknowledgement proves it sent, and the observed mode is
// the worse of the two. A process this leaves above what it is allowed is
// fenced at the same point (fenceIfOver). Only then is the outbox read and
// the outcome committed.
//
// An error leaves the withdrawal and any fence in place and is returned for
// the caller to fail the actor on; givenUp keeps the change, so the failure is
// recorded with the notice that marks it given up on (recordFailure).
func (a *actor) giveUpMode() error {
	mc := a.mode.wait
	authorised := a.authorised()
	handed := a.withdraw(mc.id)
	a.givenUp = mc
	b := a.newBatch()
	b.mode.wait = nil
	if handed {
		b.mode.agent = b.assumeWorst(mc.target)
	}
	b.fenceIfOver(mc, authorised, true)

	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return fmt.Errorf("read outbox: %w", err)
	}
	var marks []mark
	if i := slices.IndexFunc(rows, func(r store.OutboxEntry) bool { return r.ID == mc.id }); i >= 0 {
		mk := mark{row: rows[i], state: store.OutboxUndeliverable, reason: reasonModeUnconfirmed, quiet: true}
		if handed {
			mk.state, mk.reason = store.OutboxUnknown, reasonModeGivenUp
		}
		marks = append(marks, mk)
	}
	if !mc.fails {
		// The notice is also the durable record that this change was given
		// up on (catchUpModeLine, resumeModeWait).
		b.putItem(b.notice(noticeID(a.id, "mode", mc.id), b.managerPos(), "warn", msgModeTimedOut))
	}
	m, err := b.modeNotConfirmed(mc, "no answer in time", authorised)
	if err != nil {
		return err
	}
	marks = append(marks, m...)
	if m, err = b.fenceOverSetting(); err != nil {
		return err
	}
	marks = append(marks, m...)
	if m, err = b.retireOwed(); err != nil {
		return err
	}
	marks = append(marks, m...)
	if err := b.settleRows(marks, nil); err != nil {
		return err
	}
	if err := a.commit(b); err != nil {
		return err
	}
	a.givenUp = nil
	a.stopRetired()
	return nil
}

// withdraw takes row id back from the sender, if the sender has not reserved
// it (handoff.cancel), and reports whether the row may have reached the
// runner all the same: logged, reserved before the cancel, or acknowledged.
// Only a row with the sender can be reserved; one not handed to it yet is
// queued by this actor alone, which settles it before it would. withdraw
// makes no call that can block.
func (a *actor) withdraw(id string) (handed bool) {
	if _, logged := a.logged[id]; logged {
		return true
	}
	if a.inflight != nil && a.inflight.ID == id && a.link != nil {
		return !a.link.gate.cancel(id)
	}
	return a.modeSent == id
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

// modeNotConfirmed handles a change the agent did not confirm (refused,
// unverified, another mode, or no answer in time). authorised is what the
// active run was allowed before. A change made for a run that leaves the
// process above that run's mode fences and stops the process, and the run
// starts in a new one; otherwise a change the work behind it depended on
// fails that work. A person's raise changes nothing here: the setting stays,
// and fenceOverSetting deals with a process that may now run above it.
func (b *batch) modeNotConfirmed(mc *modeChange, why, authorised string) ([]mark, error) {
	if mc.purpose != modeBySet && b.over(authorised) {
		return b.retireOver(authorised, noticeID(b.a.id, "mode", mc.id))
	}
	if mc.fails {
		return b.modeFailed(mc, why)
	}
	return nil, nil
}

// lateModeAnswer tells the person that the agent answered a change of theirs
// after Papaya had stopped waiting: the setting stays what it was.
func (b *batch) lateModeAnswer(mo *modeOutcome) {
	b.putItem(b.notice(noticeID(b.a.id, "mode-late", mo.oc.ID), b.managerPos(), "info",
		"The agent answered a permission change after Papaya had stopped waiting for it; the thread keeps "+b.t.PermMode+"."))
}

// authorised is the highest mode the running process may be at for the work
// in hand: the active run's effective mode, or with no run active, the
// setting.
func (a *actor) authorised() string {
	if run, ok := a.runs[a.thread.ActiveRunID]; ok {
		return effectiveMode(a.thread.PermMode, run)
	}
	return a.thread.PermMode
}

// retireOver fences and stops the running process, whose observed mode is
// above limit, through the same retirement as a protocol violation: what it
// was not yet handed is withheld, and its stop names it, so the next run
// starts in a new process launched in the mode it is allowed.
//
// The process may be fenced already by fenceIfOver, earlier in this batch:
// its rows are then classified with the reservation captured then.
func (b *batch) retireOver(limit, notice string) ([]mark, error) {
	a := b.a
	proc, observed := a.proc, b.mode.agent
	b.owed = nil
	marks, err := a.fenceWithOutbox(proc, overReason(observed, limit))
	if err != nil {
		return nil, err
	}
	b.putItem(b.notice(notice, b.managerPos(), "warn",
		"The agent's process may be running in "+observed+", more than the "+limit+" allowed here, and did not confirm a lower mode. "+
			"Papaya is stopping it; work waiting for it starts in a new process launched in the mode it is allowed."))
	return marks, nil
}

// overReason is the retirement reason of a process that may run in observed,
// above limit.
func overReason(observed, limit string) string {
	return "it may run in " + observed + ", above the " + limit + " it is allowed"
}

// owedRetire is a retirement decided and fenced early in a batch
// (fenceIfOver) and classified later in it (retireOver).
type owedRetire struct{ limit, notice string }

// noteReports takes the modes the agent reported about itself in a line as
// the observed mode (threadDelta does the same; taking one twice changes
// nothing).
func (b *batch) noteReports(ups []agent.Update) {
	for _, u := range ups {
		if u.Thread != nil && u.Thread.PermMode != nil {
			b.mode.noteReported(*u.Thread.PermMode, b.t.PermMode)
		}
	}
}

// fenceIfOver fences the running process at once when what the batch now
// knows of its mode leaves it above what it is allowed: above authorised, the
// effective mode of the work in hand, after unconfirmed, a change made for a
// run, was not confirmed (modeNotConfirmed); or, with setting, above the
// setting with no change in flight (fenceOverSetting). Those two make the
// decision again later in the batch, after calls to the store; this takes it
// from memory alone and fences under the sender's lock before any of them
// (the reservation protocol at the top of actor.go). retireOver then reads
// and classifies the rows with the reservation captured here.
func (b *batch) fenceIfOver(unconfirmed *modeChange, authorised string, setting bool) {
	a := b.a
	if a.proc == "" || a.retiredRunning() {
		return
	}
	var o owedRetire
	switch {
	case unconfirmed != nil && unconfirmed.purpose != modeBySet && b.over(authorised):
		o = owedRetire{limit: authorised, notice: noticeID(a.id, "mode", unconfirmed.id)}
	case setting && b.mode.wait == nil && b.over(b.t.PermMode):
		o = owedRetire{limit: b.t.PermMode, notice: noticeID(a.id, "over", a.proc)}
	default:
		return
	}
	a.fenceNow(a.proc, overReason(b.mode.agent, o.limit))
	b.owed = &o
}

// retireOwed classifies a retirement fenced by fenceIfOver that neither
// modeNotConfirmed nor fenceOverSetting took up. They decide on the same
// state, so this only keeps a fence from going unclassified should they ever
// drift apart.
func (b *batch) retireOwed() ([]mark, error) {
	if b.owed == nil {
		return nil, nil
	}
	return b.retireOver(b.owed.limit, b.owed.notice)
}

// fenceOverSetting retires the running process when it may run above the
// setting with no change in flight, whatever made it so: the agent's own
// report, an answer naming another mode, or a change given up on. A process
// fenceIfOver fenced for this in the same batch is retired here too.
func (b *batch) fenceOverSetting() ([]mark, error) {
	a := b.a
	if a.proc == "" || (a.retiredRunning() && b.owed == nil) || b.mode.wait != nil || !b.over(b.t.PermMode) {
		return nil, nil
	}
	return b.retireOver(b.t.PermMode, noticeID(a.id, "over", a.proc))
}

// fenceOverSettingNow is fenceOverSetting in a batch of its own, once the
// session has caught up with the log.
func (a *actor) fenceOverSettingNow() error {
	if a.proc == "" || a.retiredRunning() || a.mode.wait != nil ||
		agent.ModeRank(a.mode.agent) <= agent.ModeRank(a.thread.PermMode) {
		return nil
	}
	b := a.newBatch()
	b.keepStatus = true
	marks, err := b.fenceOverSetting()
	if err != nil {
		return err
	}
	if err := b.settleRows(marks, nil); err != nil {
		return err
	}
	if err := a.commit(b); err != nil {
		return err
	}
	a.stopRetired()
	return nil
}

// catchUpModeLine handles, while the session catches up after a restart, a
// permission change logged for the running process. One this hub, or one
// before it, gave up on (its notice is stored with the give-up) may still
// have reached the agent: the observed mode is the worse of the two. Any
// other is in flight until its answer is seen.
func (b *batch) catchUpModeLine(id, proc string) error {
	mc := newModeChange(id, proc, b.t.PermMode)
	if mc == nil {
		return nil
	}
	_, err := b.a.store().GetItem(b.a.ctx, noticeID(b.a.id, "mode", id))
	switch {
	case err == nil:
		b.mode.agent = b.assumeWorst(mc.target)
	case errors.Is(err, store.ErrNotFound):
		b.mode.wait = mc
	default:
		return fmt.Errorf("read the notice of %s: %w", id, err)
	}
	return nil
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
// for it. The change carries dec, the run's authorisation: it is made for
// that run's sender (a raise back to the thread's mode is authority-bearing),
// so the dispatch gate judges it by theirs.
func (a *actor) requestMode(purpose, target string, dec agent.Decider) error {
	b := a.newBatch()
	b.keepStatus = true
	b.rowAuth = &dec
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
// was seen in the log and is already being waited for. One whose notice is
// stored was given up on at its deadline by an actor that failed before
// committing the rest: it is given up on again at once.
func (a *actor) resumeModeWait() error {
	if a.mode.wait != nil || a.proc == "" {
		return nil
	}
	rows, err := a.store().PendingOutbox(a.ctx, a.id)
	if err != nil {
		return fmt.Errorf("read outbox: %w", err)
	}
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if r.Proc != a.proc || a.handedToRunner(r.ID) {
			continue
		}
		if mc := newModeChange(r.ID, r.Proc, a.thread.PermMode); mc != nil {
			a.mode.wait = mc
			// An actor that gave this change up at its deadline and failed
			// before committing that stored its notice with the failure: it is
			// given up again now, before anything is dispatched, and is never
			// sent after all.
			_, err := a.store().GetItem(a.ctx, noticeID(a.id, "mode", mc.id))
			switch {
			case err == nil:
				return a.giveUpMode()
			case !errors.Is(err, store.ErrNotFound):
				return fmt.Errorf("read the notice of %s: %w", mc.id, err)
			}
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
	if err := a.giveUpMode(); err != nil {
		a.fail(err)
		return
	}
	a.pump()
}
