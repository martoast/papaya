package httpapi_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
)

// ackOf decodes an ack frame whole.
func ackOf(t *testing.T, fr frame) agent.Ack {
	t.Helper()
	require.Equalf(t, agent.FrameAck, fr.Type, "%s", fr.raw)
	var a agent.Ack
	require.NoError(t, json.Unmarshal(fr.raw, &a))
	return a
}

// sendAs sends cmd with the given clientId and returns its ack.
func (w *wsc) sendAs(clientID string, cmd map[string]any) agent.Ack {
	w.t.Helper()
	cmd["clientId"] = clientID
	w.send(cmd)
	return ackOf(w.t, w.ack(clientID))
}

// status asks command.status about clientID and returns the answer, a
// command.status frame (never an ack).
func (w *wsc) status(clientID string) agent.CommandStatusFrame {
	w.t.Helper()
	w.send(map[string]any{"type": agent.CmdCommandStatus, "clientId": clientID})
	fr := w.until(func(fr frame) bool {
		require.Falsef(w.t, fr.Type == agent.FrameAck && fr.ClientID == clientID, "command.status answered with an ack: %s", fr.raw)
		return fr.Type == agent.FrameCommandStatus && fr.ClientID == clientID
	})
	var st agent.CommandStatusFrame
	dec := json.NewDecoder(bytes.NewReader(fr.raw))
	dec.DisallowUnknownFields()
	require.NoError(w.t, dec.Decode(&st))
	return st
}

// found is the status answer that carries ack.
func found(ack agent.Ack) agent.CommandStatusFrame {
	return agent.CommandStatusFrame{Type: agent.FrameCommandStatus, ClientID: ack.ClientID, State: agent.StatusFound, Ack: &ack}
}

// eventCount is the number of events in the store, over every thread.
func (f *chatFix) eventCount() int {
	f.t.Helper()
	evs, _, err := f.mem.ListEventsAfter(f.t.Context(), "", 0, 1<<20, 1<<30)
	require.NoError(f.t, err)
	return len(evs)
}

// hasReceipt reports whether the store holds a receipt for login's clientID.
func (f *chatFix) hasReceipt(login, clientID string) bool {
	f.t.Helper()
	_, found, err := f.mem.GetReceipt(f.t.Context(), login, clientID)
	require.NoError(f.t, err)
	return found
}

// noneStatus is the status answer for a command the hub holds no receipt of
// for the caller.
func noneStatus(clientID string) agent.CommandStatusFrame {
	return agent.CommandStatusFrame{Type: agent.FrameCommandStatus, ClientID: clientID, State: agent.StatusNone}
}

// ---- command.status ----

// The status of a command is its first ack, field for field: a send that
// started a run, an answer that was carried out, and an answer refused
// because the request was already answered (with who answered it).
func TestCommandStatusGivesBackTheFirstAck(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	sent := w.sendAs("send-1", map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "go"})
	require.True(t, sent.OK)
	require.NotEmpty(t, sent.RunID, "a send that starts a run names it")
	req := waitPendingRequest(w, th.ID)

	answered := w.sendAs("answer-1", map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.True(t, answered.OK)
	again := w.sendAs("answer-2", map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideDeny})
	require.Equal(t, "already_answered", again.Code)
	require.Equal(t, root, again.By)

	require.Equal(t, found(sent), w.status("send-1"))
	require.Equal(t, found(answered), w.status("answer-1"))
	require.Equal(t, found(again), w.status("answer-2"), "a refusal the manager decided is its answer")

	// The same from another socket of the same person.
	other := f.dial(rootPhone, dialOpts{})
	require.Equal(t, found(sent), other.status("send-1"))
}

// command.status reveals nothing about a command that is not the caller's,
// and writes nothing at all: not a receipt for itself, not an event.
func TestCommandStatusIsUnknownForOthersAndWritesNothing(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	full := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "permMode": agent.ModeFull})

	// Commands that involve no agent, so nothing runs on afterwards: a
	// rename that is carried out, and a send the manager refuses (a full
	// access thread, from a socket with no session).
	w := f.dial(rootPhone, dialOpts{})
	renamed := w.sendAs("rename-1", map[string]any{"type": agent.CmdThreadSet, "threadId": full.ID, "title": "renamed"})
	require.True(t, renamed.OK)
	refused := w.sendAs("send-1", map[string]any{"type": agent.CmdMessageSend, "threadId": full.ID, "text": "go"})
	require.Equal(t, "forbidden", refused.Code)
	require.True(t, f.hasReceipt(root, "send-1"), "the manager stored the refusal")

	aliceSock := f.dial(alicePhone, dialOpts{})
	writes, events := f.db.writes.Load(), f.eventCount()

	require.Equal(t, found(renamed), w.status("rename-1"))
	require.Equal(t, found(refused), w.status("send-1"))
	require.Equal(t, noneStatus("never-sent"), w.status("never-sent"))
	require.Equal(t, noneStatus("never-sent"), w.status("never-sent"), "asking twice stored nothing in between")
	require.Equal(t, noneStatus("rename-1"), aliceSock.status("rename-1"), "another login's command")
	require.Equal(t, noneStatus("send-1"), aliceSock.status("send-1"), "another login's refusal")

	require.Equal(t, writes, f.db.writes.Load(), "a status request writes nothing")
	require.Equal(t, events, f.eventCount())
	require.False(t, f.hasReceipt(root, "never-sent"))
	require.False(t, f.hasReceipt(alice, "rename-1"))
}

// waitPendingRequest reads w's subscription to threadID until the agent's
// request is pending.
func waitPendingRequest(w *wsc, threadID string) agent.Request {
	w.t.Helper()
	for {
		fr := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadEvent && fr.ThreadID == threadID })
		var ev struct {
			Kind    string          `json:"kind"`
			Payload json.RawMessage `json:"payload"`
		}
		require.NoError(w.t, json.Unmarshal(fr.Event, &ev))
		if ev.Kind != agent.EventRequest {
			continue
		}
		var req agent.Request
		require.NoError(w.t, json.Unmarshal(ev.Payload, &req))
		if req.Status == agent.ReqPending {
			return req
		}
	}
}

// ---- plan mode ----

// The pilot keeps every thread out of plan mode: creating one in it, and
// switching one to it, are refused before the manager, with nothing written.
func TestThePilotRefusesPlanMode(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	threadsBefore, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	writes, events := f.db.writes.Load(), f.eventCount()

	code, body, resp := f.call(rootPhone, "POST", "/api/threads",
		map[string]string{"machine": "box", "cwd": "/work/plan", "agent": agent.KindClaude, "permMode": agent.ModePlan}, phone)
	require.Equal(t, http.StatusUnprocessableEntity, code)
	require.Contains(t, resp.Header.Get("Content-Type"), "application/json")
	require.JSONEq(t, `{"error":"plan mode is not available yet"}`, string(body))

	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.sendAs("plan-1", map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "permMode": agent.ModePlan})
	require.Equal(t, agent.Ack{Type: agent.FrameAck, ClientID: "plan-1", Code: "invalid", Error: "plan mode is not available yet"}, ack)

	require.Equal(t, writes, f.db.writes.Load(), "nothing was written")
	require.Equal(t, events, f.eventCount())
	require.False(t, f.hasReceipt(root, "plan-1"))
	threadsAfter, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Equal(t, threadsBefore, threadsAfter, "no thread made, none changed")
	require.False(t, w.hello.Capabilities.PlanMode, "the hello says so too")
}

// ---- capabilities ----

// pilotCaps are the fixture's capabilities, whose deletion switch is on
// unless a test turns it off (fixOpts.deleteOff).
func pilotCaps(approval, login, nodeRole string) httpapi.ChatCapabilities {
	return httpapi.ChatCapabilities{
		CommandStatus: true, PlanMode: false, Steer: true, QueueEdit: true, Attachments: false, DeleteThread: true,
		ApproveHere: approval == agent.ApprovalHere, Approval: approval, Models: []string{"default", "opus", "sonnet", "haiku"},
		Login: login, NodeRole: nodeRole,
	}
}

// The first frame of every connection is hello (dial requires it, strictly
// decoded), with approveHere for that caller.
func TestEveryConnectionStartsWithHello(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	for _, c := range []struct {
		name   string
		id     ident
		cookie string
		may    string
		role   string
	}{
		{"an enrolled device with a live session", rootPhone, phone, agent.ApprovalHere, agent.NodePerson},
		{"the same device without its session", rootPhone, "", agent.ApprovalConfirm, agent.NodePerson},
		{"a machine Papaya runs work on", rootBox, "", agent.ApprovalOtherDevice, agent.NodeWorker},
		{"a teammate's device that is not enrolled", alicePhone, "", agent.ApprovalEnrol, agent.NodeWorker},
		{"the session cookie on another node, an admin's unenrolled device", rootDesk, phone, agent.ApprovalEnrol, agent.NodeWorker},
	} {
		w := f.dial(c.id, dialOpts{cookie: c.cookie})
		require.Equal(t, httpapi.HelloFrame{Type: "hello", Capabilities: pilotCaps(c.may, c.id.login, c.role)}, w.hello, c.name)
		w.send(map[string]any{"type": agent.CmdPing})
		require.Equal(t, agent.FramePong, w.next().Type, "%s: no second hello without a change", c.name)
	}
}

// approveHere follows the caller on an open socket: on the slow ticker for an
// idle socket, and with the caller rebuilt for a frame, each change with a
// new hello frame and no hello without a change.
func TestApproveHereFollowsTheCallerOnAnOpenSocket(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.ident.set("laptop.tail0000.ts.net", "nLaptop")
	laptop := ident{root, "nLaptop", "laptop"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, laptop.node)
	session := f.mint(laptop)

	w := f.dial(laptop, dialOpts{cookie: session})
	require.True(t, w.hello.Capabilities.ApproveHere)
	tick := <-f.capsTickers
	phoneSock := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, phoneSock.hello.Capabilities.ApproveHere)
	<-f.capsTickers // the phone socket's, never ticked: it learns on its next frame

	// The laptop is made a machine Papaya runs work on: a worker, and the
	// idle socket learns it on the next tick.
	setMachines := func(withLaptop bool) {
		require.NoError(t, f.settings.Update(func(s *setup.Settings) {
			s.Machines = slices.DeleteFunc(s.Machines, func(m setup.Machine) bool { return m.Name == "laptop" })
			if withLaptop {
				s.Machines = append(s.Machines, setup.Machine{Name: "laptop", FQDN: "laptop.tail0000.ts.net", User: "dev"})
			}
		}))
	}
	setMachines(true)
	tick <- f.clock.Now()
	// The new machine is identified outside the gate (hotfix 0.4.1): the
	// socket may say paused until it is, then a worker.
	require.Equal(t, pilotCaps(agent.ApprovalOtherDevice, root, agent.NodeWorker), w.helloAfterPaused().Capabilities)

	// No longer a machine: a person device again, its session still live.
	setMachines(false)
	tick <- f.clock.Now()
	require.Equal(t, pilotCaps(agent.ApprovalHere, root, agent.NodePerson), w.nextHello().Capabilities)

	// A tick that changes nothing sends nothing: the next frame is the pong.
	tick <- f.clock.Now()
	w.send(map[string]any{"type": agent.CmdPing})
	require.Equal(t, agent.FramePong, w.next().Type)

	// Both sessions expire. The idle laptop socket learns on the tick; the
	// phone socket, never ticked, on its next frame, before that frame's
	// answer.
	f.clock.advance(12*time.Hour + time.Second)
	tick <- f.clock.Now()
	require.Equal(t, pilotCaps(agent.ApprovalConfirm, root, agent.NodePerson), w.nextHello().Capabilities)
	phoneSock.send(map[string]any{"type": agent.CmdPing})
	require.Equal(t, pilotCaps(agent.ApprovalConfirm, root, agent.NodePerson), phoneSock.nextHello().Capabilities)
	require.Equal(t, agent.FramePong, phoneSock.next().Type)

	// A session minted now is carried by the cookie of a new connection: the
	// open socket's credential is the cookie it was opened with.
	fresh := f.mint(laptop)
	tick <- f.clock.Now()
	w.send(map[string]any{"type": agent.CmdPing})
	require.Equal(t, agent.FramePong, w.next().Type, "the old connection's cookie is still expired")
	require.True(t, f.dial(laptop, dialOpts{cookie: fresh}).hello.Capabilities.ApproveHere)
}

// What the capabilities say is unavailable is refused by the hub, before the
// manager, with nothing written: attachments.
func TestUnavailableCommandsAreRefusedAsInvalid(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	writes, events := f.db.writes.Load(), f.eventCount()

	for _, c := range []struct {
		id   string
		cmd  map[string]any
		want string
	}{
		{"attach-1", map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "see", "attachments": []string{"a-1"}},
			"attachments are not available yet"},
	} {
		ack := w.sendAs(c.id, c.cmd)
		require.Equal(t, agent.Ack{Type: agent.FrameAck, ClientID: c.id, Code: "invalid", Error: c.want}, ack)
		require.False(t, f.hasReceipt(root, c.id))
	}
	require.Equal(t, writes, f.db.writes.Load(), "nothing was written")
	require.Equal(t, events, f.eventCount())

	// A plain send still goes through.
	ack := w.sendAs("send-1", map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "go"})
	require.True(t, ack.OK)
}

// The hello says who is signed in on this socket and the role of its
// device, from the caller the hub built: an enrolled device is a person's,
// a device not enrolled a worker's.
func TestHelloSaysLoginAndNodeRole(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.Equal(t, root, w.hello.Capabilities.Login)
	require.Equal(t, agent.NodePerson, w.hello.Capabilities.NodeRole)
	w2 := f.dial(alicePhone, dialOpts{})
	require.Equal(t, alice, w2.hello.Capabilities.Login)
	require.Equal(t, agent.NodeWorker, w2.hello.Capabilities.NodeRole)
}

func TestFollowUpFromBrowser(t *testing.T) {
	hold := holdAgent()
	f := newChatFix(t, fixOpts{script: func(line json.RawMessage) []json.RawMessage {
		if strings.Contains(string(line), "blue trim") {
			return nil
		}
		return hold(line)
	}})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	send := func(id, text, mode string) agent.Ack {
		a := w.sendAs(id, map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": text, "mode": mode})
		require.True(t, a.OK, a.Error)
		return a
	}
	first := send("first", "HOLD design", "auto")
	require.NotEmpty(t, first.RunID)
	require.Equal(t, first.RunID, send("follow", "blue trim", "auto").RunID)
	require.Equal(t, first.RunID, send("follow", "blue trim", "auto").RunID)
	require.NotEqual(t, first.RunID, send("later", "separate task", "queue").RunID)
	require.Eventually(t, func() bool {
		n := 0
		for _, l := range f.runners.receivedLines() {
			if strings.Contains(string(l), "blue trim") && strings.Contains(string(l), `"next"`) {
				n++
			}
		}
		return n == 1
	}, 5*time.Second, 10*time.Millisecond)
}
