package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Tests for the second revision of B7 (reviews/chat-core-b7-5f9aa03.md and
// the scope ruling): each holds the system at the gap the review names,
// revokes, releases, and checks what was written.

// gateOnce holds one call at a point until released.
type gateOnce struct {
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func newGateOnce() *gateOnce {
	return &gateOnce{entered: make(chan struct{}), release: make(chan struct{})}
}

// releaseOnTestEnd makes sure a test that fails while a call is held does
// not leave it held (the fixture's cleanup would then wait for it). Use
// release() instead of close(g.release) in such a test.
func (g *gateOnce) releaseOnTestEnd(t *testing.T) func() {
	var once sync.Once
	free := func() { once.Do(func() { close(g.release) }) }
	t.Cleanup(free)
	return free
}

// pass blocks the first call made while armed.
func (g *gateOnce) pass() {
	if g.armed.CompareAndSwap(true, false) {
		g.entered <- struct{}{}
		<-g.release
	}
}

// revocations are the ways a teammate's authority ends, each run by the
// admin (with the phone's session) or by the teammate's own device.
var revocations = []struct {
	name   string
	revoke func(f *chatFix, rootSession, aliceSession string)
}{
	{"member removed", func(f *chatFix, phone, _ string) {
		code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, phone)
		require.Equalf(f.t, http.StatusOK, code, "%s", body)
	}},
	{"device removed", func(f *chatFix, phone, _ string) {
		code, body, _ := f.call(rootPhone, "DELETE", "/api/chat/devices/"+alicePhone.node, nil, phone)
		require.Equalf(f.t, http.StatusNoContent, code, "%s", body)
	}},
	{"session revoked", func(f *chatFix, _, alice string) {
		code, body, _ := f.call(alicePhone, "DELETE", "/api/chat/session", nil, alice)
		require.Equalf(f.t, http.StatusNoContent, code, "%s", body)
	}},
}

// aliceApprover sets up alice's phone as an enrolled device with a session,
// and returns the root phone's session and hers.
func (f *chatFix) aliceApprover() (rootSession, aliceSession string) {
	f.t.Helper()
	rootSession = f.bootstrap()
	f.enrol(rootPhone, rootSession, alicePhone.node)
	return rootSession, f.mint(alicePhone)
}

// ---- finding 1: a decision cannot commit under revoked authority ----

func TestADecisionHeldBeforeItsCommitDiesWithTheAuthority(t *testing.T) {
	for _, rv := range revocations {
		t.Run(rv.name, func(t *testing.T) {
			f := newChatFix(t, fixOpts{script: askingAgent()})
			// Held after the decision and before the commit gate: the last
			// point a revocation can still land before the commit (inside
			// the gate a revocation waits for the commit to return).
			held := newGateOnce()
			httpapi.SetCommitGateWait(f.chat, held.pass)
			phone, aliceSession := f.aliceApprover()
			th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
			w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
			req := w.pendingRequest(th.ID)

			held.armed.Store(true)
			w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-held", "requestId": req.ID, "decision": agent.DecideAllow})
			<-held.entered // decided, about to commit
			rv.revoke(f, phone, aliceSession)
			close(held.release)

			ack := w.ack("c-held")
			require.False(t, ack.OK, "%s", ack.raw)
			require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
			f.requireNoDecision(th.ID, req.ID, "c-held")
		})
	}
}

// A session that expires (by the clock alone, with no policy change) while
// the command waits is refused when the manager decides it.
func TestADecisionWaitingWhileItsSessionExpiresIsRefused(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	_, aliceSession := f.aliceApprover()
	th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
	req := w.pendingRequest(th.ID)

	held := newGateOnce()
	f.db.setHooks(nil, func(_, clientID string) {
		if clientID == "c-late" {
			held.pass()
		}
	}, nil)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-late", "requestId": req.ID, "decision": agent.DecideAllow})
	<-held.entered // the caller is built; the manager has not decided
	f.clock.advance(12*time.Hour + time.Second)
	close(held.release)

	ack := w.ack("c-late")
	require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
	stored, err := f.mem.GetRequest(t.Context(), req.ID)
	require.NoError(t, err)
	require.Empty(t, stored.AnsweredBy)
	require.Zero(t, countOf(f.outboxKinds(th.ID), "respond"))
	if rc, found, err := f.mem.GetReceipt(t.Context(), alice, "c-late"); err == nil && found {
		var first agent.Ack
		require.NoError(t, json.Unmarshal(rc.ResultJSON, &first))
		require.False(t, first.OK, "no receipt of success")
	}
}

// requireNoDecision checks that the request was not answered, no answer
// line was queued for the agent, and no receipt was kept.
func (f *chatFix) requireNoDecision(threadID, requestID, clientID string) {
	f.t.Helper()
	stored, err := f.mem.GetRequest(context.Background(), requestID)
	require.NoError(f.t, err)
	require.Empty(f.t, stored.AnsweredBy, "the request was answered")
	require.Empty(f.t, stored.Answer)
	require.Zero(f.t, countOf(f.outboxKinds(threadID), "respond"), "an answer reached the outbox")
	_, found, err := f.mem.GetReceipt(context.Background(), alice, clientID)
	require.NoError(f.t, err)
	require.False(f.t, found, "a receipt was kept: a retry would not be decided again")
}

// A thread creation whose remote identity lookup is held while the
// creator's authority ends is refused at its final check: no claim, no
// thread.
func TestACreationHeldInItsLookupDiesWithTheAuthority(t *testing.T) {
	cases := append([]struct {
		name   string
		revoke func(f *chatFix, rootSession, aliceSession string)
	}{}, revocations...)
	for _, rv := range cases {
		t.Run(rv.name, func(t *testing.T) {
			f := newChatFix(t, fixOpts{})
			phone, aliceSession := f.aliceApprover()
			held := newGateOnce()
			f.accounts.hold = held.pass
			held.armed.Store(true)
			got := make(chan int, 1)
			go func() {
				code, _, _ := f.call(alicePhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, aliceSession)
				got <- code
			}()
			<-held.entered
			rv.revoke(f, phone, aliceSession)
			close(held.release)
			require.Equal(t, http.StatusForbidden, <-got)
			f.requireNoCreation("spare", "nSpare")
		})
	}
	t.Run("session expired", func(t *testing.T) {
		f := newChatFix(t, fixOpts{})
		phone := f.bootstrap()
		held := newGateOnce()
		f.accounts.hold = held.pass
		held.armed.Store(true)
		got := make(chan int, 1)
		go func() { got <- f.fullThread(rootPhone, phone, "spare") }()
		<-held.entered
		f.clock.advance(12*time.Hour + time.Second)
		close(held.release)
		require.Equal(t, http.StatusForbidden, <-got)
		f.requireNoCreation("spare", "nSpare")
	})
}

// requireNoCreation checks that no thread exists and nothing was claimed on
// the machine's identity.
func (f *chatFix) requireNoCreation(machine, node string) {
	f.t.Helper()
	ts, err := f.mem.ListThreads(context.Background(), storeAll)
	require.NoError(f.t, err)
	require.Empty(f.t, ts, "a thread was created")
	for _, uid := range []string{"uid-dev", "uid-bob"} {
		_, claimed, err := f.mem.ClaimMachineAccount(context.Background(), "node:"+node, uid, "probe@example.com")
		require.NoError(f.t, err)
		require.Truef(f.t, claimed, "a claim on %s/%s was left behind", machine, uid)
	}
	stranded, err := f.chat.CheckClaims(context.Background())
	require.NoError(f.t, err)
	require.Empty(f.t, stranded)
}

// When the policy version cannot be raised, no change of who may do what is
// made: each is refused with a 5xx and nothing of it is applied.
func TestAFailedPolicyBumpRefusesTheChange(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone, aliceSession := f.aliceApprover()
	tablet := ident{root, "nTablet", "tablet"}
	p := f.policy()
	f.db.setHooks(nil, nil, errors.New("fake: disk full"))

	code, _, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{}}, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Len(t, f.settings.Team(), 2, "the team is unchanged")

	code, _, _ = f.call(rootPhone, "PUT", "/api/setup/machines", map[string]any{"machines": []map[string]string{}}, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Len(t, f.settings.Get().Machines, 3, "the machines are unchanged")

	code, _, _ = f.call(rootPhone, "PUT", "/api/chat/devices/"+tablet.node, map[string]string{"label": "t"}, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
	_, enrolled := f.settings.Device(tablet.node)
	require.False(t, enrolled, "not enrolled")

	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/devices/"+alicePhone.node, nil, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
	_, enrolled = f.settings.Device(alicePhone.node)
	require.True(t, enrolled, "not removed")

	code, _, _ = f.call(alicePhone, "DELETE", "/api/chat/session", nil, aliceSession)
	require.Equal(t, http.StatusServiceUnavailable, code)
	require.Equal(t, p, f.policy())

	f.db.setHooks(nil, nil, nil)
	require.Equal(t, http.StatusCreated, f.fullThread(alicePhone, aliceSession, "spare"), "her session was not ended")
}

// ---- finding 2: a revoked socket drains nothing ----

// stalledSocket opens alice's socket with its writer stallable, subscribes
// to th while the writer is held on the snapshot, gets a live event queued
// behind it, and returns the socket and the release.
func (f *chatFix) stalledSocket(th agent.Thread, held *gateOnce, queued chan any, rootSession string) *wsc {
	f.t.Helper()
	w := f.dial(alicePhone, dialOpts{})
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	<-held.entered // the writer has taken the snapshot, not yet examined it
	// An event on her thread, from the admin's socket.
	ack := f.dial(rootPhone, dialOpts{cookie: rootSession}).do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "secret-from-admin"})
	require.True(f.t, ack.OK, "%s", ack.raw)
	for v := range queued {
		if ev, ok := v.(agent.EventFrame); ok && ev.ThreadID == th.ID {
			break
		}
	}
	return w
}

// drainUntilClosed reads frames until thread.closed for threadID, and
// returns every raw frame read.
func drainUntilClosed(w *wsc, threadID string) (closed frame, raw []string) {
	for {
		fr := w.next()
		raw = append(raw, string(fr.raw))
		if fr.Type == agent.FrameThreadClosed && fr.ThreadID == threadID {
			return fr, raw
		}
	}
}

func newStallFix(t *testing.T) (*chatFix, *gateOnce, chan any) {
	f := newChatFix(t, fixOpts{})
	held := newGateOnce()
	queued := make(chan any, 256)
	httpapi.SetSocketBeforeWrite(f.chat, held.pass)
	httpapi.SetFrameQueued(f.chat, func(v any) {
		select {
		case queued <- v:
		default:
		}
	})
	return f, held, queued
}

func TestQueuedFramesOfARemovedMemberAreNeverWritten(t *testing.T) {
	f, held, queued := newStallFix(t)
	phone := f.bootstrap()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "spare"})
	w := f.stalledSocket(th, held, queued, phone)

	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	close(held.release)

	closed, raw := drainUntilClosed(w, th.ID)
	require.Equal(t, "forbidden", closed.Code)
	for _, r := range raw {
		require.NotContains(t, r, agent.FrameThreadSnapshot, "the queued snapshot was written")
		require.NotContains(t, r, "secret-from-admin", "the queued event was written")
		require.NotContains(t, r, agent.FrameThreadEvent)
	}
}

// Only visibility changes: she stays on the team, but her thread's machine
// is no longer hers. (Admins are configured at start, not demoted at run
// time; losing the machine is how a viewer's visibility of a thread ends
// while the principal stays valid.)
func TestQueuedFramesOfAThreadNoLongerVisibleAreNeverWritten(t *testing.T) {
	f, held, queued := newStallFix(t)
	phone := f.bootstrap()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "spare"})
	w := f.stalledSocket(th, held, queued, phone)

	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"box"}}, {Login: bob, Machines: []string{"bobbox"}},
	}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	close(held.release)

	closed, raw := drainUntilClosed(w, th.ID)
	require.Equal(t, "forbidden", closed.Code)
	for _, r := range raw {
		require.NotContains(t, r, agent.FrameThreadSnapshot)
		require.NotContains(t, r, "secret-from-admin")
	}
	// The socket itself stays usable: she is still on the team.
	w.send(map[string]any{"type": agent.CmdPing})
	w.until(func(fr frame) bool { return fr.Type == agent.FramePong })
}

// ---- finding 3: the bootstrap is single use and stays consumed ----

func TestRemovingTheLastDeviceDoesNotReopenTheBootstrap(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	code, _, _ := f.call(rootPhone, "DELETE", "/api/chat/devices/"+rootPhone.node, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.Empty(t, f.settings.Devices())

	// No device at all, and still no way in without a session.
	code, _, _ = f.call(rootPhone, "PUT", "/api/chat/devices/"+rootPhone.node, map[string]string{"label": "p"}, "")
	require.Equal(t, http.StatusForbidden, code, "enrolment without a code")
	team := map[string]any{"members": []setup.Member{}}
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", team, "")
	require.Equal(t, http.StatusForbidden, code, "team change without a session")
	require.Contains(t, string(body), "enrolled device")
	code, _, _ = f.call(rootPhone, "PUT", "/api/setup/machines", map[string]any{"machines": []map[string]string{}}, "")
	require.Equal(t, http.StatusForbidden, code, "machine change without a session")
	require.Len(t, f.settings.Team(), 2)
	require.Len(t, f.settings.Get().Machines, 3)

	// Recovery: the operator issues a new code on the hub host; it works once.
	recovery := f.enrolmentCode(root)
	st, out := f.enrolWithCode(rootPhone, recovery)
	require.Equalf(t, http.StatusOK, st, "%s", out)
	st, _ = f.enrolWithCode(ident{root, "nSpareLaptop", "laptop"}, recovery)
	require.Equal(t, http.StatusForbidden, st, "replay")
	session := f.mint(rootPhone)
	code, _, _ = f.call(rootPhone, "PUT", "/api/team", team, session)
	require.Equal(t, http.StatusOK, code)
}

// ---- finding 4: workers by verified identity ----

// A terminal tab reaches an enrolled laptop through its address, a spelling
// no name matcher links to it. The address is identified as the laptop's
// node: the laptop is a worker, and the session it already holds loses
// approval.
func TestAnEnrolledWorkerReachedThroughAnAliasIsAWorker(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	laptop := ident{root, "nLaptop", "laptop"}
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, laptop.node)
	session := f.mint(laptop)
	require.Equal(t, http.StatusCreated, f.fullThread(laptop, session, "box"))

	f.ident.set("100.64.0.7", "nLaptop")
	f.terminals.add(root, "100.64.0.7", "dev")
	require.Equal(t, http.StatusForbidden, f.fullThread(laptop, session, "spare"), "the cookie it holds no longer approves")
	require.False(t, f.mayMint(laptop))
	require.Equal(t, http.StatusCreated, f.fullThread(rootPhone, phone, "spare"), "other devices still may")
}

// A machine verified before whose endpoint changes (another node answers
// for it) goes back to quarantine at the next verification, with a session
// open: approvals stop across the install, no new work starts on it, and an
// admin's acceptance of the new identity lifts it.
func TestAVerifiedTargetWhoseEndpointChangesIsQuarantinedAgain(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	phone := f.bootstrap()
	th := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	req := f.dial(rootPhone, dialOpts{cookie: phone}).pendingRequest(th.ID)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, w.hello.Capabilities.ApproveHere)
	p := f.policy()

	f.ident.set("spare.tail0000.ts.net", "nImposter")
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", nil, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var got []httpapi.MachineStatus
	require.NoError(t, json.Unmarshal(body, &got))
	require.Contains(t, got, httpapi.MachineStatus{Host: "spare.tail0000.ts.net", Verified: false, Changed: true, NodeID: "nSpare"})
	require.Greater(t, f.policy(), p, "a quarantine is a policy change")

	ack := w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.Equal(t, "forbidden", ack.Code, "no approval with the session already open: %s", ack.raw)
	require.Zero(t, countOf(f.outboxKinds(th.ID), "respond"))
	code, _, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
	require.Equal(t, http.StatusConflict, code, "no new work on it")
	// A later pass that sees it the old way again does not lift it either.
	f.ident.set("spare.tail0000.ts.net", "nSpare")
	f.call(rootPhone, "POST", "/api/chat/machines/verify", nil, phone)
	require.False(t, f.mayMint(rootPhone))

	// The admin accepts what answers now.
	f.ident.set("spare.tail0000.ts.net", "nImposter")
	code, body, _ = f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{"spare.tail0000.ts.net"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	ack = w.do(map[string]any{"type": agent.CmdRequestRespond, "requestId": req.ID, "decision": agent.DecideAllow})
	require.True(t, ack.OK, "%s", ack.raw)
}

// Every alias of one tailnet node is one target: one claim, one execution
// target, whatever spelling was typed.
func TestNameAndAddressAliasesAreOneTarget(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.ident.set("100.64.0.2", "nBox")
	f.ident.set("box-alias.example.com", "nBox")
	first := f.createThread(rootPhone, "", map[string]string{"machine": "100.64.0.2", "sshUser": "dev"})
	require.Equal(t, "node:nBox", first.Machine, "the execution target is the verified identity, not the typed address")
	for _, typed := range []string{"BOX", "box.tail0000.ts.net", "box-alias.example.com"} {
		code, body, _ := f.call(opsPhone, "POST", "/api/threads", map[string]string{"machine": typed, "sshUser": "dev", "cwd": "/w", "agent": "claude"}, "")
		require.Equalf(t, http.StatusConflict, code, "%s: %s", typed, body)
	}
	second := f.createThread(rootPhone, "", map[string]string{"machine": "box-alias.example.com", "sshUser": "dev"})
	require.Equal(t, "node:nBox", second.Machine)
}

// ---- finding 5: the account claim and the single-person pilot ----

func TestTerminalTabsOfOtherOwnersMakeAnAccountShared(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.terminals.add(alice, "box", "dev")
	f.terminals.add(bob, "box.tail0000.ts.net", "dev")
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "sshUser": "dev", "cwd": "/w", "agent": "claude"}, "")
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.Contains(t, string(body), "shared")
	f.requireNoCreation("box", "nBox")
	// Another account on the machine is free.
	f.createThread(rootPhone, "", map[string]string{"machine": "box", "sshUser": "other"})
}

// failingCreate makes the next CreateThread fail after the claim.
type failingCreate struct {
	httpapi.ThreadService
	fail atomic.Bool
}

func (s *failingCreate) CreateThread(ctx context.Context, c agent.Caller, spec threads.ThreadSpec) (agent.Thread, error) {
	if s.fail.CompareAndSwap(true, false) {
		return agent.Thread{}, fmt.Errorf("fake: storage failed")
	}
	return s.ThreadService.CreateThread(ctx, c, spec)
}

// A creation that fails after its claim leaves a claim with no thread. It is
// reported at once, and in the single-person pilot it is safe: the same
// person's retry uses it. A crash in that window is found by CheckClaims.
func TestAFailedCreationAfterItsClaimIsReportedAndRecovers(t *testing.T) {
	var svc *failingCreate
	f := newChatFix(t, fixOpts{onePerson: true, threads: func(s httpapi.ThreadService) httpapi.ThreadService {
		svc = &failingCreate{ThreadService: s}
		return svc
	}})
	svc.fail.Store(true)
	code, _, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "cwd": "/w", "agent": "claude"}, "")
	require.Equal(t, http.StatusInternalServerError, code)
	audit, err := f.mem.ListAudit(t.Context(), store.AuditFilter{})
	require.NoError(t, err)
	require.True(t, hasAction(audit, "machine.claim.stranded"), "the stranded claim was reported")

	th := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	require.Equal(t, "node:nBox", th.Machine, "the same person's retry uses the claim")
	stranded, err := f.chat.CheckClaims(t.Context())
	require.NoError(t, err)
	require.Empty(t, stranded)
}

func hasAction(es []store.AuditEntry, action string) bool {
	for _, e := range es {
		if e.Action == action {
			return true
		}
	}
	return false
}

// While chat runs as the single-person pilot, a team change that would add
// a person is refused, with a socket open; the socket keeps working.
func TestThePilotRefusesASecondPerson(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	p := f.policy()
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: alice, Machines: []string{"box"}}}}, phone)
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.Contains(t, string(body), "single-person pilot")
	require.Empty(t, f.settings.Team())
	require.Equal(t, p, f.policy())
	w.send(map[string]any{"type": agent.CmdPing})
	w.until(func(fr frame) bool { return fr.Type == agent.FramePong })
	f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
}

// If a second person reaches the settings any other way (a reload, an edit,
// a start with a team), chat is off: its routes refuse, an open socket ends,
// and the terminal side is untouched.
func TestThePilotTurnsChatOffWithASecondPerson(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.NoError(t, f.settings.SetTeam([]setup.Member{{Login: alice, Machines: []string{"box"}}}, func(l string) bool { return l == root }))

	w.send(map[string]any{"type": agent.CmdPing})
	w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for {
		_, data, err := w.conn.ReadMessage()
		if err != nil {
			break // the socket ended
		}
		require.NotContains(t, string(data), agent.FramePong, "a frame after chat went off")
	}
	for _, r := range []struct{ method, path string }{{"GET", "/api/threads"}, {"POST", "/api/chat/session"}, {"GET", "/api/chat/devices"}} {
		code, body, _ := f.call(rootPhone, r.method, r.path, nil, phone)
		require.Equalf(t, http.StatusServiceUnavailable, code, "%s %s", r.method, r.path)
		require.Contains(t, string(body), "chat is off")
	}
	_, _, err := f.dialRaw(rootPhone, dialOpts{cookie: phone})
	require.Error(t, err, "no new socket")
	code, _, _ := f.call(rootPhone, "GET", "/api/setup", nil, "")
	require.Equal(t, http.StatusOK, code, "the rest of Papaya is unaffected")

	// Back to one person: chat is on again.
	require.NoError(t, f.settings.SetTeam(nil, func(l string) bool { return l == root }))
	code, _, _ = f.call(rootPhone, "GET", "/api/threads", nil, "")
	require.Equal(t, http.StatusOK, code)
}

// ---- SHOULD: Origin on person-authorised changes ----

func TestTeamAndMachineChangesNeedThePageEvenWithASession(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	p := f.policy()
	for _, c := range []struct {
		path string
		body any
	}{
		{"/api/team", map[string]any{"members": []setup.Member{}}},
		{"/api/setup/machines", map[string]any{"machines": []map[string]string{}}},
	} {
		code, body, _ := f.callOrigin(rootPhone, "PUT", c.path, c.body, phone, false)
		require.Equalf(t, http.StatusForbidden, code, "%s: %s", c.path, body)
		require.True(t, strings.Contains(string(body), "Papaya page"))
	}
	require.Len(t, f.settings.Team(), 2)
	require.Len(t, f.settings.Get().Machines, 3)
	require.Equal(t, p, f.policy())
}
