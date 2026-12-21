package threads

import (
	"fmt"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// What the agents noted, and the goal, reach the model that takes over;
// only the chat's own agent writes the notes.
func TestChatStateReachesTheNextModel(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	h.send(th.ID, "one")
	h.waitIdle(th.ID, 1)
	goal := "SHIP-THE-SHOP"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Goal: &agent.GoalEdit{Text: &goal}})
	notes := "Decided: PRICES-IN-PESOS"
	set := agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Notes: &notes}
	if ack := h.do(alice, set); ack.OK || ack.Code != CodeForbidden {
		t.Fatal("a page wrote the agents' notes")
	}
	other := alice
	other.AgentOf = "t-other"
	if ack := h.do(other, set); ack.OK || ack.Code != CodeForbidden {
		t.Fatal("another chat wrote the notes")
	}
	own := alice
	own.AgentOf = th.ID
	h.mustDo(own, set)
	long := strings.Repeat("x", agent.MaxChatNotes+1)
	if ack := h.do(own, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Notes: &long}); ack.OK {
		t.Fatal("notes past the limit")
	}
	if got := h.thread(th.ID); got.Notes != notes || got.NotesTo != 1 {
		t.Fatalf("notes %q to %d", got.Notes, got.NotesTo)
	}
	chooseAgent(h, th.ID, kindOther, "")
	closeOld(t, h, th.ID, 1)
	h.send(th.ID, "two")
	h.waitIdle(th.ID, 2)
	turn := userLines(h, th.ID)[1]
	if !strings.Contains(turn, "SHIP-THE-SHOP") || !strings.Contains(turn, "PRICES-IN-PESOS") || strings.Index(turn, "PRICES-IN-PESOS") > strings.Index(turn, "Papaya context handoff") {
		t.Fatalf("the state comes first:\n%s", turn)
	}
}

func TestNotesReminder(t *testing.T) {
	h := switchHarness(t)
	th := h.create(openingAgent(nil))
	for i := 1; i <= NotesEvery+1; i++ {
		h.send(th.ID, fmt.Sprint("m", i))
		h.waitIdle(th.ID, i)
	}
	for i, l := range userLines(h, th.ID) {
		if got := strings.Contains(l, "housekeeping reminder"); got != (i+1 == NotesEvery) {
			t.Errorf("message %d: reminder %v", i+1, got)
		}
	}
	if NotesDue(agent.Thread{Conductor: true}, NotesEvery) || NotesDue(agent.Thread{NotesTo: 5}, NotesEvery) || !NotesDue(agent.Thread{NotesTo: 5}, NotesEvery+5) {
		t.Error("due at the wrong time")
	}
}
