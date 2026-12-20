package threads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/martoast/papaya/internal/agent"
)

// Media an agent shares (papaya-share): the hub has stored the file
// (Config.StoreMedia's directory) and the thread's actor adds the item that
// shows it, after everything the agent has produced so far.

type mediaMsg struct {
	m agent.Media
	// away, when set, is an away answer to post instead (PostAway).
	away   *agent.AwayAnswer
	itemID string
	reply  chan error
}

// ErrNoProcess refuses media from a thread whose agent is not running.
var ErrNoProcess = errors.New("threads: the agent of this chat is not running")

// PostMedia adds a media item showing m to thread threadID, under the
// thread's current run, and returns the item's id. The thread must have a
// live process: only its running agent shares.
func (m *Manager) PostMedia(ctx context.Context, threadID string, md agent.Media) (string, error) {
	itemID := "media:" + md.File.ID
	for attempt := 0; attempt < 3; attempt++ {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return "", ErrClosed
		}
		a, ok := m.actors[threadID]
		m.mu.Unlock()
		if !ok {
			return "", ErrNoProcess
		}
		reply := make(chan error, 1)
		select {
		case a.media <- mediaMsg{m: md, itemID: itemID, reply: reply}:
		case <-a.done:
			continue
		case <-ctx.Done():
			return "", ctx.Err()
		}
		select {
		case err := <-reply:
			return itemID, err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return "", fmt.Errorf("threads: %s is restarting; share the file again", threadID)
}

func (a *actor) postMedia(mm mediaMsg) error {
	if mm.away != nil {
		return a.postAway(mm)
	}
	if a.proc == "" {
		return ErrNoProcess
	}
	payload, err := json.Marshal(mm.m)
	if err != nil {
		return err
	}
	b := a.newBatch()
	b.putItem(agent.Item{
		ID: mm.itemID, ThreadID: a.id, RunID: b.t.ActiveRunID, Pos: b.managerPos(), Type: agent.ItemMedia, Status: agent.ItemCompleted,
		Payload: payload, StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
	})
	if err := a.commit(b); err != nil {
		a.fail(err)
		return err
	}
	return nil
}

// awayNoteMax bounds what the agent is told of away answers at its next turn.
const awayNoteMax = 16 << 10

// PostAway adds an away answer (agent.AwayAnswer, P2) to the thread's
// timeline, and keeps it for the agent's next turn. No process is needed.
func (m *Manager) PostAway(ctx context.Context, threadID, itemID string, aw agent.AwayAnswer) error {
	for attempt := 0; attempt < 3; attempt++ {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return ErrClosed
		}
		a, ok := m.actors[threadID]
		m.mu.Unlock()
		if !ok {
			t, err := m.cfg.Store.GetThread(ctx, threadID)
			if err != nil {
				return err
			}
			if a, err = m.actorFor(t); err != nil {
				return err
			}
		}
		reply := make(chan error, 1)
		select {
		case a.media <- mediaMsg{away: &aw, itemID: itemID, reply: reply}:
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
	return fmt.Errorf("threads: %s is restarting; try again", threadID)
}

func (a *actor) postAway(mm mediaMsg) error {
	payload, err := json.Marshal(mm.away)
	if err != nil {
		return err
	}
	b := a.newBatch()
	b.putItem(agent.Item{
		ID: mm.itemID, ThreadID: a.id, Pos: b.managerPos(), Type: agent.ItemAway, Status: agent.ItemCompleted,
		Payload: payload, StartedAt: b.now, CompletedAt: b.now, UpdatedAt: b.now,
	})
	// Quoted whole (as a linked sender's words are, peer.go): nothing in
	// them can close this note or read as one of Papaya's own headers.
	note := fmt.Sprintf("%q on the linked Papaya %q asked, and their own model (%q) answered on their Papaya, with no access to this machine; question %q; answer %q.",
		mm.away.From, mm.away.Hub, mm.away.Model, mm.away.Question, mm.away.Answer)
	b.t.AwayNote = trimAwayNote(b.t.AwayNote + note + "\n\n")
	if err := a.commit(b); err != nil {
		a.fail(err)
		return err
	}
	return nil
}

// trimAwayNote keeps the newest awayNoteMax bytes of the note.
func trimAwayNote(s string) string {
	if len(s) <= awayNoteMax {
		return s
	}
	return "…" + s[len(s)-awayNoteMax:]
}
