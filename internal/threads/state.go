package threads

// The chat's state (Alex, 2026-12-21: a chat that does not depend on its
// model): what any model needs first, in a few lines, whoever answered
// before. Papaya fills in what it knows itself (the goal, the person's
// answers, the open steps, the files changed: handoff.State); the agents keep
// the rest as notes with the chat_state tool (Thread.Notes). A handoff begins
// with it.

import (
	"github.com/martoast/papaya/internal/agent"
	ho "github.com/martoast/papaya/internal/threads/handoff"
)

const (
	// NotesEvery is how many runs without new notes bring a reminder.
	NotesEvery = 20
	// stateRuns is how many of the newest runs the state is read from.
	stateRuns = 60

	notesReminder = "[Papaya: a housekeeping reminder, not from the person: this chat's notes are out of date. " +
		"When you are done with the message below, refresh them with your chat_state tool (decisions, rules the person set, what is open), so another model could take over. Do not mention this.]"
)

// NotesDue reports whether run ordinal reminds the agent of the chat's
// notes. The Conductor keeps a ledger instead.
func NotesDue(t agent.Thread, ordinal int) bool {
	behind := ordinal - t.NotesTo
	return !t.Conductor && behind > 0 && behind%NotesEvery == 0
}

// chatState is the state a handoff for the run after ordinal past begins with.
func (b *batch) chatState(past int) (string, error) {
	ordinal := map[string]int{}
	for _, r := range b.runs {
		if r.Ordinal > past-stateRuns && r.Status != agent.RunQueued {
			ordinal[r.ID] = r.Ordinal
		}
	}
	items, err := b.coveredItems(ordinal)
	if err != nil {
		return "", err
	}
	return ho.State(b.t, items, past), nil
}
