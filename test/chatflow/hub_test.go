//go:build linux

package chatflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// bootstrap enrols the phone and confirms it is Robin there; it returns the
// session cookie's value.
func (h *hubEnv) bootstrap() string {
	h.t.Helper()
	h.enrol()
	return h.mint()
}

// uid is the effective uid the machine's accounts resolve to: the test's own,
// since the SSH server runs commands as the test process.
func uid() string { return strconv.Itoa(os.Geteuid()) }

// Case 1. The pilot's first run, end to end through the hub's own routes and
// socket: an operator's enrolment code enrols the phone, a hello says
// confirm, the session cookie is minted, a new socket says here, a thread is
// created on the verified machine (claimed for Robin under the machine's
// identity and her real uid), and a message streams back over the socket in
// order. Every SSH connection the hub made was checked against the
// machine's verified identity, and the hub installed papaya-runner itself
// from its runner-binaries directory.
func TestHubFirstRun(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("01-plain-tool.ndjson"))

	pre := h.dial(phone, "")
	pre.waitApproval(agent.ApprovalEnrol)
	h.enrol()
	pre.waitApproval(agent.ApprovalConfirm) // told at once, nothing sent
	cookie := h.mint()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	require.Equal(t, agent.ApprovalHere, s.hellos()[0], "the new socket's first hello")

	th := h.createThread(cookie, nil)
	require.Equal(t, "node:"+workstationNode, th.Machine, "the thread runs on the verified identity, not a name")
	require.Equal(t, agent.ModeAuto, th.PermMode, "autonomous start mode by default")
	_, claimed, err := h.chat.Store.ClaimMachineAccount(h.ctx, th.Machine, uid(), "probe@example.com")
	require.NoError(t, err)
	require.False(t, claimed, "the account is claimed for Robin under the machine's identity and real uid")

	s.subscribe(th.ID)
	s.waitView(th.ID, "the snapshot", func(v view) bool { return v.thread.ID == th.ID })
	const text = "Run ls and tell me how many entries it printed."
	a := s.sendOK(th.ID, text)
	run := s.waitRunEnded(th.ID, a.RunID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)

	// The frames in the order the socket delivered them: the person's
	// message, streamed text that is a prefix of the final answer, the
	// final answer, the run's end.
	v := viewOf(s.threadFrames(th.ID))
	var final agent.Item
	for _, it := range v.items {
		if it.Type == agent.ItemAssistantMessage {
			final = it
		}
	}
	require.NotEmpty(t, final.ID, "no assistant item")
	msg := mustPayload[agent.AssistantMessage](t, final)
	require.Equal(t, plainFinalText, msg.Text)
	require.True(t, msg.Final)
	userAt, streamAt, finalAt, endAt := -1, -1, -1, -1
	for i, f := range s.threadFrames(th.ID) {
		switch f := f.(type) {
		case agent.EventFrame:
			p := f.Event.Payload
			switch {
			case userAt < 0 && f.Event.Kind == agent.EventItem && bytes.Contains(p, []byte(`"type":"user_message"`)):
				userAt = i
			case f.Event.Kind == agent.EventItem && bytes.Contains(p, []byte(`"id":"`+final.ID+`"`)) && bytes.Contains(p, []byte(`"status":"completed"`)):
				finalAt = i
			case f.Event.Kind == agent.EventRun && bytes.Contains(p, []byte(`"status":"completed"`)):
				endAt = i
			}
		case agent.StreamFrame:
			if f.ItemID == final.ID {
				if streamAt < 0 {
					streamAt = i
				}
				require.Truef(t, strings.HasPrefix(plainFinalText, f.Text), "streamed %q is not a prefix of the answer", f.Text)
			}
		}
	}
	require.Truef(t, userAt >= 0 && userAt < streamAt && streamAt < finalAt && finalAt < endAt,
		"socket order: message %d, first stream %d, final answer %d, run end %d", userAt, streamAt, finalAt, endAt)
	require.Equal(t, text, mustPayload[agent.UserMessage](t, v.items[a.ItemID]).Text)

	// The first message titled the thread, as the sidebar is served.
	code, body, _ := h.call(phone, "GET", "/api/threads", nil, cookie)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var list struct {
		Threads []agent.Thread `json:"threads"`
	}
	require.NoError(t, json.Unmarshal(body, &list))
	var listed agent.Thread
	for _, lt := range list.Threads {
		if lt.ID == th.ID {
			listed = lt
		}
	}
	require.Equal(t, th.ID, listed.ID, "the thread is listed")
	require.Equal(t, text, listed.Title, "the thread is titled from its first message")

	// The hub installed papaya-runner from its binaries directory.
	got, err := os.ReadFile(h.remoteBin)
	require.NoError(t, err)
	require.True(t, bytes.Equal(bins.runnerBytes, got), "the installed runner is the hub's binary")
	specs := h.adapter.specs()
	require.NotEmpty(t, specs)
	i := slices.Index(specs[0].Argv, "--permission-mode")
	require.GreaterOrEqual(t, i, 0)
	require.Equal(t, "auto", specs[0].Argv[i+1], "the agent starts in its autonomous mode")

	// Every SSH connection the hub opened (account lookup, binary check,
	// install, start, attach) went through the checked dial: each handshake
	// was followed by the endpoint check. A runner operation that bypassed
	// Chat.DialTarget would dial without the check.
	conns := int(h.ssh.Conns.Load())
	require.Positive(t, conns)
	require.Equal(t, conns, h.net.checks(), "a connection was opened without the endpoint check")
	require.Equal(t, int32(conns), h.dialer.Dials.Load(), "a dial did not complete a checked handshake")
	require.NotEmpty(t, h.ssh.Execs())
}

// Cases 2 and 3. An approval over the socket. The request frame arrives; the
// worker machine and a device without a session are refused (forbidden),
// nothing is written and the request stays pending; the session's allow is
// carried out and the fake's recorded continuation follows; a second answer
// gets already_answered.
func TestHubApprovalOverTheSocket(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := s.waitPendingRequest(th.ID, a.RunID)

	// 3. Not from the worker, not without a session.
	worker := h.dial(atWorkstation, "")
	worker.waitApproval(agent.ApprovalOtherDevice)
	nosess := h.dial(phone, "")
	nosess.waitApproval(agent.ApprovalConfirm)
	rowsBefore := outboxIDs(t, h, th.ID)
	tBefore, err := h.chat.Store.GetThread(h.ctx, th.ID)
	require.NoError(t, err)
	for _, k := range []*wsock{worker, nosess} {
		ack := k.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
		require.Falsef(t, ack.OK, "%s: %s", k.name, ack.raw)
		require.Equalf(t, "forbidden", ack.Code, "%s: %s", k.name, ack.raw)
	}
	stored, err := h.chat.Store.GetRequest(h.ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, agent.ReqPending, stored.Status)
	require.Empty(t, stored.AnsweredBy)
	require.Empty(t, stored.Answer)
	require.Equal(t, rowsBefore, outboxIDs(t, h, th.ID), "an outbox row was written for a refused answer")
	tAfter, err := h.chat.Store.GetThread(h.ctx, th.ID)
	require.NoError(t, err)
	require.Equal(t, tBefore.LastSeq, tAfter.LastSeq, "an event was committed for a refused answer")
	for _, l := range h.runnerLog(th.ID) {
		require.Falsef(t, l.Src == runner.SrcHub && bytes.Contains(l.Line, []byte(`"control_response"`)), "an answer reached the runner: %s", l.Line)
	}

	// 2. The session's allow.
	ack := s.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Truef(t, ack.OK, "allow: %s", ack.raw)
	run := s.waitRunEnded(th.ID, a.RunID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
	v := s.waitView(th.ID, "the request resolved", func(v view) bool { return v.reqs[req.ID].Status == agent.ReqResolved })
	require.Equal(t, robinLogin, v.reqs[req.ID].AnsweredBy)
	// The answer was logged once, and the fake's recorded continuation (the
	// tool's result and the closing answer) came after it.
	lines := h.runnerLog(th.ID)
	answerAt, after := 0, 0
	for _, l := range lines {
		if l.Src == runner.SrcHub && bytes.Contains(l.Line, []byte(`"control_response"`)) {
			require.Zero(t, answerAt, "the answer was logged twice")
			answerAt = int(l.Seq)
		}
		if answerAt > 0 && l.Src == runner.SrcAgent && int(l.Seq) > answerAt {
			after++
		}
	}
	require.Positive(t, answerAt, "the answer never reached the runner")
	require.Positive(t, after, "no agent output after the answer")

	second := s.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideDeny, "feedback": "no"})
	require.False(t, second.OK)
	require.Equal(t, "already_answered", second.Code)
	require.Equal(t, robinLogin, second.By)
}

func outboxIDs(t *testing.T, h *hubEnv, threadID string) []string {
	t.Helper()
	rows, err := h.chat.Store.ListOutbox(h.ctx, threadID)
	require.NoError(t, err)
	var out []string
	for _, r := range rows {
		out = append(out, r.ID+":"+string(r.State))
	}
	return out
}

// Case 4. command.status: found, with the very ack, for a sent message; none
// for an id never sent; and after a lost ack (the test client drops the Ack
// frame) found with the same outcome, also from a new connection.
func TestHubCommandStatus(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--synthetic")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, nil)
	s.subscribe(th.ID)

	first := s.sendOK(th.ID, "Say hello.")
	st := s.status(first.ClientID)
	require.Equal(t, agent.StatusFound, st.State)
	require.NotNil(t, st.Ack)
	require.Equal(t, agent.Ack{Type: agent.FrameAck, ClientID: first.ClientID, OK: true, RunID: first.RunID, ItemID: first.ItemID}, *st.Ack)

	none := s.status("never-sent-" + th.ID)
	require.Equal(t, agent.StatusNone, none.State)
	require.Nil(t, none.Ack)

	lost := s.newID()
	s.dropAckOf(lost)
	s.send(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "Say it again.", "clientId": lost})
	var dropped hframe
	s.wait("the ack the client drops", func([]hframe) bool {
		var ok bool
		dropped, ok = s.droppedAck(lost)
		return ok
	})
	require.True(t, dropped.OK, "the lost command was carried out: %s", dropped.raw)
	want := agent.Ack{Type: agent.FrameAck, ClientID: lost, OK: true, RunID: dropped.RunID, ItemID: dropped.ItemID}
	for _, k := range []*wsock{s, h.dial(phone, cookie)} {
		st := k.status(lost)
		require.Equal(t, agent.StatusFound, st.State)
		require.NotNil(t, st.Ack)
		require.Equal(t, want, *st.Ack)
	}
	for _, runID := range []string{first.RunID, dropped.RunID} {
		require.Equal(t, agent.RunCompleted, s.waitRunEnded(th.ID, runID).Status)
	}
}

// Case 5. A restart: the agent keeps running through it; the new hub's
// hello says paused until the machine's start-up verification completes,
// then confirm on the same socket; a fresh session says here; the thread
// from before the restart re-attaches (no new process), its history is
// served, and its pending approval completes the turn.
func TestHubRestartPausesThenReattaches(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := s.waitPendingRequest(th.ID, a.RunID)
	m := h.meta(th.ID)

	held, release := h.net.holdIdentify(t)
	h.restart()
	require.True(t, processAlive(m.AgentPID), "the agent stopped with the hub")
	require.True(t, processAlive(m.RunnerPID), "the runner stopped with the hub")
	s.waitEnded()

	p := h.dial(phone, "")
	select {
	case <-held:
	case <-time.After(waitTimeout):
		t.Fatal("start-up verification never asked for the machine")
	}
	p.waitApproval(agent.ApprovalPaused)
	code, body, _ := h.call(phone, "POST", "/api/chat/session", nil, "")
	require.Equalf(t, http.StatusConflict, code, "mint before verification: %s", body)
	require.Contains(t, string(body), `"code":"paused"`)
	old := h.dial(phone, cookie)
	old.waitApproval(agent.ApprovalPaused)

	release()
	p.waitApproval(agent.ApprovalConfirm)
	require.Equal(t, []string{agent.ApprovalPaused, agent.ApprovalConfirm}, p.hellos(), "paused, then confirm, with nothing sent")
	cookie2 := h.mint()
	s2 := h.dial(phone, cookie2)
	s2.waitApproval(agent.ApprovalHere)

	code, body, _ = h.call(phone, "GET", "/api/threads/"+th.ID+"/history", nil, cookie2)
	require.Equalf(t, http.StatusOK, code, "history: %s", body)
	var page struct {
		Items []agent.Item `json:"items"`
	}
	require.NoError(t, json.Unmarshal(body, &page))
	require.True(t, slices.ContainsFunc(page.Items, func(it agent.Item) bool { return it.ID == a.ItemID }), "the history lacks the message from before the restart")

	s2.subscribe(th.ID)
	v := s2.waitView(th.ID, "the snapshot", func(v view) bool { return v.thread.ID == th.ID })
	require.Equal(t, agent.ReqPending, v.reqs[req.ID].Status, "the request survived the restart")
	ack := s2.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Truef(t, ack.OK, "allow after the restart: %s", ack.raw)
	run := s2.waitRunEnded(th.ID, a.RunID)
	require.Equal(t, agent.RunCompleted, run.Status, "run failure: %+v", run.Failure)
	require.Len(t, procs(h.runnerLog(th.ID)), 1, "the agent was started again instead of re-attached")
}

// Case 6. Quarantine: the next connection reaches an endpoint the tailnet
// names as another node. No runner operation is sent on it, the machine is
// quarantined, hellos say paused, and an approval held over from before
// cannot commit.
func TestHubQuarantineSendsNothing(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := s.waitPendingRequest(th.ID, a.RunID)

	checks := h.net.checks()
	execs := len(h.ssh.Execs())
	h.net.setEndpointNode("nImpostor")
	h.ssh.DropAllConns() // the attach breaks; the manager dials again
	h.eventually("the machine to be quarantined", func() (bool, string) {
		for _, r := range h.settings.MachineIDs() {
			if r.Host == machine && r.Changed {
				return true, ""
			}
		}
		return false, fmt.Sprintf("records %+v", h.settings.MachineIDs())
	})
	require.Greater(t, h.net.checks(), checks, "the new connection was checked")
	require.Len(t, h.ssh.Execs(), execs, "a command ran on the machine after its endpoint changed")

	s.send(map[string]any{"type": agent.CmdPing})
	s.waitApproval(agent.ApprovalPaused)
	h.dial(phone, cookie).waitApproval(agent.ApprovalPaused)
	ack := s.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Falsef(t, ack.OK, "an approval committed while the machine is quarantined: %s", ack.raw)
	stored, err := h.chat.Store.GetRequest(h.ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, agent.ReqPending, stored.Status)
	require.Empty(t, stored.AnsweredBy)
	require.Len(t, h.ssh.Execs(), execs, "a command ran on the machine after its endpoint changed")
	for _, l := range h.runnerLog(th.ID) {
		require.Falsef(t, l.Src == runner.SrcHub && bytes.Contains(l.Line, []byte(`"control_response"`)), "an answer reached the runner: %s", l.Line)
	}
	code, body, _ := h.call(phone, "POST", "/api/threads", map[string]string{"machine": machine, "cwd": h.project, "agent": agent.KindClaude}, cookie)
	require.Equalf(t, http.StatusConflict, code, "a thread on a quarantined machine: %s", body)
}

// Case 6b. Quarantine of a machine whose connection stays attached
// (reviews/chat-wire-a727517.md finding 1; 12 T7, the dequeue is the last
// cancellable point). An approval is answered and its line queued on the
// live attachment; the sender is held just before it asks the dispatch
// gate; the machine is quarantined by a verification that finds another
// node (the transport is not dropped); then the sender goes on. The line is
// durably undeliverable with the reason, the runner's own log has no answer
// in it, and the request is not answered-and-delivered.
func TestHubQuarantineCancelsAQueuedAnswerOnALiveAttachment(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("02-approve.ndjson"))
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	req := s.waitPendingRequest(th.ID, a.RunID)
	dials := h.dialer.Dials.Load()

	reached, release := make(chan struct{}), make(chan struct{})
	var reachedOnce, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	hold := func(string) {
		reachedOnce.Do(func() {
			close(reached)
			<-release
		})
	}
	h.beforeDispatch.Store(&hold)

	ack := s.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Truef(t, ack.OK, "allow: %s", ack.raw)
	select {
	case <-reached:
	case <-time.After(waitTimeout):
		t.Fatal("the answer never reached the dispatch gate")
	}

	h.net.setHostNode("nImpostor")
	code, body, _ := h.call(phone, "POST", "/api/chat/machines/verify", nil, cookie)
	require.Equalf(t, http.StatusOK, code, "verify: %s", body)
	quarantined := false
	for _, r := range h.settings.MachineIDs() {
		quarantined = quarantined || (r.Host == machine && r.Changed)
	}
	require.True(t, quarantined, "the verification did not quarantine the machine: %+v", h.settings.MachineIDs())
	require.Equal(t, dials, h.dialer.Dials.Load(), "the test dropped or replaced the attachment")
	letGo()

	var row store.OutboxEntry
	h.eventually("the answer recorded undeliverable", func() (bool, string) {
		rows, err := h.chat.Store.ListOutbox(h.ctx, th.ID)
		if err != nil {
			return false, err.Error()
		}
		for _, r := range rows {
			if r.Kind == "respond" && r.RequestID == req.ID {
				row = r
				return r.State == store.OutboxUndeliverable, r.State
			}
		}
		return false, "no row for the answer"
	})
	require.Equal(t, "the machine is not trusted right now", row.Reason)
	for _, l := range h.runnerLog(th.ID) {
		require.Falsef(t, l.Src == runner.SrcHub && (l.ID == row.ID || bytes.Contains(l.Line, []byte(`"control_response"`))),
			"the answer reached the runner: %s", l.Line)
	}
	stored, err := h.chat.Store.GetRequest(h.ctx, req.ID)
	require.NoError(t, err)
	require.Equal(t, agent.ReqUndeliverable, stored.Status, "the request must not read as delivered")
}

// Case 7. A forced stop over the socket of an agent that ignores signals:
// the run ends interrupted, nothing is left running, the next message works.
func TestHubForcedStop(t *testing.T) {
	h := newHubEnv(t)
	h.adapter.setExtra("--fixture", recording("02-approve.ndjson"), "--hang-stop")
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)
	th := h.createThread(cookie, map[string]string{"permMode": agent.ModeSupervised})
	s.subscribe(th.ID)
	a := s.sendOK(th.ID, "Use the Bash tool to run exactly: touch d.txt   Then say done in one word.")
	s.waitPendingRequest(th.ID, a.RunID)
	m := h.meta(th.ID)

	ack := s.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": th.ID, "force": true})
	require.Truef(t, ack.OK, "forced stop: %s", ack.raw)
	require.Equal(t, a.RunID, ack.RunID)
	run := s.waitRunEnded(th.ID, a.RunID)
	require.Equal(t, agent.RunInterrupted, run.Status, "run failure: %+v", run.Failure)
	h.eventually("the agent, its group and the runner to be gone", func() (bool, string) {
		switch left := groupMembers(m.AgentPID); {
		case processAlive(m.AgentPID):
			return false, "agent alive"
		case len(left) > 0:
			return false, fmt.Sprintf("group members %v", left)
		case processAlive(m.RunnerPID):
			return false, "runner alive"
		}
		return true, ""
	})

	h.adapter.setExtra("--synthetic")
	a2 := s.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, s.waitRunEnded(th.ID, a2.RunID).Status)
	ps := procs(h.runnerLog(th.ID))
	require.Len(t, ps, 2)
	require.Equal(t, m.Proc, ps[0])
}

// Case 8. The single-person rule: a second person cannot be added while chat
// is on; when one reaches the settings another way, chat routes answer 503
// and an open socket closes, while terminals keep working.
func TestHubSinglePerson(t *testing.T) {
	h := newHubEnv(t)
	cookie := h.bootstrap()
	s := h.dial(phone, cookie)
	s.waitApproval(agent.ApprovalHere)

	team := map[string]any{"members": []setup.Member{{Login: "atlas@example.com", Machines: []string{machine}}}}
	code, body, _ := h.call(phone, "PUT", "/api/team", team, cookie)
	require.Equalf(t, http.StatusConflict, code, "adding a second person: %s", body)
	require.Zero(t, h.settings.TeamSize())

	// A second person reaches the settings some other way (an edit, a
	// reload).
	require.NoError(t, h.settings.SetTeam([]setup.Member{{Login: "atlas@example.com"}}, func(l string) bool { return l == robinLogin }))
	code, body, _ = h.call(phone, "GET", "/api/threads", nil, cookie)
	require.Equalf(t, http.StatusServiceUnavailable, code, "chat with two people: %s", body)
	s.send(map[string]any{"type": agent.CmdPing})
	s.waitEnded()

	// Terminals are unaffected, and the page is told chat is off.
	code, body, _ = h.call(phone, "GET", "/api/sessions", nil, "")
	require.Equalf(t, http.StatusOK, code, "terminal sessions: %s", body)
	code, body, _ = h.call(phone, "GET", "/api/capabilities", nil, "")
	require.Equal(t, http.StatusOK, code)
	var caps map[string]any
	require.NoError(t, json.Unmarshal(body, &caps))
	require.Equal(t, false, caps["chat"])
}

// Task 1: a machine the hub has no papaya-runner for (its runner-binaries
// directory is missing) refuses the thread's creation with the reason, and
// nothing is written or claimed.
func TestHubMissingRunnerBinariesRefuseCreation(t *testing.T) {
	missing := filepath.Join(os.TempDir(), "no-such-runner-dir-"+strconv.Itoa(os.Getpid()))
	h := newHubEnv(t, withBinDir(missing))
	cookie := h.bootstrap()
	code, body, _ := h.call(phone, "POST", "/api/threads", map[string]string{"machine": machine, "cwd": h.project, "agent": agent.KindClaude}, cookie)
	require.Equalf(t, http.StatusServiceUnavailable, code, "creation without runner binaries: %s", body)
	require.Contains(t, string(body), "chat cannot run on "+machine)
	require.Contains(t, string(body), "no papaya-runner for linux/")
	ts, err := h.chat.Store.ListThreads(h.ctx, store.ThreadFilter{IncludeArchived: true, IncludeSettled: true})
	require.NoError(t, err)
	require.Empty(t, ts, "a thread was written")
	_, claimed, err := h.chat.Store.ClaimMachineAccount(h.ctx, "node:"+workstationNode, uid(), "probe@example.com")
	require.NoError(t, err)
	require.True(t, claimed, "a claim was left behind")
	_, err = os.Stat(h.remoteBin)
	require.True(t, os.IsNotExist(err), "something was installed on the machine")
}
