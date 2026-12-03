package threads

// Deleting a thread (DELETE /api/threads/{id}).
//
// Every step is safe to repeat, and the first is durable, so a hub that stops
// in the middle completes the deletion at its next start (Resume):
//
//  1. The thread is marked deleting (agent.Thread.DeletingAt), with the
//     writer generation the steps below attach with and an audit entry of
//     who asked. Its actor, if one runs, is ended first, which ends its
//     subscriptions; from the mark on the manager starts no actor for it, so
//     it takes no command and no subscription (not found).
//  2. Its agent process, if one runs, is stopped, named by its process
//     instance: gracefully, then forced once Config.StopConfirmTimeout has
//     passed without its exit record. A runner that cannot be reached, or a
//     process that does not end, does not block the deletion: it is recorded
//     in the audit trail as unresolved.
//  3. The runner's state for the thread is removed from the machine
//     (runner.Client.RemoveState, which removes the thread's attachments
//     directory there too), on the same terms; then the hub's stored
//     attachments of the thread, records and files
//     (Config.RemoveAttachments), on the same terms.
//  4. The hub releases what it keeps for the thread (Config.ReleaseThread:
//     its machine-account claim when no other thread needs it). A failure
//     here stops the deletion before anything is lost: the thread stays
//     marked, and a repeat or the next start goes on from step 2.
//  5. The thread and everything keyed to it go from the store
//     (store.Store.DeleteThread); an audit entry records that it was done.
//
// Files the agent wrote in the thread's folder are never touched.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
)

// Audit actions of a deletion.
const (
	auditDelete       = "thread.delete"
	auditDeleteRunner = "thread.delete.runner"
	outcomeStarted    = "started"
	outcomeUnresolved = "unresolved"
)

// DeleteThread deletes a thread the caller may see, stopping its agent
// first (the steps at the top of this file). It returns once the thread is
// gone from the store; a thread the caller may not see, or that does not
// exist, is ErrNotFound. A deletion already under way (from another request,
// or resumed at start) is waited for, and then answers ErrNotFound too.
func (m *Manager) DeleteThread(ctx context.Context, caller agent.Caller, threadID string) error {
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	if !m.visible(caller, t) {
		return ErrNotFound
	}
	// Once begun, a deletion is carried through even if the caller goes
	// away; only the manager closing ends it, and the next start resumes it.
	dctx, cancel := context.WithCancel(m.ctx)
	defer cancel()
	return m.deleteThread(dctx, threadID, auditOf(caller, t, m.now(), auditDelete, threadID))
}

// deleteThread runs the deletion of threadID, asked for by the audit entry
// by; a resumed deletion has no asker of its own.
func (m *Manager) deleteThread(ctx context.Context, threadID string, by store.AuditEntry) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return ErrClosed
	}
	if wait, ok := m.deleting[threadID]; ok {
		m.mu.Unlock()
		select {
		case <-wait:
			return ErrNotFound
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan struct{})
	m.deleting[threadID] = done
	a := m.actors[threadID]
	delete(m.actors, threadID)
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		delete(m.deleting, threadID)
		m.mu.Unlock()
		close(done)
	}()
	if a != nil {
		// Its goroutine stores what it has applied, closes its link (the
		// agent keeps running) and ends its subscriptions.
		a.cancel()
		<-a.done
	}

	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	now := m.now()
	gen := t.AttachGen + 1
	patch := &store.ThreadPatch{AttachGen: &gen}
	var audit []store.AuditEntry
	if t.DeletingAt == 0 {
		patch.DeletingAt = &now
		by.Outcome = outcomeStarted
		audit = append(audit, by)
	}
	// The writer generation is stored before it is used, as for every
	// attach (actor.launch).
	if _, err := m.cfg.Store.CommitBatch(ctx, threadID, store.Batch{ThreadPatch: patch, Audit: audit}); err != nil {
		return fmt.Errorf("threads: mark %s deleting: %w", threadID, err)
	}
	t.AttachGen = gen
	if t.DeletingAt == 0 {
		t.DeletingAt = now
	}

	target := runner.Target{Host: t.Machine, User: t.SSHUser}
	var unresolved []string
	if why := m.stopForDelete(ctx, t, target); why != "" {
		unresolved = append(unresolved, why)
	}
	if err := m.cfg.Runners.RemoveState(ctx, target, threadID); err != nil && !errors.Is(err, runner.ErrNotFound) {
		unresolved = append(unresolved, "its runner state could not be removed: "+err.Error())
	}
	if m.cfg.RemoveAttachments != nil {
		if err := m.cfg.RemoveAttachments(ctx, threadID); err != nil {
			unresolved = append(unresolved, "its attachments on the hub could not all be removed: "+err.Error())
		}
	}
	for _, why := range unresolved {
		m.cfg.Logf("threads: deleting %s: %s", threadID, why)
		e := store.AuditEntry{At: m.now(), Actor: by.Actor, Role: by.Role, Action: auditDeleteRunner, ThreadID: threadID,
			Target: t.Machine, Outcome: outcomeUnresolved, Policy: by.Policy, Node: by.Node}
		if err := m.cfg.Store.AppendAudit(ctx, e); err != nil {
			return fmt.Errorf("threads: audit the deletion of %s: %w", threadID, err)
		}
	}
	if m.cfg.ReleaseThread != nil {
		if err := m.cfg.ReleaseThread(ctx, t); err != nil {
			return fmt.Errorf("threads: release what the hub keeps for %s: %w", threadID, err)
		}
	}
	if err := m.cfg.Store.DeleteThread(ctx, threadID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return fmt.Errorf("threads: delete %s: %w", threadID, err)
	}
	by.At, by.Outcome = m.now(), "ok"
	if err := m.cfg.Store.AppendAudit(ctx, by); err != nil {
		// The thread is gone; only the record of its end is missing.
		m.cfg.Logf("threads: audit the deletion of %s: %v", threadID, err)
	}
	return nil
}

// stopForDelete stops the thread's agent process, if one runs, and returns
// why it could not be confirmed stopped ("" when nothing runs any more). It
// attaches as the newest writer (t.AttachGen, stored already), names the
// process hello reports, asks for a graceful stop, and forces it once
// Config.StopConfirmTimeout has passed without the log's exit record for it.
func (m *Manager) stopForDelete(ctx context.Context, t agent.Thread, target runner.Target) string {
	conn, err := m.cfg.Runners.Attach(ctx, target, t.ID, t.RunnerSeq, t.AttachGen)
	if errors.Is(err, runner.ErrNotFound) {
		return ""
	}
	if err != nil {
		return "its runner could not be reached: " + err.Error()
	}
	defer conn.Close()
	hello := conn.Hello()
	if !agentRunning(hello) {
		return ""
	}
	proc := hello.Proc
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	exited := make(chan error, 1)
	go func() { exited <- waitExit(rctx, conn, proc) }()
	for _, force := range []bool{false, true} {
		if err := conn.Stop(ctx, proc, force); err != nil {
			if errors.Is(err, runner.ErrStaleProcess) {
				return "" // that process is no longer the running one: it ended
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

// resumeDeletions completes, in the background, the deletions a previous
// hub left under way.
func (m *Manager) resumeDeletions(ts []agent.Thread) {
	for _, t := range ts {
		if t.DeletingAt == 0 {
			continue
		}
		id := t.ID
		m.wg.Add(1)
		go func() {
			defer m.wg.Done()
			by := store.AuditEntry{At: m.now(), Actor: "papaya", Role: "hub", Action: auditDelete, ThreadID: id, Target: id}
			if err := m.deleteThread(m.ctx, id, by); err != nil && !errors.Is(err, ErrNotFound) && m.ctx.Err() == nil {
				m.cfg.Logf("threads: complete the deletion of %s: %v", id, err)
			}
		}()
	}
}
