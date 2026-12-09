package httpapi_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
)

// respondAllow answers req with "allow" on a socket opened as id with cookie,
// and returns the ack.
func (f *chatFix) respondAllow(id ident, cookie string, req agent.Request) frame {
	f.t.Helper()
	w := f.dial(id, dialOpts{cookie: cookie})
	return w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
}

// TestOnlyAnEnrolledPersonDeviceWithALiveSessionMayApprove builds callers
// every way the server can, and answers the same pending approval through
// the real socket path as each. Every one but the last is refused with
// forbidden and leaves nothing for the agent in the outbox; the last, an
// enrolled person device with a live session, is accepted.
func TestOnlyAnEnrolledPersonDeviceWithALiveSessionMayApprove(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})

	var (
		tablet  = ident{root, "nTablet", "tablet"}
		tablet2 = ident{root, "nTablet2", "tablet2"}
		oldPh   = ident{root, "nOld", "oldphone"}
		unknown = ident{root, "nStranger", "stranger"}
		noNode  = ident{root, "", "rootphone"}
		bare    = ident{root, "", ""}
		opsOnPh = ident{ops, rootPhone.node, rootPhone.name}
	)

	// At T0: the first device, then the others enrolled from it.
	phone1 := f.bootstrap()
	for _, id := range []ident{rootDesk, tablet, tablet2, oldPh} {
		f.enrol(rootPhone, phone1, id.node)
	}
	deskSession := f.mint(rootDesk) // desk is not a machine yet
	tabletSession := f.mint(tablet)
	oldSession := f.mint(oldPh)

	// The desk becomes a machine Papaya runs work on: a worker from now on,
	// enrolled or not.
	f.ident.set("desk", "nDesk") // the address Papaya dials for "desk" is the desk
	require.NoError(t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = append(s.Machines, setup.Machine{Name: "desk", User: "dev"})
	}))
	// The old phone is removed.
	code, body, _ := f.call(rootPhone, "DELETE", "/api/chat/devices/"+oldPh.node, nil, phone1)
	require.Equalf(t, http.StatusNoContent, code, "%s", body)

	// Six hours later the phone gets a fresh session; six hours after that
	// the first sessions (the tablet's among them) have expired.
	f.clock.advance(6 * time.Hour)
	phone2 := f.mint(rootPhone)
	f.clock.advance(6*time.Hour + time.Minute)

	// The thread is a teammate's, so both admins may see it: every refusal
	// below is about who may approve, never about who may see.
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	owner := f.dial(alicePhone, dialOpts{})
	req := owner.pendingRequest(th.ID)
	require.Equal(t, agent.ReqCommand, req.Kind)

	for _, c := range []struct {
		name   string
		id     ident
		cookie string
	}{
		{"login only: no device, no session", bare, ""},
		{"enrolled person device without a session", rootPhone, ""},
		{"unknown node", unknown, phone2},
		{"enrolled node that is a session machine", rootDesk, deskSession},
		{"expired session", tablet, tabletSession},
		{"session minted for another node", tablet2, phone2},
		{"session minted for another login", opsOnPh, phone2},
		{"session after the device was removed", oldPh, oldSession},
		{"no node id", noNode, phone2},
		{"a session token that was never minted", rootPhone, strings.Repeat("A", 43)},
	} {
		ack := f.respondAllow(c.id, c.cookie, req)
		require.Falsef(t, ack.OK, "%s: %s", c.name, ack.raw)
		require.Equalf(t, "forbidden", ack.Code, "%s: %s", c.name, ack.raw)
		require.Zerof(t, countOf(f.outboxKinds(th.ID), "respond"), "%s: an answer reached the outbox", c.name)
	}

	// The control: the same request, answered from the phone with its live
	// session, is accepted and its answer is queued for the agent.
	ack := f.respondAllow(rootPhone, phone2, req)
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.Equal(t, 1, countOf(f.outboxKinds(th.ID), "respond"))
}

func TestTheFirstDeviceAndWhoMayEnrolLater(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	other := ident{root, "nRootLaptop", "laptop"}
	before := f.policy()

	enrol := func(by ident, cookie, node string) int {
		code, _, _ := f.call(by, "PUT", "/api/chat/devices/"+node, map[string]string{"label": "x"}, cookie)
		return code
	}
	withCode := func(by ident, node, code string) int {
		status, _, _ := f.call(by, "PUT", "/api/chat/devices/"+node, map[string]string{"label": "x", "proof": code}, "")
		return status
	}

	// No device may be enrolled without an approving session or an
	// enrolment code from the hub host: an admin's own phone with a matching
	// node id and the page's Origin is not enough.
	require.Equal(t, http.StatusForbidden, enrol(rootPhone, "", rootPhone.node), "direct self-enrolment")
	enrolCode := f.enrolmentCode(root)
	require.Equal(t, http.StatusForbidden, withCode(alicePhone, alicePhone.node, enrolCode), "a teammate")
	require.Equal(t, http.StatusForbidden, withCode(rootBox, rootBox.node, enrolCode), "an admin on a machine Papaya runs work on")
	require.Equal(t, http.StatusForbidden, withCode(rootPhone, other.node, enrolCode), "an admin enrolling another node")
	require.Equal(t, http.StatusForbidden, withCode(ident{root, "", "rootphone"}, "nRootPhone", enrolCode), "an admin whose node id is unknown")
	require.Equal(t, http.StatusForbidden, withCode(opsPhone, opsPhone.node, enrolCode), "the code is bound to its login")
	require.Equal(t, http.StatusForbidden, withCode(rootPhone, rootPhone.node, strings.Repeat("A", 43)), "a code never issued")
	status, _, _ := f.callOrigin(rootPhone, "PUT", "/api/chat/devices/"+rootPhone.node, map[string]string{"label": "x", "proof": enrolCode}, "", false)
	require.Equal(t, http.StatusForbidden, status, "a request with no Origin is not the page")
	require.Empty(t, f.settings.Devices())
	require.Equal(t, before, f.policy(), "a refused enrolment changes no policy")

	require.Equal(t, http.StatusOK, withCode(rootPhone, rootPhone.node, enrolCode))
	require.Equal(t, before+1, f.policy(), "an enrolment is a policy change")

	// The code was single use, and a session is the way from now on.
	require.Equal(t, http.StatusForbidden, withCode(other, other.node, enrolCode), "replay")
	require.Equal(t, http.StatusForbidden, enrol(rootPhone, "", other.node), "an enrolled device without a session")
	expired := f.enrolmentCode(root)
	f.clock.advance(setup.ProofTTL)
	require.Equal(t, http.StatusForbidden, withCode(other, other.node, expired), "an expired code")
	f.clock.advance(-setup.ProofTTL)

	phone := f.mint(rootPhone)
	require.Equal(t, http.StatusOK, enrol(rootPhone, phone, other.node))
	require.Equal(t, before+2, f.policy())

	// A worker can never enrol anything, even once enrolled itself: it can
	// get no session.
	require.Equal(t, http.StatusOK, enrol(rootPhone, phone, rootBox.node))
	code, _, _ := f.call(rootBox, "POST", "/api/chat/session", nil, "")
	require.Equal(t, http.StatusForbidden, code, "a worker gets no session")
	require.Equal(t, http.StatusForbidden, enrol(rootBox, phone, "nAnything"), "a worker, even with someone's cookie")

	// A teammate never enrols another device, even on an enrolled device
	// with a session, and another person's device does not exist for them.
	require.Equal(t, http.StatusOK, enrol(rootPhone, phone, alicePhone.node))
	aliceSession := f.mint(alicePhone)
	require.Equal(t, http.StatusForbidden, enrol(alicePhone, aliceSession, "nAnything"))
	code, _, _ = f.call(alicePhone, "DELETE", "/api/chat/devices/"+rootPhone.node, nil, aliceSession)
	require.Equal(t, http.StatusNotFound, code)

	// Removal needs a session too, and has no bootstrap.
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/devices/"+other.node, nil, "")
	require.Equal(t, http.StatusForbidden, code)
	p := f.policy()
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/devices/"+other.node, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.Equal(t, p+1, f.policy())
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/devices/"+other.node, nil, phone)
	require.Equal(t, http.StatusNotFound, code)

	// The admin's list has every device; a member's only their own.
	code, body, _ := f.call(rootPhone, "GET", "/api/chat/devices", nil, "")
	require.Equal(t, http.StatusOK, code)
	var v httpapi.DevicesView
	require.NoError(t, json.Unmarshal(body, &v))
	require.True(t, v.Self.Enrolled)
	require.False(t, v.Self.Worker)
	require.Greater(t, len(v.Devices), 1)
	code, body, _ = f.call(alicePhone, "GET", "/api/chat/devices", nil, "")
	require.Equal(t, http.StatusOK, code)
	v = httpapi.DevicesView{}
	require.NoError(t, json.Unmarshal(body, &v))
	require.Len(t, v.Devices, 1)
	require.Equal(t, alicePhone.node, v.Devices[0].NodeID)
}

func TestAPersonSessionCookie(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	st, out := f.enrolWithCode(rootPhone, f.enrolmentCode(root))
	require.Equalf(t, http.StatusOK, st, "%s", out)

	// Not without an Origin, not from a node that is not enrolled.
	code, _, _ := f.callOrigin(rootPhone, "POST", "/api/chat/session", nil, "", false)
	require.Equal(t, http.StatusForbidden, code)
	code, _, _ = f.call(ident{root, "nStranger", "stranger"}, "POST", "/api/chat/session", nil, "")
	require.Equal(t, http.StatusForbidden, code)

	code, body, resp := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var set string
	for _, h := range resp.Header.Values("Set-Cookie") {
		if strings.HasPrefix(h, "papaya_chat_session=") {
			set = h
		}
	}
	require.NotEmpty(t, set)
	for _, attr := range []string{"HttpOnly", "Secure", "SameSite=Strict", "Path=/", "Max-Age=43200"} {
		require.Containsf(t, set, attr, "the session cookie must carry %s", attr)
	}
	var token string
	for _, c := range resp.Cookies() {
		if c.Name == "papaya_chat_session" {
			token = c.Value
		}
	}
	require.Len(t, token, 43, "32 random bytes")

	// Ending it ends it on an approval at once.
	code, _, resp = f.call(rootPhone, "DELETE", "/api/chat/session", nil, token)
	require.Equal(t, http.StatusNoContent, code)
	require.Contains(t, strings.Join(resp.Header.Values("Set-Cookie"), " "), "Max-Age=0")
	code, _, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": "claude", "permMode": "full"}, token)
	require.Equal(t, http.StatusForbidden, code, "an ended session cannot raise a thread to full access")
}

// TestAnOpenSocketFeelsEveryRevocation keeps sockets open across a device
// removal, a session expiry and a teammate losing a machine, and checks each
// takes effect on the very next frame.
func TestAnOpenSocketFeelsEveryRevocation(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	tablet := ident{root, "nTablet", "tablet"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, tablet.node)
	tabletSession := f.mint(tablet)

	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	req := f.dial(rootPhone, dialOpts{cookie: phone}).pendingRequest(th.ID)

	phoneSock := f.dial(rootPhone, dialOpts{cookie: phone})
	tabletSock := f.dial(tablet, dialOpts{cookie: tabletSession})
	// Both sockets are open and their callers may approve: a ping proves
	// each was accepted before anything changes.
	for _, w := range []*wsc{phoneSock, tabletSock} {
		w.send(map[string]any{"type": agent.CmdPing})
		require.Equal(t, agent.FramePong, w.next().Type)
	}

	// The tablet is removed while its socket is open.
	code, body, _ := f.call(rootPhone, "DELETE", "/api/chat/devices/"+tablet.node, nil, phone)
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	ack := tabletSock.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)

	// The phone's session expires while its socket is open.
	f.clock.advance(12*time.Hour + time.Second)
	ack = phoneSock.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
	require.Zero(t, countOf(f.outboxKinds(th.ID), "respond"))

	// A new session on a new socket may answer: the refusals were about the
	// callers, not the request.
	fresh := f.mint(rootPhone)
	ack = f.dial(rootPhone, dialOpts{cookie: fresh}).do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.True(t, ack.OK, "%s", ack.raw)
}

func TestATeammateWhoLosesTheMachineLosesTheSubscription(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})

	w := f.dial(alicePhone, dialOpts{})
	w.send(map[string]any{"type": agent.CmdShellSubscribe})
	snap := w.next()
	require.Equal(t, agent.FrameShellSnapshot, snap.Type)
	require.Len(t, snap.Threads, 1)
	tick := <-f.tickers

	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	require.Equal(t, agent.FrameThreadSnapshot, w.next().Type)
	require.Equal(t, agent.FrameThreadSynced, w.next().Type)

	// The admin takes box away from her; saving the team is a policy change.
	p := f.policy()
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"spare"}},
		{Login: bob, Machines: []string{"bobbox"}},
	}}, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, p+1, f.policy())

	// Her next frame finds the subscription no longer hers.
	w.send(map[string]any{"type": agent.CmdPing})
	closed := w.until(func(fr frame) bool { return fr.Type == agent.FrameThreadClosed || fr.Type == agent.FramePong })
	require.Equal(t, agent.FrameThreadClosed, closed.Type, "the subscription ends before the pong: %s", closed.raw)
	require.Equal(t, th.ID, closed.ThreadID)
	require.Equal(t, "forbidden", closed.Code)
	w.until(func(fr frame) bool { return fr.Type == agent.FramePong })

	// The sidebar drops the thread on its next poll.
	tick <- time.Now()
	removed := w.until(func(fr frame) bool { return fr.Type == agent.FrameShellRemoved })
	require.Equal(t, th.ID, removed.ThreadID)

	// And every route answers as if the thread did not exist.
	code, _, _ = f.call(alicePhone, "GET", "/api/threads/"+th.ID+"/history", nil, "")
	require.Equal(t, http.StatusNotFound, code)
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "hi"})
	require.Equal(t, "not_found", ack.Code)
}

func TestFullAccessNeedsAnApprover(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	spec := map[string]string{"machine": "box", "cwd": "/w", "agent": "claude", "permMode": "full"}

	code, _, _ := f.call(rootPhone, "POST", "/api/threads", spec, "")
	require.Equal(t, http.StatusForbidden, code, "an enrolled device without a session")
	code, _, _ = f.call(rootBox, "POST", "/api/threads", spec, phone)
	require.Equal(t, http.StatusForbidden, code, "a worker with someone's session")
	ts, err := f.mem.ListThreads(t.Context(), storeAll)
	require.NoError(t, err)
	require.Empty(t, ts, "nothing is created by a refused request")

	th := f.createThread(rootPhone, phone, spec)
	require.Equal(t, agent.ModeFull, th.PermMode)
}

// TestAnyDeviceMayApproveByDefault: with the enrolled-device rule off (the
// default), the person approves from any device they sign in from, with no
// enrolment and no session, a machine that runs agents included; the hello
// says "here". A caller with no node id still may not.
func TestAnyDeviceMayApproveByDefault(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent(), anyDevice: true})
	f.ident.set("box", rootBox.node)

	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	owner := f.dial(alicePhone, dialOpts{})
	req := owner.pendingRequest(th.ID)

	ack := f.respondAllow(ident{root, "", ""}, "", req)
	require.Falsef(t, ack.OK, "no node id: %s", ack.raw)

	for _, id := range []ident{rootBox, rootDesk} {
		ws := f.dial(id, dialOpts{})
		require.Equalf(t, agent.ApprovalHere, ws.hello.Capabilities.Approval, "%s", id.name)
	}
	ack = f.respondAllow(rootBox, "", req)
	require.Truef(t, ack.OK, "a machine that runs agents, never enrolled: %s", ack.raw)
	require.Equal(t, 1, countOf(f.outboxKinds(th.ID), "respond"))
}

// With the enrolled-device rule off, a machine that is offline at start
// pauses nothing: the person still approves from any device.
func TestAnOfflineMachineDoesNotPauseAnyDeviceApprovals(t *testing.T) {
	f := newChatFix(t, fixOpts{anyDevice: true})
	f.verifyAll("")
	th := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	f.ident.setFail(spareHost, true) // offline when the hub restarts
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, ""))
	require.Equal(t, agent.ApprovalHere, f.approval(rootDesk, ""))

	// And an approver's command on a verified machine commits and is sent.
	w := f.dial(rootPhone, dialOpts{})
	ack := w.do(map[string]any{"type": agent.CmdThreadSet, "threadId": th.ID, "permMode": agent.ModeFull})
	require.Truef(t, ack.OK, "%s", ack.raw)
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "full-while-spare-offline"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(th.ID, "full-while-spare-offline"), "dispatched to box")
}
