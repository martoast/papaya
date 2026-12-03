package threads

import (
	"context"
	"errors"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// RefreshMachineNames brings every thread's machine name
// (agent.Thread.MachineName) in line with what Config.MachineName gives for
// its machine now. The hub calls it after each pass that verifies its
// machines, which follows every change of the machine list (a rename is
// one). A thread whose machine has no name now keeps its last known one.
// Each change is one thread event, so an open sidebar follows it; it does not
// move the thread in the sidebar (threadTouched).
func (m *Manager) RefreshMachineNames(ctx context.Context) error {
	if m.cfg.MachineName == nil {
		return nil
	}
	ts, err := m.cfg.Store.ListThreads(ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	if err != nil {
		return fmt.Errorf("threads: list threads: %w", err)
	}
	var errs []error
	for _, t := range ts {
		name, ok := m.cfg.MachineName(t.Machine)
		if !ok || name == "" || name == t.MachineName {
			continue
		}
		if err := m.setMachineName(ctx, t.ID, name); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// setMachineName changes one thread's machine name: through its actor when
// one runs it, so the actor's copy of the thread stays the stored one, and
// otherwise here, holding m.mu, so no actor can start for the thread until
// the change is committed (an actor reads the thread again as it starts:
// actor.load). An actor that ends while it is asked is asked again.
func (m *Manager) setMachineName(ctx context.Context, threadID, name string) error {
	for attempt := 0; attempt < 3; attempt++ {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrClosed
		}
		a, ok := m.actors[threadID]
		if !ok {
			err := m.commitMachineName(ctx, threadID, name)
			m.mu.Unlock()
			return err
		}
		m.mu.Unlock()
		reply := make(chan error, 1)
		select {
		case a.names <- nameMsg{name: name, reply: reply}:
		case <-a.done:
			continue
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case err := <-reply:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return fmt.Errorf("threads: %s is restarting; its machine name is refreshed next time", threadID)
}

// commitMachineName stores a thread's new machine name and announces it, for
// a thread no actor runs. The caller holds m.mu.
func (m *Manager) commitMachineName(ctx context.Context, threadID, name string) error {
	t, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted meanwhile
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	if t.MachineName == name {
		return nil
	}
	t.MachineName = name
	payload, err := marshal(t)
	if err != nil {
		return err
	}
	_, err = m.cfg.Store.CommitBatch(ctx, threadID, store.Batch{
		ThreadPatch: &store.ThreadPatch{MachineName: &name},
		Events:      []agent.Event{{ThreadID: threadID, Kind: agent.EventThread, Payload: payload, At: m.now()}},
	})
	if err != nil {
		return fmt.Errorf("threads: store the machine name of %s: %w", threadID, err)
	}
	return nil
}

// setMachineName is the actor's side of Manager.setMachineName.
func (a *actor) setMachineName(name string) error {
	if a.broken != nil {
		return fmt.Errorf("threads: %s is stopped: %w", a.id, a.broken)
	}
	if a.thread.MachineName == name {
		return nil
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t.MachineName = name
	if err := a.commit(b); err != nil {
		a.fail(err)
		return fmt.Errorf("threads: store the machine name of %s: %w", a.id, err)
	}
	return nil
}
