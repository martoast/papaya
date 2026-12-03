package httpapi_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Tests for the review of hotfix 0.4.1 (docs/chat/progress/hub-review-fixes.md).

// ---- Blocking 2: a quarantine latch outlives a change of selection ----

// The reviewer's case: an approval decided by a live session is held before
// its commit, and an answer of the same authority is queued before its
// dispatch; a quarantine of spare then fails to raise the policy version
// (the latch is all that stops them). De-selecting spare is attempted from
// the page (refused: approvals are paused), then made without a policy
// transition, straight in the settings. The latch still holds: the held
// approval is refused at the commit fence, the queued answer at the dispatch
// fence, and approvals stay paused. Persistence then works again and the
// next verification pass records spare's quarantine durably without dialling
// it (it is no longer selected): the latch lifts, plain work commits again,
// and approvals stay paused while spare answers as another node.
func TestAQuarantineLatchOutlivesADeselection(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	held := newGateOnce()
	httpapi.SetCommitGateWait(f.chat, held.pass)
	phone, aliceSession := f.aliceApprover()
	f.verifyAll(phone)
	th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "box"})
	w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
	req := w.pendingRequest(th.ID)

	// The live queued answer, decided now by alice's session.
	queued := threads.DispatchInfo{Machine: th.Machine, ThreadID: th.ID, RowID: "row-queued", Kind: "respond",
		Authority: store.AuthorityPerson, Policy: f.policy(), Login: alice, Node: alicePhone.node,
		NotAfter: f.clock.Now().Add(time.Hour).UnixMilli()}
	admitted := func() (bool, string) {
		rel, ok, why := f.chat.DispatchGate(context.Background(), queued)
		if ok {
			rel()
		}
		return ok, why
	}
	ok, why := admitted()
	require.Truef(t, ok, "admitted before the quarantine: %s", why)

	release := held.releaseOnTestEnd(t)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-held", "requestId": req.ID, "decision": agent.DecideAllow})
	<-held.entered

	p := f.policy()
	f.db.setHooks(nil, nil, errors.New("fake: disk full"))
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(phone) // the mismatch: a quarantine whose bump fails
	require.Equal(t, p, f.policy(), "the version did not move")
	require.False(t, f.recorded(spareHost).Changed, "the quarantine could not be recorded")

	// De-selection, attempted from the page: refused.
	code, body, _ := f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"box", "bobbox"}}, phone)
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	// Made without a policy transition.
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox"}))
	require.Equal(t, p, f.policy())

	ok, why = admitted()
	require.False(t, ok, "the queued answer is refused at the dispatch fence")
	require.Equal(t, threads.ReasonUntrusted, why)
	release()
	ack := w.ack("c-held")
	require.Falsef(t, ack.OK, "the held approval is refused at the commit fence: %s", ack.raw)
	require.Equal(t, "forbidden", ack.Code)
	f.requireUnanswered(th.ID, req.ID)
	require.False(t, f.hasReceipt(alice, "c-held"))
	require.Equal(t, agent.ApprovalPaused, f.approval(alicePhone, aliceSession))
	require.False(t, f.commitGateOpen())

	// The durable resolution: the quarantine recorded, without a dial.
	f.db.setHooks(nil, nil, nil)
	calls := f.ident.callsFor(spareHost)
	f.verifyAll(phone)
	require.True(t, f.recorded(spareHost).Changed, "the quarantine is recorded")
	require.Greater(t, f.policy(), p, "with the version raised")
	require.Equal(t, calls, f.ident.callsFor(spareHost), "a machine chat may not run on is not dialled")
	require.True(t, f.commitGateOpen(), "the latch lifted")
	ok, why = admitted()
	require.False(t, ok, "the queued answer's version is gone")
	require.Equal(t, threads.ReasonApprovalWithdrawn, why)
}

// Removal is a resolution of a latch only after the version boundary is
// committed and audited: the machine list saved without spare (the admin
// alone may, before any device is enrolled) raises the version, audits the
// dropped quarantine with that version, and only then lifts the latch.
func TestRemovingALatchedMachineAuditsTheBoundaryFirst(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.verifyAll("")
	f.db.setHooks(nil, nil, errors.New("fake: disk full"))
	f.ident.set(spareHost, "nImposter")
	f.verifyAll("")
	require.False(t, f.commitGateOpen(), "latched")
	f.db.setHooks(nil, nil, nil)
	p := f.policy()

	code, body, _ := f.call(rootPhone, "PUT", "/api/setup/machines", map[string]any{"machines": []map[string]string{
		{"name": "box", "fqdn": "box.tail0000.ts.net", "user": "dev"},
		{"name": "bobbox", "fqdn": "bobbox.tail0000.ts.net", "user": "bob"},
	}}, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, p+1, f.policy())
	require.True(t, f.commitGateOpen(), "the latch lifted with the removal")
	entries, err := f.mem.ListAudit(t.Context(), store.AuditFilter{})
	require.NoError(t, err)
	found := false
	for _, e := range entries {
		if e.Action == "machine.quarantine.drop" && e.Target == spareHost {
			found = true
			require.Equal(t, p+1, e.Policy, "audited with the version that was raised")
		}
	}
	require.True(t, found, "the dropped quarantine is audited")
}
