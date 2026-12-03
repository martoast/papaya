package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/tsnode"
)

// Tests for the fourth revision of B7 (reviews/chat-core-b7-974546e.md): each
// reproduces the interleaving the review names, with hooks and channels,
// never with sleeps.

const spareHost = "spare.tail0000.ts.net"

// ---- finding 1: a failed quarantine bump stops decisions already made ----

// heldApproval is an approval decided by alice and held after the manager's
// decision check, before the commit gate.
type heldApproval struct {
	phone, aliceSession string
	th                  agent.Thread
	req                 agent.Request
	w                   *wsc
	release             func()
}

// holdApprovalBeforeTheGate makes alice an approver with a pending request on
// spare, sends her approval and returns once it was decided (MayApprove true,
// ExpectPolicy the current version) and is held just before the commit gate.
func holdApprovalBeforeTheGate(t *testing.T, f *chatFix, held *gateOnce, clientID string) heldApproval {
	t.Helper()
	phone, aliceSession := f.aliceApprover()
	th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
	req := w.pendingRequest(th.ID)
	release := held.releaseOnTestEnd(t)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": clientID, "requestId": req.ID, "decision": agent.DecideAllow})
	<-held.entered
	return heldApproval{phone: phone, aliceSession: aliceSession, th: th, req: req, w: w, release: release}
}

// The reviewer's interleaving: an approval held AFTER its decision check and
// before the commit gate; a quarantine whose policy bump fails (the version
// does not move, so ExpectPolicy alone would let the approval commit); then
// the approval is released. The gate sees the fail-closed latch: the request
// stays pending, no success receipt, no answer line in the outbox.
func TestAnApprovalHeldBeforeTheGateDiesWithAFailedQuarantine(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	held := newGateOnce()
	httpapi.SetCommitGateWait(f.chat, held.pass)
	a := holdApprovalBeforeTheGate(t, f, held, "c-held")
	p := f.policy()

	f.db.setHooks(nil, nil, errors.New("fake: disk full"))
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(a.phone) // a mismatch: the quarantine, whose bump fails
	require.Equal(t, p, f.policy(), "the version did not move")
	require.False(t, f.recorded(spareHost).Changed, "the quarantine could not be recorded")
	a.release()

	ack := a.w.ack("c-held")
	require.False(t, ack.OK, "%s", ack.raw)
	require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
	require.Equal(t, "approvals are paused; try again", ack.Error)
	f.requireUnanswered(a.th.ID, a.req.ID)
	require.False(t, f.hasReceipt(alice, "c-held"), "no receipt: the retry is decided afresh")
}

// The same state, recovered: persistence works again, a verification records
// the quarantine (the latch lifts, the Changed record pauses approvals), an
// admin accepts the identity that answers now, and a NEW caller then commits
// the same approval.
func TestALatchClearedAfterRecoveryLetsANewCallerCommit(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	held := newGateOnce()
	httpapi.SetCommitGateWait(f.chat, held.pass)
	a := holdApprovalBeforeTheGate(t, f, held, "c-held")
	f.db.setHooks(nil, nil, errors.New("fake: disk full"))
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(a.phone)
	a.release()
	require.Equal(t, "forbidden", a.w.ack("c-held").Code)

	f.db.setHooks(nil, nil, nil)
	f.verifyAll(a.phone)
	require.True(t, f.recorded(spareHost).Changed, "the quarantine is recorded")
	require.Equal(t, agent.ApprovalPaused, f.approval(alicePhone, a.aliceSession), "and still pauses approvals")
	// The name answers as the machine it was again; the admin accepts what
	// answers now (her thread stays bound to that node).
	f.ident.set(spareHost, "nSpare")
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{spareHost}}, a.phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, agent.ApprovalHere, f.approval(alicePhone, a.aliceSession))

	w := f.dial(alicePhone, dialOpts{cookie: a.aliceSession})
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-held", "requestId": a.req.ID, "decision": agent.DecideAllow})
	ack := w.ack("c-held")
	require.True(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hasReceipt(alice, "c-held"))
}

// A commit that already holds the gate completes, and the quarantine runs
// after it: the quarantine waits for the write side while the approval is
// inside the store's commit, and at its policy bump the answer is already
// stored.
func TestACommitHoldingTheGateFinishesBeforeAQuarantine(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	var armedBump atomic.Bool
	var reqID atomic.Pointer[string]
	answeredAtBump := make(chan bool, 1)
	httpapi.SetAfterBump(f.chat, func() {
		if armedBump.CompareAndSwap(true, false) {
			r, err := f.mem.GetRequest(context.Background(), *reqID.Load())
			answeredAtBump <- err == nil && r.AnsweredBy != ""
		}
	})
	phone, aliceSession := f.aliceApprover()
	th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
	req := w.pendingRequest(th.ID)
	reqID.Store(&req.ID)

	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	f.db.setHooks(func(_ string, b store.Batch) {
		if len(b.ExpectPending) > 0 {
			held.pass()
		}
	}, nil, nil)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-first", "requestId": req.ID, "decision": agent.DecideAllow})
	<-held.entered // inside the store's commit, with the gate's read side held
	require.False(t, httpapi.GateFree(f.chat), "the commit holds the gate")

	f.ident.set(spareHost, "nImposter")
	armedBump.Store(true)
	done := f.asyncCall(rootPhone, "POST", "/api/chat/machines/verify", nil, phone)
	for !httpapi.GateWriterWaiting(f.chat) {
		runtime.Gosched() // until the verification's first write is queued on the gate
	}
	require.False(t, f.recorded(spareHost).Changed, "nothing of the quarantine happened yet")
	release()

	ack := w.ack("c-first")
	require.True(t, ack.OK, "the commit that held the gate completed: %s", ack.raw)
	require.Equal(t, http.StatusOK, <-done)
	require.True(t, <-answeredAtBump, "the quarantine's bump came after the commit returned")
	require.True(t, f.recorded(spareHost).Changed, "and the quarantine then proceeded")
}

// ---- finding 2: a verification in flight cannot clear a quarantine ----

// The reviewer's interleaving: a healthy periodic verification of spare is
// held after its remote lookup, before its save; meanwhile a dial finds
// spare answering as another node and quarantines it (recorded, a policy
// transition); then the old verification is released. Its answer is stale
// (the record's generation moved) and is discarded: the stored record is
// still Changed, approvals stay paused.
func TestAStaleVerificationCannotClearAQuarantine(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	held := newGateOnce()
	httpapi.SetBeforeIDSave(f.chat, func(h string) {
		if h == spareHost {
			held.pass()
		}
	})
	release := held.releaseOnTestEnd(t)
	phone := f.bootstrap()
	f.verifyAll(phone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))

	held.armed.Store(true)
	f.verifyTicks <- f.clock.Now() // the periodic pass
	<-held.entered                 // spare answered as recorded; not saved yet
	p := f.policy()
	f.ident.set(spareHost, "nImposter")
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.True(t, f.recorded(spareHost).Changed, "the dial quarantined it")
	require.Greater(t, f.policy(), p)
	release()
	// The verifier takes the next tick only once the held pass returned.
	f.verifyTicks <- f.clock.Now()

	require.True(t, f.recorded(spareHost).Changed, "the stale verification wrote over the quarantine")
	require.Equal(t, "nSpare", f.recorded(spareHost).NodeID)
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "approvals stay paused")
	require.False(t, f.mayMint(rootPhone))
}

// A verification that finds a quarantined machine answering as recorded
// again, on demand or periodic, never clears Changed. Only the admin's
// acceptance does, as a policy transition (the version first; refused, with
// a code, without an approving session or from one of the machines being
// accepted; nothing changed when the version cannot move).
func TestOnlyAnAcceptanceClearsAQuarantine(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(phone)
	require.True(t, f.recorded(spareHost).Changed)

	f.ident.set(spareHost, "nSpare") // answers as recorded again
	f.verifyAll(phone)
	f.verifyTicks <- f.clock.Now()
	f.verifyTicks <- f.clock.Now() // the first periodic pass has returned
	require.True(t, f.recorded(spareHost).Changed, "a matching verification cleared the quarantine")
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone))

	accept := map[string]any{"accept": []string{spareHost}}
	refused := func(cookie string, status int, wantCode string) {
		t.Helper()
		code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", accept, cookie)
		require.Equalf(t, status, code, "%s", body)
		if wantCode != "" {
			var out map[string]string
			require.NoError(t, json.Unmarshal(body, &out))
			require.Equal(t, wantCode, out["code"])
			require.NotEmpty(t, out["error"])
		}
		require.True(t, f.recorded(spareHost).Changed, "a refused acceptance changed the record")
	}
	refused("", http.StatusForbidden, "needs_session")
	f.ident.set(spareHost, rootPhone.node) // the caller's own node would become a worker
	refused(phone, http.StatusForbidden, "worker")
	f.ident.set(spareHost, "nSpare")
	f.db.setHooks(nil, nil, errors.New("fake: disk full"))
	refused(phone, http.StatusServiceUnavailable, "")
	f.db.setHooks(nil, nil, nil)

	p := f.policy()
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", accept, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.False(t, f.recorded(spareHost).Changed)
	require.Greater(t, f.policy(), p, "an acceptance is a policy transition")
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
}

// ---- GET /api/capabilities says whether chat is serving ----

// capsChat is the chat field of GET /api/capabilities on the server at srvURL.
func capsChat(t *testing.T, srvURL string, client *http.Client) bool {
	t.Helper()
	res, err := client.Get(srvURL + "/api/capabilities")
	require.NoError(t, err)
	defer res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	var c httpapi.Capabilities
	require.NoError(t, json.NewDecoder(res.Body).Decode(&c))
	return c.Chat
}

// On when chat is enabled and serving; off on a server without chat; off
// while the single-person pilot has switched it off for a second person,
// and on again when the second person is gone.
func TestCapabilitiesSayWhetherChatIsServing(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	on := f.server(rootPhone)
	require.True(t, capsChat(t, on.URL, on.Client()), "chat enabled and serving")

	auth := tsnode.NewAuth(rootPhone, map[string]bool{root: true}, nil)
	plain := httptest.NewServer(httpapi.New(nil, auth, nil, nil, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev"}).Handler())
	t.Cleanup(plain.Close)
	require.False(t, capsChat(t, plain.URL, plain.Client()), "a server without chat")

	require.NoError(t, f.settings.SetTeam([]setup.Member{{Login: alice, Machines: []string{"box"}}}, func(l string) bool { return l == root }))
	require.False(t, capsChat(t, on.URL, on.Client()), "switched off by a second person")
	require.NoError(t, f.settings.SetTeam(nil, func(l string) bool { return l == root }))
	require.True(t, capsChat(t, on.URL, on.Client()), "one person again")
}
