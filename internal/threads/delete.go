package threads

// Deleting a thread (DELETE /api/threads/{id}).
//
// Who may: the thread's owner, as a person or the person's own browser (not
// an agent acting with the owner's login), and only while the hub's own
// visibility rule still shows them the thread. An admin who can see a
// member's thread cannot delete it: they are answered exactly as for a
// missing thread.
//
// Deletion is a durable state machine. Its destructive steps happen only on
// positive evidence that the step before them is complete:
//
//	marked     the deleting marker (agent.Thread.DeletingAt) is committed
//	           through the same path as every mutating command: the caller's
//	           policy version (store.Batch.ExpectPolicy), its person
//	           session's end (NotAfter) when it holds person authority, and
//	           the hub's commit gate held through the commit. A revocation
//	           between the route's check and the marker refuses the marker,
//	           and nothing is stopped, cleaned or changed. From the marker
//	           on, the thread takes no command and no subscription (it is
//	           answered as missing) but is listed in the sidebar as being
//	           deleted (agent.AttentionDeleting).
//	stopped    the thread's agent process, named by its instance, is asked
//	           to stop, gracefully and then forced; its exit record for that
//	           process is read from the runner's log (a stale-process answer
//	           says only that this process is not the current one); then the
//	           runner's own stop confirmation (runner.Client.Stop, which
//	           answers only once the whole process group has drained, and
//	           kills a verified surviving group when forced) must answer.
//	           That answer is the drain evidence. Recorded "exit_confirmed".
//	removed    papaya-runner itself removes the thread's state from the
//	           machine (runner.Client.RemoveState: `papaya-runner remove`,
//	           which refuses unless its own check finds the runner stopped
//	           and the group drained, and removes only that thread's
//	           directory under its state root); its answer is the
//	           confirmation. Recorded "state_removed".
//	released   the hub releases the account claim when no other thread of
//	           the owner is on that machine (Config.ReleaseThread). Recorded
//	           "claim_released".
//	deleted    the thread and everything keyed to it leave the store, in the
//	           same store transaction as the audit entry "thread.delete"/"ok"
//	           (store.Store.DeleteThreadAudited).
//
// A thread that was never launched (no writer generation was ever stored,
// and one is stored before any runner start) has nothing on its machine:
// it goes from marked straight to released.
//
// What counts as evidence (reviews/release-0.4b-5a7aa16.md): only an answer
// of the papaya-runner binary itself. The runner client keeps three answers
// apart, and only the second is ever taken as absence:
//
//	runner.ErrRunnerMissing  the executable is missing or cannot run on the
//	                         machine: nothing ran, so nothing is known. The
//	                         hub reinstalls it (EnsureBinary, idempotent);
//	                         until that works the deletion waits, saying
//	                         "Papaya's runner is not installed there any
//	                         more", and nothing is removed.
//	runner.ErrNotFound       the runner ran and found the thread's state
//	                         directory positively absent. That is confirmed
//	                         absence only for a thread that never ran a
//	                         process (no runner log id, process or native
//	                         session is recorded for it), or after the audit
//	                         trail recorded the drain ("exit_confirmed").
//	                         For a thread that ran a process and has no
//	                         recorded drain it is UNKNOWN (the state may have
//	                         been removed under a live agent): the deletion
//	                         waits and says so.
//	runner.ErrUninspectable  the runner ran but could not look (permission,
//	                         I/O): nothing is known; the deletion waits.
//
// While a step is not confirmed (the machine cannot be reached, the stop is
// not confirmed, a descendant of the agent survives, the removal is not
// confirmed, the hub's release fails) the thread stays marked, with its claim
// and its runner state, and the step is retried: at once when the owner asks
// again, otherwise after a backoff (Config.DeleteBackoff), and at the next
// start (Resume). Each transition is in the audit trail
// ("thread.delete.step"; "thread.delete.runner"/"unresolved" when a step
// waits), and the audit trail is also how a restart finds the step to resume
// at: no completed step is carried out again.
//
// A machine that never comes back cannot hold a thread forever: an operator
// on the hub host runs `papaya chat-thread forget THREAD` (cmd/papaya),
// which records "thread.delete.forget"/"requested" in the audit trail; the
// next attempt then skips the machine's steps ("thread.delete.runner"/
// "forgotten"), releases the claim and deletes the records. Whatever still
// runs on that machine is then no longer known to Papaya, and may still be
// running as the thread's account: the operator must isolate or retire that
// account on the machine before relying on the released claim (a new thread
// of another person could otherwise be given an account an old agent still
// uses).
//
// Files the agent wrote in the thread's folder are never touched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Audit actions and outcomes of a deletion.
const (
	auditDelete       = "thread.delete"
	auditDeleteRunner = "thread.delete.runner"
	auditDeleteStep   = "thread.delete.step"
	// AuditDeleteForget is the operator's request to forget the runner of a
	// thread being deleted (cmd/papaya chat-thread forget), with outcome
	// OutcomeRequested.
	AuditDeleteForget = "thread.delete.forget"
	OutcomeRequested  = "requested"

	outcomeStarted    = "started"
	outcomeUnresolved = "unresolved"
	outcomeForgotten  = "forgotten"

	stepStopRequested = "stop_requested"
	stepExitConfirmed = "exit_confirmed"
	stepStateRemoved  = "state_removed"
	stepClaimReleased = "claim_released"
)

// Deletion retries.
const (
	deleteRetryBase = 5 * time.Second
	deleteRetryCap  = 2 * time.Minute
	// deleteAttemptTimeout bounds one attempt's work on the machine.
	deleteAttemptTimeout = 3 * time.Minute
)

func deleteBackoff(attempt int) time.Duration {
	d := deleteRetryBase
	for i := 1; i < attempt && d < deleteRetryCap; i++ {
		d *= 2
	}
	return min(d, deleteRetryCap)
}

// Attention texts of a thread being deleted.
const (
	textDeleting        = "Deleting"
	textDeletingRetry   = "Deleting: retrying"
	textDeletingWaitFor = "Deleting: waiting for "
)

// DeleteOutcome is the answer to a deletion request.
type DeleteOutcome struct {
	// Done: the thread has left the store.
	Done bool
	// Otherwise the deletion is under way: Machine names what it waits for
	// (the thread's machine, or "" when the hub itself must retry) and
	// Status is the text the sidebar shows for the thread.
	Machine string
	Status  string
}

// deleteJob is one thread's deletion being carried out by its goroutine.
type deleteJob struct {
	kick chan struct{} // a request to retry now
	done chan struct{} // closed when the goroutine ends

	mu       sync.Mutex
	attempts int
	last     attemptResult
	changed  chan struct{} // closed and replaced after every attempt
	// lastWhy is the reason last audited as unresolved, so a retry that
	// waits for the same thing is not audited again.
	lastWhy string
}

// attemptResult is the outcome of one attempt.
type attemptResult struct {
	done    bool
	machine string // what the deletion waits for ("" for the hub itself)
	why     string // the reason, for the log
	status  string // the sidebar's text
}

// DeleteThread deletes a thread the caller owns. It answers ErrNotFound for
// a thread that does not exist, that the caller does not own, or that the
// hub no longer shows them; ErrForbidden (with the reason) when the marker
// was refused at its commit. Otherwise the deletion is under way: the
// outcome says whether it completed within this call or waits for
// something, in which case it carries on in the background. A repeated call
// for a thread already being deleted retries at once and answers the same
// way.
func (m *Manager) DeleteThread(ctx context.Context, caller agent.Caller, threadID string) (DeleteOutcome, error) {
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return DeleteOutcome{}, ErrNotFound
	}
	if err != nil {
		return DeleteOutcome{}, fmt.Errorf("threads: read thread: %w", err)
	}
	if !m.ownerOf(caller, t) {
		return DeleteOutcome{}, ErrNotFound
	}
	if t.DeletingAt == 0 {
		if err := m.markDeleting(ctx, caller, threadID); err != nil {
			return DeleteOutcome{}, err
		}
	}
	j, created, err := m.deletionJob(threadID)
	if err != nil {
		return DeleteOutcome{}, err
	}
	return j.await(ctx, created)
}

// ownerOf is the authority deletion needs: the caller is the thread's owner,
// not an agent using the owner's login, and the hub still shows them the
// thread.
func (m *Manager) ownerOf(c agent.Caller, t agent.Thread) bool {
	return c.Login != "" && c.AgentOf == "" && t.Owner == c.Login && m.visible(c, t)
}

// markDeleting commits the deleting marker of threadID with caller's
// authority, through the commit gate. Nothing else is changed before it: a
// refusal leaves the thread exactly as it was.
func (m *Manager) markDeleting(ctx context.Context, caller agent.Caller, threadID string) error {
	m.markMu.Lock()
	defer m.markMu.Unlock()
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	if !m.ownerOf(caller, t) {
		return ErrNotFound
	}
	if t.DeletingAt != 0 {
		return nil // marked by another request meanwhile
	}
	now := m.now()
	kind, text := agent.AttentionDeleting, textDeleting
	t.DeletingAt, t.Attention = now, agent.Attention{Kind: kind, Text: text}
	payload, err := marshal(t)
	if err != nil {
		return fmt.Errorf("threads: %w", err)
	}
	started := auditOf(caller, t, now, auditDelete, threadID)
	started.Outcome = outcomeStarted
	_, err = m.gatedCommit(ctx, threadID, store.Batch{
		ThreadPatch: &store.ThreadPatch{DeletingAt: &now, AttentionKind: &kind, AttentionText: &text},
		Events:      []agent.Event{{ThreadID: threadID, Kind: agent.EventThread, Payload: payload, At: now}},
		Audit:       []store.AuditEntry{started},
		// The caller was authorised under this policy version; a revocation
		// committed since refuses the marker (12 T7).
		ExpectPolicy: caller.Policy,
		// A caller holding person authority must commit before its session
		// ends.
		NotAfter: notAfterOf(caller, now),
	})
	switch {
	case err == nil:
		return nil
	case errors.Is(err, store.ErrExpired):
		return fmt.Errorf("%w: %s", ErrForbidden, msgExpired)
	case errors.Is(err, errCommitRefused):
		return fmt.Errorf("%w: %s", ErrForbidden, refusedMsg(err))
	case m.policyMoved(ctx, caller):
		return fmt.Errorf("%w: %s", ErrForbidden, msgPolicyMoved)
	}
	return fmt.Errorf("threads: mark %s deleting: %w", threadID, err)
}

// deletionJob returns the job carrying out the deletion of threadID, which
// must be marked, starting it if none runs (created).
func (m *Manager) deletionJob(threadID string) (j *deleteJob, created bool, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil, false, ErrClosed
	}
	if j, ok := m.deleting[threadID]; ok {
		return j, false, nil
	}
	j = &deleteJob{kick: make(chan struct{}, 1), done: make(chan struct{}), changed: make(chan struct{})}
	m.deleting[threadID] = j
	a := m.actors[threadID]
	delete(m.actors, threadID)
	m.wg.Add(1)
	go m.runDeletion(threadID, j, a)
	return j, true, nil
}

// await waits for the outcome of an attempt made after this call (one
// already running counts), or for the deletion to end. created: this call
// started the job, whose first attempt is the one to wait for.
func (j *deleteJob) await(ctx context.Context, created bool) (DeleteOutcome, error) {
	j.mu.Lock()
	n, ch := j.attempts, j.changed
	if created && n > 0 {
		// The first attempt, the one to wait for, has been published
		// already.
		r := j.last
		j.mu.Unlock()
		return DeleteOutcome{Done: r.done, Machine: r.machine, Status: r.status}, nil
	}
	j.mu.Unlock()
	if !created {
		// Retry now rather than after the backoff.
		select {
		case j.kick <- struct{}{}:
		default:
		}
	}
	for {
		select {
		case <-j.done:
			j.mu.Lock()
			r := j.last
			j.mu.Unlock()
			if r.done {
				return DeleteOutcome{Done: true}, nil
			}
			if r.status == "" {
				return DeleteOutcome{}, ErrClosed
			}
			return DeleteOutcome{Machine: r.machine, Status: r.status}, nil
		case <-ch:
			j.mu.Lock()
			if j.attempts > n {
				r := j.last
				j.mu.Unlock()
				return DeleteOutcome{Done: r.done, Machine: r.machine, Status: r.status}, nil
			}
			ch = j.changed
			j.mu.Unlock()
		case <-ctx.Done():
			return DeleteOutcome{}, ctx.Err()
		}
	}
}

func (j *deleteJob) publish(r attemptResult) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.attempts++
	j.last = r
	close(j.changed)
	j.changed = make(chan struct{})
}

// runDeletion carries the deletion of threadID through, retrying until it
// completes or the manager closes. a is the thread's actor, if one ran.
func (m *Manager) runDeletion(threadID string, j *deleteJob, a *actor) {
	defer m.wg.Done()
	completed := false
	defer func() {
		m.mu.Lock()
		if m.deleting[threadID] == j {
			delete(m.deleting, threadID)
		}
		m.mu.Unlock()
		close(j.done)
		if completed && m.cfg.Deleted != nil {
			m.cfg.Deleted(threadID)
		}
	}()
	if a != nil {
		// Its goroutine stores what it has applied, closes its link (the
		// agent keeps running) and ends its subscriptions.
		a.cancel()
		<-a.done
	}
	bumped := false
	for n := 1; ; n++ {
		r := m.deleteAttempt(threadID, j, &bumped)
		j.publish(r)
		if r.done {
			completed = true
			return
		}
		if m.ctx.Err() != nil {
			return
		}
		m.cfg.Logf("threads: deleting %s: waiting (attempt %d): %s", threadID, n, r.why)
		tm := m.cfg.NewTimer(m.cfg.DeleteBackoff(n))
		select {
		case <-tm.C():
		case <-j.kick:
			tm.Stop()
		case <-m.ctx.Done():
			tm.Stop()
			return
		}
	}
}

// progress is what the audit trail says of a deletion: who asked, the steps
// completed, and whether an operator asked to forget its runner.
type progress struct {
	by                                    store.AuditEntry
	exitConfirmed, stateRemoved, released bool
	forget, forgotten                     bool
}

func (m *Manager) progressOf(ctx context.Context, threadID string) (progress, error) {
	es, err := m.cfg.Store.ListAudit(ctx, store.AuditFilter{ThreadID: threadID})
	if err != nil {
		return progress{}, err
	}
	p := progress{by: store.AuditEntry{Actor: "papaya", Role: "hub", Action: auditDelete, ThreadID: threadID, Target: threadID}}
	for _, e := range es {
		switch {
		case e.Action == auditDelete && e.Outcome == outcomeStarted:
			p.by = e
		case e.Action == auditDeleteStep && e.Outcome == stepExitConfirmed:
			p.exitConfirmed = true
		case e.Action == auditDeleteStep && e.Outcome == stepStateRemoved:
			p.stateRemoved = true
		case e.Action == auditDeleteStep && e.Outcome == stepClaimReleased:
			p.released = true
		case e.Action == AuditDeleteForget && e.Outcome == OutcomeRequested:
			p.forget = true
		case e.Action == auditDeleteRunner && e.Outcome == outcomeForgotten:
			p.forgotten = true
		}
	}
	return p, nil
}

// audit records one transition of the deletion asked for by p.by.
func (m *Manager) audit(ctx context.Context, p progress, t agent.Thread, action, outcome string) error {
	e := store.AuditEntry{At: m.now(), Actor: p.by.Actor, Role: p.by.Role, Action: action, ThreadID: t.ID,
		Target: t.Machine, Outcome: outcome, Policy: p.by.Policy, Node: p.by.Node}
	if err := m.cfg.Store.AppendAudit(ctx, e); err != nil {
		return fmt.Errorf("threads: audit the deletion of %s: %w", t.ID, err)
	}
	return nil
}

// machineLabel is how a person knows the thread's machine.
func machineLabel(t agent.Thread) string {
	if t.MachineName != "" {
		return t.MachineName
	}
	return t.Machine
}

// deleteAttempt carries the deletion of threadID as far as the evidence
// allows. bumped says whether this job has stored its writer generation.
func (m *Manager) deleteAttempt(threadID string, j *deleteJob, bumped *bool) attemptResult {
	ctx, cancel := context.WithTimeout(m.ctx, deleteAttemptTimeout)
	defer cancel()
	hubWait := func(why string) attemptResult {
		return attemptResult{why: why, status: textDeletingRetry}
	}
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return attemptResult{done: true}
	}
	if err != nil {
		return hubWait("read the thread: " + err.Error())
	}
	if t.DeletingAt == 0 {
		return hubWait("the thread is not marked deleting") // never cleared: cannot happen
	}
	p, err := m.progressOf(ctx, threadID)
	if err != nil {
		return hubWait("read the audit trail: " + err.Error())
	}
	machine := machineLabel(t)
	wait := func(w machineWait) attemptResult {
		status := textDeletingWaitFor + machine
		if w.says != "" {
			status += ": " + w.says
		}
		r := attemptResult{machine: machine, why: w.why, status: status}
		m.unresolved(ctx, j, p, t, auditDeleteRunner, r)
		return r
	}
	hubWait = func(why string) attemptResult {
		r := attemptResult{why: why, status: textDeletingRetry}
		m.unresolved(ctx, j, p, t, auditDelete, r)
		return r
	}

	// A thread was launched exactly when a writer generation was stored
	// (actor.launch stores one before any runner start); whether a process
	// ever ran is what the hub recorded from the runner (ranAProcess).
	launched := t.AttachGen > 0
	switch {
	case !launched, p.stateRemoved:
	case p.forget:
		if !p.forgotten {
			if err := m.audit(ctx, p, t, auditDeleteRunner, outcomeForgotten); err != nil {
				return hubWait(err.Error())
			}
			m.cfg.Logf("threads: deleting %s: the operator forgot its runner on %s", threadID, machine)
		}
	default:
		if !*bumped {
			// The newest writer: the stop attaches with a generation stored
			// before it is used, as for every attach (actor.launch).
			gen := t.AttachGen + 1
			if _, err := m.cfg.Store.CommitBatch(ctx, threadID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}}); err != nil {
				return hubWait("store the writer generation: " + err.Error())
			}
			t.AttachGen, *bumped = gen, true
		}
		target := runner.Target{Host: t.Machine, User: t.SSHUser}
		if !p.exitConfirmed {
			if w := m.stopForDelete(ctx, p, t, target, ranAProcess(t)); w != nil {
				return wait(*w)
			}
			if err := m.audit(ctx, p, t, auditDeleteStep, stepExitConfirmed); err != nil {
				return hubWait(err.Error())
			}
		}
		if w := m.removeForDelete(ctx, t, target); w != nil {
			return wait(*w)
		}
		if err := m.audit(ctx, p, t, auditDeleteStep, stepStateRemoved); err != nil {
			return hubWait(err.Error())
		}
	}

	// The release and the removal from the store are one step against every
	// other deletion: of the owner's last threads on a machine, the last to
	// leave sees no other and releases.
	m.releaseMu.Lock()
	defer m.releaseMu.Unlock()
	if !p.released {
		if m.cfg.ReleaseThread != nil {
			if err := m.cfg.ReleaseThread(ctx, t); err != nil {
				return hubWait("release what the hub keeps for it: " + err.Error())
			}
		}
		if err := m.audit(ctx, p, t, auditDeleteStep, stepClaimReleased); err != nil {
			return hubWait(err.Error())
		}
	}
	// The records leave the store with the record of their end, in one
	// transaction: a failure of either leaves both undone, and the attempt
	// is retried.
	by := p.by
	by.At, by.Outcome = m.now(), "ok"
	if err := m.cfg.Store.DeleteThreadAudited(ctx, threadID, by); err != nil && !errors.Is(err, store.ErrNotFound) {
		return hubWait("delete its records: " + err.Error())
	}
	return attemptResult{done: true}
}

// unresolved records that the deletion waits (once per reason), as action
// (auditDeleteRunner for the machine, auditDelete for the hub itself), and
// shows the wait on the thread's row.
func (m *Manager) unresolved(ctx context.Context, j *deleteJob, p progress, t agent.Thread, action string, r attemptResult) {
	j.mu.Lock()
	again := j.lastWhy == r.why
	j.lastWhy = r.why
	j.mu.Unlock()
	if !again {
		m.cfg.Logf("threads: deleting %s: %s", t.ID, r.why)
		if err := m.audit(ctx, p, t, action, outcomeUnresolved); err != nil {
			m.cfg.Logf("%v", err)
		}
	}
	if t.Attention.Kind == agent.AttentionDeleting && t.Attention.Text == r.status {
		return
	}
	kind, text := agent.AttentionDeleting, r.status
	t.Attention = agent.Attention{Kind: kind, Text: text}
	payload, err := marshal(t)
	if err != nil {
		return
	}
	now := m.now()
	if _, err := m.cfg.Store.CommitBatch(ctx, t.ID, store.Batch{
		ThreadPatch: &store.ThreadPatch{AttentionKind: &kind, AttentionText: &text},
		Events:      []agent.Event{{ThreadID: t.ID, Kind: agent.EventThread, Payload: payload, At: now}},
	}); err != nil {
		m.cfg.Logf("threads: deleting %s: show the wait: %v", t.ID, err)
	}
}

// machineWait is why a deletion waits for its machine: why, for the log and
// the audit trail, and says, when set, what the person is told after
// "Deleting: waiting for <machine>: ".
type machineWait struct{ why, says string }

// What a person is told about a deletion that waits for its machine, beyond
// the plain wait.
const (
	saysNotInstalled  = "Papaya's runner is not installed there any more"
	saysStateUnknown  = "its runner state is gone from there while its agent may still run, so whether it stopped is unknown"
	saysUninspectable = "its runner state there could not be inspected"
)

// ranAProcess says whether the hub ever recorded a process of the thread
// from its runner: a runner log, a process, an applied sequence, or a native
// session opened. For such a thread, runner state found absent before a
// drain was recorded is not evidence that nothing runs.
func ranAProcess(t agent.Thread) bool {
	return t.RunnerLogID != "" || t.RunnerProc != "" || t.RunnerSeq > 0 || t.NativeOpened
}

// waitNotInstalled is the wait for a machine whose papaya-runner executable
// is missing and could not be reinstalled.
func waitNotInstalled(err error) *machineWait {
	return &machineWait{why: "papaya-runner is not installed there: " + err.Error(), says: saysNotInstalled}
}

// waitForEvidence classifies a runner answer that is not a confirmation:
// the executable missing, the state uninspectable, or (for a thread that ran
// a process and has no recorded drain) the state absent, which is unknown.
// nil for an absence that is confirmed (ran false) or any other error.
func waitForEvidence(err error, ran bool) (w *machineWait, absent bool) {
	switch {
	case errors.Is(err, runner.ErrRunnerMissing):
		return waitNotInstalled(err), false
	case errors.Is(err, runner.ErrUninspectable):
		return &machineWait{why: err.Error(), says: saysUninspectable}, false
	case errors.Is(err, runner.ErrNotFound) && ran:
		return &machineWait{why: "its runner state is absent although a process of it ran, and no drain was recorded", says: saysStateUnknown}, false
	case errors.Is(err, runner.ErrNotFound):
		return nil, true
	}
	return nil, false
}

// reinstallFor installs papaya-runner again on target through the normal
// path (runner.Client.EnsureBinary: idempotent, and safe with a runner still
// running from the old executable), after an answer that it is missing.
func (m *Manager) reinstallFor(ctx context.Context, t agent.Thread, target runner.Target) error {
	if _, err := m.cfg.Runners.EnsureBinary(ctx, target); err != nil {
		return err
	}
	m.cfg.Logf("threads: deleting %s: papaya-runner was missing on %s and is installed again", t.ID, machineLabel(t))
	return nil
}

// stopForDelete stops every agent process of the thread and returns why that
// could not be confirmed (nil when the runner confirms that nothing of the
// agent runs any more, its process group drained, or, for a thread that
// never ran a process, that it has no state on the machine at all). It
// attaches as the newest writer (t.AttachGen, stored already), asks the
// process hello reports to stop, gracefully and then forced once
// Config.StopConfirmTimeout has passed without the log's exit record for it,
// and then asks the runner for its own confirmation that the whole process
// group ended (runner.Client.Stop, forced if the graceful one is not
// confirmed). ran: a process of the thread is known to have run
// (ranAProcess).
func (m *Manager) stopForDelete(ctx context.Context, p progress, t agent.Thread, target runner.Target, ran bool) *machineWait {
	conn, err := m.cfg.Runners.Attach(ctx, target, t.ID, t.RunnerSeq, t.AttachGen)
	if errors.Is(err, runner.ErrRunnerMissing) {
		if ierr := m.reinstallFor(ctx, t, target); ierr != nil {
			return waitNotInstalled(fmt.Errorf("%w; installing it again failed: %v", err, ierr))
		}
		conn, err = m.cfg.Runners.Attach(ctx, target, t.ID, t.RunnerSeq, t.AttachGen)
	}
	if err != nil {
		if w, absent := waitForEvidence(err, ran); w != nil || absent {
			return w
		}
		return &machineWait{why: "its runner could not be reached: " + err.Error()}
	}
	hello := conn.Hello()
	if agentRunning(hello) {
		if err := m.audit(ctx, p, t, auditDeleteStep, stepStopRequested); err != nil {
			conn.Close()
			return &machineWait{why: err.Error()}
		}
		why := m.stopProc(ctx, conn, hello.Proc)
		conn.Close()
		if why != "" {
			return &machineWait{why: why}
		}
	} else {
		conn.Close()
	}
	// The exit record says the process ended, not that its descendants did:
	// the runner's stop answers stopped only once the group has drained.
	for _, force := range []bool{false, true} {
		err = m.cfg.Runners.Stop(ctx, target, t.ID, force)
		if err == nil {
			return nil
		}
		if w, absent := waitForEvidence(err, ran); w != nil || absent {
			return w
		}
		if !force {
			m.cfg.Logf("threads: deleting %s: the runner did not confirm the group drained (%v); forcing", t.ID, err)
		}
	}
	return &machineWait{why: "the runner could not confirm that every process of the agent ended: " + err.Error()}
}

// stopProc asks process proc to stop on conn, gracefully and then forced,
// and returns "" once the log's exit record of proc was read, or once the
// runner answers that proc is not its current process; otherwise why not.
func (m *Manager) stopProc(ctx context.Context, conn runner.Conn, proc string) string {
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- waitExit(rctx, conn, proc) }()
	for _, force := range []bool{false, true} {
		if err := conn.Stop(ctx, proc, force); err != nil {
			if errors.Is(err, runner.ErrStaleProcess) {
				// Not the runner's current process; whether its group drained
				// is the runner's stop confirmation to say.
				return ""
			}
			return "its agent process could not be stopped: " + err.Error()
		}
		tm := m.cfg.NewTimer(m.cfg.StopConfirmTimeout)
		select {
		case err := <-exited:
			tm.Stop()
			if err != nil {
				return "its agent process could not be confirmed stopped: " + err.Error()
			}
			return ""
		case <-tm.C():
		case <-ctx.Done():
			tm.Stop()
			return "its agent process could not be confirmed stopped: " + ctx.Err().Error()
		}
	}
	return "its agent process did not end after a forced stop"
}

// removeForDelete has papaya-runner remove the thread's state from the
// machine, once the drain is recorded, and returns why the removal could not
// be confirmed (nil once the runner answered that it removed the directory,
// or that it is absent: after a confirmed drain absence is accepted).
// Nothing is removed without the runner: a missing executable is installed
// again first, and while that fails the deletion waits.
func (m *Manager) removeForDelete(ctx context.Context, t agent.Thread, target runner.Target) *machineWait {
	err := m.cfg.Runners.RemoveState(ctx, target, t.ID)
	if errors.Is(err, runner.ErrRunnerMissing) || (err != nil && strings.Contains(err.Error(), `unknown subcommand "remove"`)) {
		// Missing, or a papaya-runner older than its remove subcommand:
		// the normal install path puts the hub's own version there.
		if ierr := m.reinstallFor(ctx, t, target); ierr != nil {
			return waitNotInstalled(fmt.Errorf("%w; installing it again failed: %v", err, ierr))
		}
		err = m.cfg.Runners.RemoveState(ctx, target, t.ID)
	}
	switch {
	case err == nil, errors.Is(err, runner.ErrNotFound):
		return nil
	case errors.Is(err, runner.ErrRunnerMissing):
		return waitNotInstalled(err)
	case errors.Is(err, runner.ErrUninspectable):
		return &machineWait{why: err.Error(), says: saysUninspectable}
	}
	return &machineWait{why: "its runner state could not be removed: " + err.Error()}
}

// waitExit reads conn until the log's exit record of proc.
func waitExit(ctx context.Context, conn runner.Conn, proc string) error {
	for {
		f, err := conn.Next(ctx)
		if err != nil {
			return err
		}
		if f.Kind != "line" || f.Src != runner.SrcRunner {
			continue
		}
		var ev runner.Event
		if json.Unmarshal(f.Line, &ev) == nil && ev.Event == runner.EventExit && ev.Proc == proc {
			return nil
		}
	}
}

// resumeDeletions carries on, in the background, the deletions a previous
// hub left under way.
func (m *Manager) resumeDeletions(ts []agent.Thread) {
	for _, t := range ts {
		if t.DeletingAt == 0 {
			continue
		}
		if _, _, err := m.deletionJob(t.ID); err != nil {
			return
		}
	}
}
