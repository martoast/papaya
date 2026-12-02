package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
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
