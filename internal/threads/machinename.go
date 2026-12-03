package threads

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// MachineState is what the hub knows about a thread's machine now
// (Config.Machine).
type MachineState struct {
	// Name is the display name the hub has configured for the machine; ""
	// when it has none now (the thread then keeps the name it last had).
	Name string
	// Quarantined: the machine's identity could not be confirmed, or it
	// answers as another machine than the one verified; no work reaches it.
	Quarantined bool
}

// applyMachine is t as the hub's state of its machine makes it: the name
// when there is one, and the quarantine's attention set while it holds and
// cleared once it no longer does. Quarantine goes over any other attention
// (batch.attend), which it replaces.
func applyMachine(t agent.Thread, st MachineState) agent.Thread {
	if st.Name != "" {
		t.MachineName = st.Name
	}
	switch {
	case st.Quarantined:
		t.Attention = agent.Attention{Kind: agent.AttentionQuarantined, Text: msgQuarantined(cmp.Or(t.MachineName, "This machine"))}
	case t.Attention.Kind == agent.AttentionQuarantined:
		t.Attention = agent.Attention{}
	}
	return t
}

func msgQuarantined(name string) string {
	return name + " could not be confirmed as the machine Papaya verified, so nothing is sent to it; an admin can check it under Machines."
}

// RefreshMachines brings every thread's machine name
// (agent.Thread.MachineName) and quarantine attention in line with what
// Config.Machine says of its machine now. The hub calls it after each pass
// that verifies its machines, which follows every change of the machine
// list (a rename is one) and every quarantine. Each change is one thread
// event, so an open sidebar follows it; a new name alone does not move the
// thread in the sidebar (threadTouched).
func (m *Manager) RefreshMachines(ctx context.Context) error {
	if m.cfg.Machine == nil {
		return nil
	}
	ts, err := m.cfg.Store.ListThreads(ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	if err != nil {
		return fmt.Errorf("threads: list threads: %w", err)
	}
	var errs []error
	for _, t := range ts {
		st := m.cfg.Machine(t.Machine)
		if applyMachine(t, st) == t {
			continue
		}
		if err := m.setMachine(ctx, t.ID, st); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// setMachine applies the state of one thread's machine: through its actor
// when one runs it, so the actor's copy of the thread stays the stored one,
// and otherwise here, holding m.mu, so no actor can start for the thread
// until the change is committed (an actor reads the thread again as it
// starts: actor.load). An actor that ends while it is asked is asked again.
func (m *Manager) setMachine(ctx context.Context, threadID string, st MachineState) error {
	for attempt := 0; attempt < 3; attempt++ {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrClosed
		}
		a, ok := m.actors[threadID]
		if !ok {
			err := m.commitMachine(ctx, threadID, st)
			m.mu.Unlock()
			return err
		}
		m.mu.Unlock()
		reply := make(chan error, 1)
		select {
		case a.machines <- machineMsg{st: st, reply: reply}:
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
	return fmt.Errorf("threads: %s is restarting; its machine is refreshed next time", threadID)
}

// commitMachine stores and announces the state of a thread's machine, for a
// thread no actor runs. The caller holds m.mu.
func (m *Manager) commitMachine(ctx context.Context, threadID string, st MachineState) error {
	old, err := m.cfg.Store.GetThread(ctx, threadID)
	if errors.Is(err, store.ErrNotFound) {
		return nil // deleted meanwhile
	}
	if err != nil {
		return fmt.Errorf("threads: read thread: %w", err)
	}
	t := applyMachine(old, st)
	if t == old {
		return nil
	}
	patch := diffPatch(old, t)
	if threadTouched(old, t) {
		t.UpdatedAt = m.now()
		patch.UpdatedAt = t.UpdatedAt
	}
	payload, err := marshal(t)
	if err != nil {
		return err
	}
	_, err = m.cfg.Store.CommitBatch(ctx, threadID, store.Batch{
		ThreadPatch: patch,
		Events:      []agent.Event{{ThreadID: threadID, Kind: agent.EventThread, Payload: payload, At: m.now()}},
	})
	if err != nil {
		return fmt.Errorf("threads: store the machine of %s: %w", threadID, err)
	}
	return nil
}

// setMachine is the actor's side of Manager.setMachine.
func (a *actor) setMachine(st MachineState) error {
	if a.broken != nil {
		return fmt.Errorf("threads: %s is stopped: %w", a.id, a.broken)
	}
	b := a.newBatch()
	b.keepStatus = true
	b.t = applyMachine(b.t, st)
	if b.t == a.thread {
		return nil
	}
	if err := a.commit(b); err != nil {
		a.fail(err)
		return fmt.Errorf("threads: store the machine of %s: %w", a.id, err)
	}
	return nil
}
