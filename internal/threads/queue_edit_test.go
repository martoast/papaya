package threads

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// ---- queue.edit: a queued message is removed or reworded ----

func userMessageOf(t *testing.T, h *harness, itemID string) agent.UserMessage {
	t.Helper()
	var um agent.UserMessage
	if err := json.Unmarshal(h.item(itemID).Payload, &um); err != nil {
		t.Fatal(err)
	}
	return um
}

// queueTwo starts a thread whose first turn stays open and queues two
// messages behind it.
func queueTwo(t *testing.T) (h *harness, th agent.Thread, first, second, third agent.Ack) {
	t.Helper()
	h = newHarness(t)
	th = h.create(holdingAgent(true, false))
	first = h.send(th.ID, "first")
	waitFor(t, "the first run running", func() bool { return h.runs(th.ID)[0].Status == agent.RunRunning })
	second = h.send(th.ID, "second")
	third = h.send(th.ID, "third")
	if got := h.thread(th.ID).QueuedCount; got != 2 {
		t.Fatalf("queued: %d", got)
	}
	return
}

// A removed message ends cancelled and marked removed, the queue closes up,
// and it is never written for the agent: the message behind it runs next.
func TestQueueEditRemove(t *testing.T) {
	h, th, first, second, third := queueTwo(t)
	ack := h.mustDo(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, RunID: second.RunID, Op: agent.QueueCancel})
	if ack.RunID != second.RunID || ack.ItemID != second.ItemID {
		t.Fatalf("ack: %+v", ack)
	}
	run, err := h.st.GetRun(bg, second.RunID)
	if err != nil || run.Status != agent.RunCancelled || run.QueuePos != 0 || run.CompletedAt == 0 {
		t.Fatalf("the removed run: %+v %v", run, err)
	}
	if it := h.item(second.ItemID); it.Status != agent.ItemCancelled {
		t.Fatalf("the removed item: %+v", it)
	}
	if um := userMessageOf(t, h, second.ItemID); !um.Removed || um.Text != "second" {
		t.Fatalf("the removed message: %+v", um)
	}
	if r, _ := h.st.GetRun(bg, third.RunID); r.Status != agent.RunQueued || r.QueuePos != 1 {
		t.Fatalf("the run behind it: %+v", r)
	}
	if got := h.thread(th.ID).QueuedCount; got != 1 {
		t.Fatalf("queued after the removal: %d", got)
	}

	// Removing it again, or changing it, finds it gone.
	for _, op := range []string{agent.QueueCancel, agent.QueueEdit} {
		if again := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: second.RunID, Op: op, NewText: "x"}); again.OK || again.Code != CodeConflict {
			t.Fatalf("%s of a removed message: %+v", op, again)
		}
	}

	endTurn(h, th.ID, msgOfItem(th.ID, first.ItemID))
	waitFor(t, "the third run running", func() bool {
		r, err := h.st.GetRun(bg, third.RunID)
		return err == nil && r.Status == agent.RunRunning
	})
	turn := msgOfItem(th.ID, second.ItemID)
	if _, ok := h.outboxByID(th.ID)[turn]; ok || loggedAt(h, th.ID, turn) != 0 || writeCalls(h, turn) != 0 {
		t.Fatal("the removed message was written for the agent")
	}
	if r, _ := h.st.GetRun(bg, second.RunID); r.Status != agent.RunCancelled {
		t.Fatalf("the removed run later: %+v", r)
	}
}

// New words replace the old in place: the same run, the same position, and
// the agent is sent the new words when the run starts.
func TestQueueEditWords(t *testing.T) {
	h, th, first, second, third := queueTwo(t)
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: second.RunID, Op: agent.QueueEdit, NewText: "second, reworded\n"})
	if um := userMessageOf(t, h, second.ItemID); um.Text != "second, reworded" || um.Removed || um.Intent != agent.IntentQueued {
		t.Fatalf("the edited message: %+v", um)
	}
	if r, _ := h.st.GetRun(bg, second.RunID); r.Status != agent.RunQueued || r.QueuePos != 1 {
		t.Fatalf("the edited run: %+v", r)
	}
	if r, _ := h.st.GetRun(bg, third.RunID); r.QueuePos != 2 {
		t.Fatalf("the run behind it: %+v", r)
	}
	// Nothing but blanks is refused; the message keeps its words.
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, RunID: second.RunID, Op: agent.QueueEdit, NewText: "  \n"}); ack.OK || ack.Code != CodeInvalid {
		t.Fatalf("an empty edit: %+v", ack)
	}

	endTurn(h, th.ID, msgOfItem(th.ID, first.ItemID))
	waitFor(t, "the second run running", func() bool {
		r, err := h.st.GetRun(bg, second.RunID)
		return err == nil && r.Status == agent.RunRunning
	})
	row := h.outboxByID(th.ID)[msgOfItem(th.ID, second.ItemID)]
	if !strings.Contains(string(row.Line), "second, reworded") || strings.Contains(string(row.Line), `"second"`) {
		t.Fatalf("the turn written for the agent: %s", row.Line)
	}
	// Once it runs it is no longer waiting.
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, RunID: second.RunID, Op: agent.QueueEdit, NewText: "late"}); ack.OK || ack.Code != CodeConflict {
		t.Fatalf("an edit of a running message: %+v", ack)
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, RunID: second.RunID, Op: agent.QueueCancel}); ack.OK || ack.Code != CodeConflict {
		t.Fatalf("a removal of a running message: %+v", ack)
	}
}

// The run starts under the authorisation it was queued with, so its words
// are changed only by that person holding the same rights: not from her
// worker machine, and not by anyone else. Either may still remove it.
func TestQueueEditWordsOnlyByItsSender(t *testing.T) {
	h, th, _, second, third := queueTwo(t)
	for name, c := range map[string]agent.Caller{"her worker machine": aliceWorker, "the admin": admin} {
		ack := h.do(c, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: second.RunID, Op: agent.QueueEdit, NewText: "theirs"})
		if ack.OK || ack.Code != CodeForbidden {
			t.Fatalf("an edit from %s: %+v", name, ack)
		}
	}
	if um := userMessageOf(t, h, second.ItemID); um.Text != "second" {
		t.Fatalf("the message after refused edits: %+v", um)
	}
	h.mustDo(aliceWorker, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: second.RunID, Op: agent.QueueCancel})
	h.mustDo(admin, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: third.RunID, Op: agent.QueueCancel})
	if got := h.thread(th.ID).QueuedCount; got != 0 {
		t.Fatalf("queued: %d", got)
	}
}

// Moving a queued message is named by the contract and not carried out; a
// run that does not exist is not found.
func TestQueueEditRefusals(t *testing.T) {
	h, th, _, second, _ := queueTwo(t)
	for _, op := range []string{agent.QueueReorder, agent.QueuePromote} {
		if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: second.RunID, Op: op}); ack.OK || ack.Code != CodeInvalid {
			t.Fatalf("%s: %+v", op, ack)
		}
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, RunID: "r-none", Op: agent.QueueCancel}); ack.OK || ack.Code != CodeNotFound {
		t.Fatalf("an unknown run: %+v", ack)
	}
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdQueueEdit, ThreadID: th.ID, RunID: "r-none", Op: agent.QueueCancel}); ack.OK || ack.Code != CodeNotFound {
		t.Fatalf("an unknown run in a thread: %+v", ack)
	}
}
