//go:build linux

package chatflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// The outcome the recordings end with, as the adapter's golden files have it.
const (
	plainFinalText = "It printed 3 entries: `a.txt`, `b.txt`, and `c.md`."
	denyFeedback   = "Denied by the test: do not retry, just say it was denied."
)

// golden reads the adapter's expected items for a recording.
func golden(t *testing.T, name string) []agent.Item {
	t.Helper()
	b, err := os.ReadFile(recording(name))
	require.NoError(t, err)
	var g struct {
		Items []agent.Item `json:"items"`
	}
	require.NoError(t, json.Unmarshal(b, &g))
	return g.Items
}

// shape is an item's type and status, the part of an item that does not
// depend on the ids and sequence numbers of one particular run.
func shape(items []agent.Item) []string {
	out := make([]string, 0, len(items))
	for _, it := range items {
		out = append(out, it.Type+"/"+string(it.Status))
	}
	return out
}

// 0. The first message to a machine the hub has never used. The runner binary
// is not there yet, so the manager must install it (runner.Client.EnsureBinary)
// before the agent can start.
func TestFirstMessageOnFreshMachine(t *testing.T) {
	e := newEnv(t, onFreshMachine())
	e.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, _ := e.sendOK(th.ID, "Run ls and tell me how many entries it printed.")
	bin := filepath.Join(e.dir, "bin", "papaya-runner")
	e.eventually("the manager to install papaya-runner on the machine", func() (bool, string) {
		_, err := os.Stat(bin)
		return err == nil, fmt.Sprintf("%v; %d launch specs made, runner log has %d lines (the manager attaches first, "+
			"and only a runner.ErrNotFound from Attach leads it to EnsureBinary and Start: internal/threads/actor.go dial)",
			err, len(e.adapter.specs()), len(e.runnerLog(th.ID)))
	})
	run := e.waitRunEnded(rec, runID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
}

// 1. A plain turn, end to end: the message goes from Do through the outbox,
// the runner client and the runner to the agent, and the agent's recorded
// answer comes back through the log, the adapter and the store to the
// subscriber.
func TestPlainTurnEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, msgID := e.sendOK(th.ID, "Run ls and tell me how many entries it printed.")
	run := e.waitRunEnded(rec, runID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
	v := rec.view()

	// The person's message, as the subscriber saw it.
	user, ok := v.items[th.ID+"/user:"+msgID]
	require.True(t, ok, "the subscriber never saw the user message")
	require.Equal(t, agent.ItemUserMessage, user.Type)
	require.Equal(t, runID, user.RunID)
	require.Equal(t, "Run ls and tell me how many entries it printed.", mustPayload[agent.UserMessage](t, user).Text)

	// Streamed text, then the final assistant item it became.
	var final agent.Item
	for _, it := range v.items {
		if it.Type == agent.ItemAssistantMessage {
			final = it
		}
	}
	require.NotEmpty(t, final.ID, "no assistant item")
	require.Equal(t, agent.ItemCompleted, final.Status)
	msg := mustPayload[agent.AssistantMessage](t, final)
	require.Equal(t, plainFinalText, msg.Text)
	require.True(t, msg.Final, "the closing answer is not marked final")
	var streamed []string
	for _, s := range v.streams {
		if s.ItemID == final.ID {
			streamed = append(streamed, s.Text)
		}
	}
	require.NotEmpty(t, streamed, "no thread.stream frame for the assistant text")
	for _, s := range streamed {
		require.Truef(t, strings.HasPrefix(plainFinalText, s), "streamed text %q is not a prefix of the final text", s)
	}

	// The event order a browser sees: the message, the agent's items, the
	// run's end.
	seqOf := func(match func(kind string, p json.RawMessage) bool) int64 {
		for _, ev := range v.events {
			if match(ev.Event.Kind, ev.Event.Payload) {
				return ev.Seq
			}
		}
		return 0
	}
	userSeq := seqOf(func(k string, p json.RawMessage) bool {
		return k == agent.EventItem && bytes.Contains(p, []byte(`"id":"`+th.ID+"/user:"+msgID+`"`))
	})
	finalSeq := seqOf(func(k string, p json.RawMessage) bool {
		return k == agent.EventItem && bytes.Contains(p, []byte(`"id":"`+final.ID+`"`))
	})
	endSeq := seqOf(func(k string, p json.RawMessage) bool {
		return k == agent.EventRun && bytes.Contains(p, []byte(`"status":"completed"`))
	})
	require.Truef(t, userSeq > 0 && userSeq < finalSeq && finalSeq < endSeq,
		"event order: user message %d, final answer %d, run end %d", userSeq, finalSeq, endSeq)
	require.Equal(t, shape(golden(t, "01-plain-tool.golden.json")), shape(agentItems(e.allItems(th.ID))))

	// The store: the message's outbox row is sent, at the sequence the runner
	// logged it under.
	row, ok := e.outboxRow(th.ID, msgID)
	require.True(t, ok, "no outbox row for the message")
	require.Equal(t, store.OutboxSent, row.State)
	require.Positive(t, row.SentSeq)
	lines := e.runnerLog(th.ID)
	logged := hubLines(lines, msgID)
	require.Len(t, logged, 1, "the message must be logged exactly once")
	require.Equal(t, row.SentSeq, logged[0].Seq)
	require.Greater(t, writtenSeq(lines, msgID), row.SentSeq, "no written record after the logged message")
	for _, r := range e.outbox(th.ID) {
		require.Equalf(t, store.OutboxSent, r.State, "outbox row %s (%s)", r.ID, r.Kind)
	}
}

// 2. Causal order: the hub's written record of the user message comes before
// any agent output it caused, and the written record of the approval before
// the tool result that follows it. Checked on runner sequence numbers (the
// log's, and those stored as item positions and outbox sequences), never on
// arrival times.
func TestCausalOrder(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	th := e.createThread()
	rec := e.subscribe(th.ID)

	runID, msgID := e.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := e.waitPendingRequest(rec, runID)
	ack := e.respond(robin, req.ID, agent.DecideAllow, "")
	require.Truef(t, ack.OK, "allow refused: %+v", ack)
	run := e.waitRunEnded(rec, runID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	lines := e.runnerLog(th.ID)
	pos := func(it agent.Item) int64 { return it.Pos / 100 } // the runner line the item came from
	items := agentItems(e.allItems(th.ID))
	require.Equal(t, shape(golden(t, "02-approve.golden.json")), shape(items))

	// The user message.
	turn, ok := e.outboxRow(th.ID, msgID)
	require.True(t, ok)
	require.Equal(t, store.OutboxSent, turn.State)
	wTurn := writtenSeq(lines, msgID)
	require.Greater(t, wTurn, turn.SentSeq, "the written record follows the logged line")
	for _, it := range items {
		require.Greaterf(t, pos(it), wTurn, "item %s (line %d) precedes the written record of the message it answers (line %d)", it.ID, pos(it), wTurn)
	}
	for _, l := range lines {
		if l.Src == runner.SrcAgent && bytes.Contains(l.Line, []byte(msgID)) {
			require.Greaterf(t, l.Seq, wTurn, "agent line %d names the message before its written record (line %d)", l.Seq, wTurn)
		}
	}

	// The approval.
	respID := "resp:" + req.ID
	resp, ok := e.outboxRow(th.ID, respID)
	require.True(t, ok, "no outbox row for the answer")
	require.Equal(t, store.OutboxSent, resp.State)
	wResp := writtenSeq(lines, respID)
	require.Greater(t, wResp, resp.SentSeq)
	var approval agent.Item
	for _, it := range items {
		if it.Type == agent.ItemApproval {
			approval = it
		}
	}
	require.Less(t, pos(approval), resp.SentSeq, "the answer was logged before the request it answers")
	// The tool the approval was about completes on its tool_result line,
	// which must come after the answer's written record.
	var toolUseID string
	for _, l := range lines {
		if l.Src == runner.SrcAgent && bytes.Contains(l.Line, []byte(`"can_use_tool"`)) {
			var cr struct {
				Request struct {
					ToolUseID string `json:"tool_use_id"`
				} `json:"request"`
			}
			require.NoError(t, json.Unmarshal(l.Line, &cr))
			toolUseID = cr.Request.ToolUseID
		}
	}
	require.NotEmpty(t, toolUseID)
	resultSeq := int64(0)
	for _, l := range lines {
		if l.Src == runner.SrcAgent && bytes.Contains(l.Line, []byte(`"tool_result"`)) && bytes.Contains(l.Line, []byte(toolUseID)) {
			resultSeq = l.Seq
			break
		}
	}
	require.Positive(t, resultSeq, "no tool result in the log")
	require.Greaterf(t, resultSeq, wResp, "the tool result (line %d) precedes the approval's written record (line %d)", resultSeq, wResp)
	// Everything the agent did after the answer sits after it in the log.
	for _, it := range items {
		if pos(it) > pos(approval) && it.Type != agent.ItemApproval {
			require.Greaterf(t, pos(it), wResp, "item %s (line %d) precedes the answer's written record (line %d)", it.ID, pos(it), wResp)
		}
	}
	// And the subscriber learned of the answer before the tool's completion.
	v := rec.view()
	resolvedSeq, toolDoneSeq := int64(0), int64(0)
	for _, ev := range v.events {
		p := ev.Event.Payload
		if resolvedSeq == 0 && ev.Event.Kind == agent.EventRequest && bytes.Contains(p, []byte(`"status":"resolved"`)) {
			resolvedSeq = ev.Seq
		}
		if toolDoneSeq == 0 && ev.Event.Kind == agent.EventItem && bytes.Contains(p, []byte(toolUseID)) &&
			bytes.Contains(p, []byte(`"type":"command"`)) && bytes.Contains(p, []byte(`"status":"completed"`)) {
			toolDoneSeq = ev.Seq
		}
	}
	require.Truef(t, resolvedSeq > 0 && resolvedSeq < toolDoneSeq, "request resolved at event %d, tool completed at event %d", resolvedSeq, toolDoneSeq)
}

// 3. Approve and deny, end to end. The fake agent checks the answer's request
// id, decision and content against the recording and releases the recorded
// continuation only for the right one.
func TestApproveAndDenyEndToEnd(t *testing.T) {
	cases := []struct {
		name, recording, decision, feedback string
		toolStatus                          agent.ItemStatus
	}{
		{"approve", "02-approve", agent.DecideAllow, "", agent.ItemCompleted},
		{"deny", "03-deny", agent.DecideDeny, denyFeedback, agent.ItemFailed},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			e.adapter.setExtra("--fixture", recording(c.recording+".ndjson"))
			th := e.createThread()
			rec := e.subscribe(th.ID)

			runID, _ := e.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
			req := e.waitPendingRequest(rec, runID)
			require.Equal(t, agent.ReqCommand, req.Kind)

			// Someone who may not approve is refused, and nothing changes.
			ack := e.respond(robinWorker, req.ID, c.decision, c.feedback)
			require.False(t, ack.OK)
			require.Equal(t, threads.CodeForbidden, ack.Code)
			stored, err := e.st.GetRequest(e.ctx, req.ID)
			require.NoError(t, err)
			require.Equal(t, agent.ReqPending, stored.Status)
			require.Empty(t, stored.AnsweredBy)

			ack = e.respond(robin, req.ID, c.decision, c.feedback)
			require.Truef(t, ack.OK, "answer refused: %+v", ack)
			run := e.waitRunEnded(rec, runID)
			require.Equal(t, agent.RunCompleted, run.Status, "the agent did not continue after the answer: %+v", run.Failure)

			answered, err := e.st.GetRequest(e.ctx, req.ID)
			require.NoError(t, err)
			require.Equal(t, agent.ReqResolved, answered.Status)
			require.Equal(t, robin.Login, answered.AnsweredBy)
			var resp agent.Response
			require.NoError(t, json.Unmarshal(answered.Answer, &resp))
			require.Equal(t, c.decision, resp.Decision)
			row, ok := e.outboxRow(th.ID, "resp:"+req.ID)
			require.True(t, ok)
			require.Equal(t, store.OutboxSent, row.State)

			items := agentItems(e.allItems(th.ID))
			require.Equal(t, shape(golden(t, c.recording+".golden.json")), shape(items))
			require.Equal(t, c.toolStatus, items[0].Status, "the tool the request was about")

			// A second answer is refused and changes nothing.
			again := e.respond(robin, req.ID, agent.DecideAllow, "")
			require.False(t, again.OK)
			require.Equal(t, threads.CodeAlreadyAnswered, again.Code)
			require.Equal(t, robin.Login, again.By)
			after, err := e.st.GetRequest(e.ctx, req.ID)
			require.NoError(t, err)
			require.Equal(t, answered, after, "an answered request must not change")
			require.Len(t, hubLines(e.runnerLog(th.ID), "resp:"+req.ID), 1, "the answer must reach the runner once")
		})
	}
}
