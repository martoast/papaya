package httpapi_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// Tests for reviews/chat-core-b7-d3111be.md: a restart is fail closed.

// startupDone waits until the restarted hub's verifier has finished its
// start-up pass and one more: it takes a tick only between passes.
func (f *chatFix) startupDone() {
	f.t.Helper()
	f.verifyTicks <- f.clock.Now()
	f.verifyTicks <- f.clock.Now()
}

// waitFor waits for ch to be closed; a test whose hub never gets there
// fails instead of hanging (the bound is a failure guard, not a
// synchronisation).
func waitFor(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s never happened", what)
	}
}

// commitGateOpen reports whether the commit gate would let a decision's
// commit through now.
func (f *chatFix) commitGateOpen() bool {
	f.t.Helper()
	release, ok := f.chat.CommitGate(f.t.Context())
	if ok {
		release()
	}
	return ok
}

// requirePaused checks every face of "approvals are paused": a mint is
// refused with the code paused, a new socket's hello says paused, and the
// commit gate refuses.
func (f *chatFix) requirePaused(why string) {
	f.t.Helper()
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
	require.Equalf(f.t, http.StatusConflict, code, "%s: %s", why, body)
	var out map[string]string
	require.NoError(f.t, json.Unmarshal(body, &out))
	require.Equal(f.t, "paused", out["code"], why)
	require.Equal(f.t, agent.ApprovalPaused, f.approval(rootPhone, ""), why)
	require.False(f.t, f.commitGateOpen(), why)
}

// operator queues a request of the operator command on the hub host.
func (f *chatFix) operator(action, machine string) {
	f.t.Helper()
	_, err := httpapi.QueueMachineRequest(f.hubDir, action, machine, f.clock.Now())
	require.NoError(f.t, err)
}

// onDisk reads spare's record from the settings file itself.
func (f *chatFix) onDisk(host string) setup.MachineID {
	f.t.Helper()
	st, err := setup.Open(f.settingsPath)
	require.NoError(f.t, err)
	for _, m := range st.MachineIDs() {
		if m.Host == host {
			return m
		}
	}
	f.t.Fatalf("no identity of %s on disk", host)
	return setup.MachineID{}
}

func (f *chatFix) markerPath(host string) string {
	return filepath.Join(f.stateDir, "quarantine", host+".marker")
}

func (f *chatFix) audited(action, target, outcome string) bool {
	f.t.Helper()
	entries, err := f.mem.ListAudit(f.t.Context(), store.AuditFilter{})
	require.NoError(f.t, err)
	for _, e := range entries {
		if e.Actor == "operator" && e.Action == action && e.Target == target && e.Outcome == outcome {
			return true
		}
	}
	return false
}

// breakQuarantine makes the quarantine of a machine unrecordable in the
// settings file (and, with noMarker, beside it too).
func breakQuarantine(c *httpapi.Chat, noMarker bool) {
	httpapi.SetSaveIDErr(c, func(m setup.MachineID) error {
		if m.Changed {
			return errors.New("fake: disk full")
		}
		return nil
	})
	if noMarker {
		httpapi.SetMarkerErr(c, func(string) error { return errors.New("fake: disk full") })
	}
}

// The reviewer's sequence: a quarantine that could be recorded neither in
// the settings nor as a marker; the hub restarts on the same settings and
// store. Before its start-up verification finishes, a mint is refused
// (paused); the verification then finds the mismatch: still paused, the
// commit gate still refuses; only the documented recovery (here the
// operator's acceptance, since no session can be confirmed while paused)
// resumes approvals.
func TestAnUnrecordedQuarantineDoesNotDisappearOnRestart(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))

	breakQuarantine(f.chat, true)
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(phone)
	require.False(t, f.onDisk(spareHost).Changed, "the quarantine could not be recorded")
	require.NoFileExists(t, f.markerPath(spareHost), "nor marked")
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "the live hub's latch")

	f.restart()
	entered, release := f.ident.hold(t, spareHost)
	f.server(rootPhone) // the hub serves; its start-up pass begins
	f.requirePaused("before start-up verification completes")
	waitFor(t, entered, "spare's start-up verification") // asked, not answered
	f.requirePaused("while spare's start-up verification is unanswered")
	require.Error(t, dialErr(f, "node:nSpare"), "no new work on a machine not verified in this run")

	release() // spare answers as another node
	f.startupDone()
	require.True(t, f.onDisk(spareHost).Changed, "the mismatch is recorded now")
	f.requirePaused("after start-up verification found the mismatch")
	f.verifyAll("")
	f.requirePaused("a later verification changes nothing")

	// The recovery: no session can be confirmed while paused, so the
	// operator on the hub host accepts what answers now.
	f.operator(httpapi.OperatorAccept, "spare")
	f.verifyAll("")
	require.False(t, f.onDisk(spareHost).Changed)
	require.Equal(t, "nImposter", f.onDisk(spareHost).NodeID)
	require.True(t, f.audited("machine.identity.accept", spareHost, "ok"))
	require.True(t, f.commitGateOpen())
	cookie := f.mint(rootPhone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, cookie), "approvals work again")
}

func dialErr(f *chatFix, target string) error {
	conn, err := f.chat.DialTarget(f.t.Context(), target, "dev")
	if err == nil {
		conn.Close()
	}
	return err
}

// The settings save fails but the marker is written: after a restart the
// machine is quarantined although it answers as recorded again; the
// quarantine is recorded, and only then is the marker removed; only an
// acceptance clears it.
func TestAQuarantineMarkerHoldsAcrossARestart(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)

	breakQuarantine(f.chat, false)
	f.ident.set(spareHost, "nImposter")
	f.verifyAll(phone)
	require.False(t, f.onDisk(spareHost).Changed)
	fi, err := os.Stat(f.markerPath(spareHost))
	require.NoError(t, err, "the marker is written")
	require.Equal(t, os.FileMode(0o600), fi.Mode().Perm())

	// It answers as recorded again before the restart; the settings still
	// cannot take the quarantine in the first restarted hub.
	f.ident.set(spareHost, "nSpare")
	f.restart()
	breakQuarantine(f.chat, false)
	f.server(rootPhone)
	f.startupDone()
	require.False(t, f.onDisk(spareHost).Changed)
	require.FileExists(t, f.markerPath(spareHost), "not durably recorded: the marker stays")
	f.requirePaused("the marker latched spare")
	// The latch refuses every new chat, on a verified machine too, without
	// naming the latched one (Sol).
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": agent.KindClaude, "cwd": "/work/project"}, "")
	require.Equalf(t, http.StatusForbidden, code, "the latch: %s", body)
	require.NotContains(t, string(body), spareHost)

	// The next restart can record it.
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	require.True(t, f.onDisk(spareHost).Changed, "a matching answer does not trust a marked machine")
	require.NoFileExists(t, f.markerPath(spareHost), "removed after the durable record")
	f.requirePaused("quarantined")
	f.verifyAll("")
	require.True(t, f.onDisk(spareHost).Changed, "a matching verification never clears it")

	f.operator(httpapi.OperatorAccept, "spare")
	f.verifyAll("")
	require.False(t, f.onDisk(spareHost).Changed)
	cookie := f.mint(rootPhone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, cookie))
}

// A clean restart: paused only until each machine's verification returns,
// then as before; an open socket gets a new hello when it flips.
func TestACleanRestartPausesUntilEveryMachineIsVerified(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))

	f.restart()
	entered, release := f.ident.hold(t, spareHost)
	w := f.dial(rootPhone, dialOpts{}) // serves; start-up pass begins
	require.Equal(t, agent.ApprovalPaused, w.hello.Capabilities.Approval)
	waitFor(t, entered, "spare's start-up verification") // box and bobbox may be verified; spare is not
	f.requirePaused("until every machine is verified")

	release()
	// The flip reaches the open socket without it sending anything: the
	// sequence is paused, then confirm (the phone is enrolled; sessions do
	// not survive a restart).
	require.Equal(t, agent.ApprovalConfirm, w.nextHello().Capabilities.Approval)
	f.startupDone()
	require.True(t, f.commitGateOpen())
	cookie := f.mint(rootPhone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, cookie))
	require.False(t, f.onDisk(spareHost).Changed)
}

// A machine that does not answer at start keeps approvals paused. Two ways
// out: it answers again (any verification), or the operator removes it,
// since saving the machines over HTTP needs an approving session.
func TestAMachineUnreachableAtStartKeepsApprovalsPaused(t *testing.T) {
	start := func(t *testing.T) *chatFix {
		f := newChatFix(t, fixOpts{})
		phone := f.bootstrap()
		f.verifyAll(phone)
		f.restart()
		f.ident.setFail(spareHost, true)
		f.server(rootPhone)
		f.startupDone()
		f.requirePaused("spare did not answer")
		return f
	}

	t.Run("it answers again", func(t *testing.T) {
		f := start(t)
		f.ident.setFail(spareHost, false)
		f.verifyAll("")
		require.True(t, f.commitGateOpen())
		require.True(t, f.mayMint(rootPhone))
	})

	t.Run("the operator removes it", func(t *testing.T) {
		f := start(t)
		p := f.policy()
		machines := map[string]any{"machines": []map[string]string{
			{"name": "box", "fqdn": "box.tail0000.ts.net", "user": "dev"},
			{"name": "bobbox", "fqdn": "bobbox.tail0000.ts.net", "user": "bob"},
		}}
		code, body, _ := f.call(rootPhone, "PUT", "/api/setup/machines", machines, "")
		require.Equalf(t, http.StatusForbidden, code, "the page cannot remove it while paused: %s", body)

		f.operator(httpapi.OperatorRemove, "spare")
		f.verifyAll("")
		for _, m := range f.settings.Get().Machines {
			require.NotEqual(t, "spare", m.Name)
		}
		require.NotContains(t, f.settings.MemberMachines(alice), "spare", "the team's lists are pruned too")
		require.Greater(t, f.policy(), p, "a policy transition")
		require.True(t, f.audited("machine.remove", "spare", "ok"))
		require.True(t, f.commitGateOpen())
		cookie := f.mint(rootPhone)
		require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, cookie))
		entries, err := os.ReadDir(filepath.Join(f.stateDir, "operator"))
		require.NoError(t, err)
		require.Empty(t, entries, "the applied request is gone")
	})
}
