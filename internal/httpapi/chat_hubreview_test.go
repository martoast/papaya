package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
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

// phoneHost is a host Papaya opens terminals on that turns out to be the
// root's enrolled phone.
const phoneHost = "rootphone.tail0000.ts.net"

// unhang ends host's hang so its next identification answers normally.
func (f *fakeIdentify) unhang(host string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.hangs, host)
}

// ---- Blocking 1: unknown worker identity is fail closed ----

// askUnlessPlain is askingAgent, except that a message whose text starts
// with "plain-" is answered at once, as echoAgent does.
func askUnlessPlain() func(json.RawMessage) []json.RawMessage {
	ask, echo := askingAgent(), echoAgent()
	return func(line json.RawMessage) []json.RawMessage {
		if bytes.Contains(line, []byte("plain-")) {
			return echo(line)
		}
		return ask(line)
	}
}

// An enrolled node becomes a terminal-only execution target (a terminal tab
// to a host chat may not run on, whose identity is the phone's node). While
// that host's identification is stalled, and after it failed and is backed
// off, the phone has no person authority: no approving hello, no session
// minted, no approval dispatched. A plain message on a verified, selected
// machine still commits and is sent. Once the host is identified as the
// phone, the phone is a worker.
func TestAnEnrolledNodeHostingTerminalWorkCannotApproveWhileUnidentified(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true, script: askUnlessPlain()})
	phone := f.bootstrap()
	f.verifyAll(phone)
	asked := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	plain := f.createThread(rootPhone, phone, map[string]string{"machine": "bobbox"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.Equal(t, agent.ApprovalHere, w.hello.Capabilities.Approval)
	req := w.pendingRequest(asked.ID)

	f.ident.set(phoneHost, rootPhone.node)
	entered, release := f.ident.hang(t, phoneHost)
	f.terminals.add(root, phoneHost, "dev")

	n := 0
	check := func(stage string) {
		t.Helper()
		require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "%s: the hello", stage)
		code, body, _ := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
		require.Equalf(t, http.StatusConflict, code, "%s: the mint: %s", stage, body)
		n++
		id := "respond-" + stage
		w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": id, "requestId": req.ID, "decision": agent.DecideAllow})
		ack := w.ack(id)
		require.Falsef(t, ack.OK, "%s: the approval: %s", stage, ack.raw)
		require.Equal(t, "forbidden", ack.Code, stage)
		f.requireUnanswered(asked.ID, req.ID)
		text := "plain-" + stage
		ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": plain.ID, "text": text})
		require.Truef(t, ack.OK, "%s: the plain send: %s", stage, ack.raw)
		require.True(t, f.hubWrote(plain.ID, text), "%s: the plain send was dispatched", stage)
	}

	// Stalled: the socket's hello started the identification in the
	// background; it hangs.
	f.approval(rootPhone, phone)
	waitFor(t, entered, "the terminal host's identification")
	check("stalled")

	// Failed and backed off.
	release()
	require.Eventually(t, func() bool { return httpapi.BackedOff(f.chat, phoneHost) }, 10*time.Second, 5*time.Millisecond)
	check("backed-off")

	// Identified once its backoff ran out: the phone is a worker now.
	f.ident.unhang(phoneHost)
	f.clock.advance(time.Minute)
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	require.Contains(t, string(body), `"worker"`)
	require.Equal(t, agent.ApprovalOtherDevice, f.approval(rootPhone, phone))
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": plain.ID, "text": "plain-after"})
	require.Truef(t, ack.OK, "%s", ack.raw)
}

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
	require.Equal(t, agent.ApprovalPaused, f.approval(alicePhone, aliceSession), "spare answers as another node")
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

// ---- SHOULD: the inline identification pass is bounded as a whole ----

// Several hosts with no record are identified by one HTTP call at the same
// time, not one after another: the call waits for one identification
// window, not one per host. Unidentified, they keep approvals paused.
func TestTheInlineIdentificationPassRunsTogether(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	f.verifyAll(phone)
	hosts := []string{"lap1.tail0000.ts.net", "lap2.tail0000.ts.net", "lap3.tail0000.ts.net"}
	var entered []<-chan struct{}
	var releases []func()
	for _, h := range hosts {
		e, r := f.ident.hold(t, h)
		entered = append(entered, e)
		releases = append(releases, r)
		f.terminals.add(root, h, "dev")
	}
	done := f.asyncCall(rootPhone, "POST", "/api/chat/session", nil, "")
	for i, e := range entered {
		select {
		case <-e:
		case <-time.After(prompt):
			t.Fatalf("%s was not being identified while %s was", hosts[i], hosts[0])
		}
	}
	for _, r := range releases {
		r()
	}
	require.Equal(t, http.StatusConflict, <-done, "unknown hosts keep approvals paused")
}
