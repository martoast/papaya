package httpapi_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
)

// Tests for hotfix 0.4.1 (docs/chat/progress/hotfix-0.4.1.md): a machine that
// does not answer must never stall chat for everyone.

const deskHost = "desk.tail0000.ts.net"

// prompt bounds how long a step that must not wait on a machine may take.
// It is far below the 5 s an identification may take, and far above what a
// step that waits on nothing takes, even under -race.
const prompt = 3 * time.Second

// within runs fn on its own goroutine and fails the test when it has not
// returned within prompt. fn reports a failure by returning an error (it must
// not call t.Fatal off the test goroutine).
func within(t *testing.T, what string, fn func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		require.NoError(t, err, what)
	case <-time.After(prompt):
		t.Fatalf("%s did not complete within %v: it waits on a machine's dial", what, prompt)
	}
}

// helloWithin opens a socket as id and waits for its hello frame, without
// any helper that fails the test off its goroutine.
func (f *chatFix) helloWithin(id ident, cookie string) (approval string, err error) {
	w, _, err := f.dialRaw(id, dialOpts{cookie: cookie})
	if err != nil {
		return "", err
	}
	w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := w.conn.ReadMessage()
	if err != nil {
		return "", err
	}
	var h struct {
		Type         string `json:"type"`
		Capabilities struct {
			Approval string `json:"approval"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(data, &h); err != nil {
		return "", err
	}
	if h.Type != "hello" {
		return "", fmt.Errorf("first frame is %s, not hello", data)
	}
	return h.Capabilities.Approval, nil
}

// addDesk makes desk a configured machine with no recorded identity (a
// machine added while the hub runs), straight in the settings file.
func (f *chatFix) addDesk() {
	f.t.Helper()
	require.NoError(f.t, f.settings.Update(func(s *setup.Settings) {
		s.Machines = append(s.Machines, setup.Machine{Name: "desk", FQDN: deskHost, User: "dev"})
	}))
}

// sendAndAck sends a plain message on threadID and waits for its ack, off
// the test goroutine.
func sendAndAck(w *wsc, clientID, threadID string) error {
	raw, _ := json.Marshal(map[string]any{"type": agent.CmdMessageSend, "clientId": clientID, "threadId": threadID, "text": "go"})
	if err := w.conn.WriteMessage(websocket.TextMessage, raw); err != nil {
		return err
	}
	for {
		w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, data, err := w.conn.ReadMessage()
		if err != nil {
			return err
		}
		var fr frame
		if err := json.Unmarshal(data, &fr); err != nil {
			return err
		}
		if fr.Type == agent.FrameAck && fr.ClientID == clientID {
			if !fr.OK {
				return fmt.Errorf("refused: %s", data)
			}
			return nil
		}
	}
}

// ---- A: no network I/O under the policy gate ----

// The live failure, reduced: one configured machine's identification hangs
// (an offline laptop: each dial waits for its timeout). While it hangs, a
// new socket's hello, a policy transition (the gate's write side) and a
// second socket's hello must each complete at once. Before the fix the
// hello built its caller under the gate's read side and identified the
// machine inline there; a transition then queued on the write side, and
// every later reader (every hello, every frame) queued behind it.
func TestAMachineDialNeverHoldsTheGate(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)

	f.addDesk()
	entered, release := f.ident.hang(t, deskHost)

	within(t, "the first hello", func() error {
		_, err := f.helloWithin(rootPhone, phone)
		return err
	})
	waitFor(t, entered, "desk's identification")
	within(t, "a policy transition (ending a session)", func() error {
		code, body, _ := f.call(rootPhone, "DELETE", "/api/chat/session", nil, phone)
		if code != http.StatusNoContent {
			return fmt.Errorf("end session: %d %s", code, body)
		}
		return nil
	})
	within(t, "a second hello", func() error {
		_, err := f.helloWithin(rootPhone, "")
		return err
	})
	within(t, "an HTTP route that builds a caller", func() error {
		code, body, _ := f.call(rootPhone, "GET", "/api/chat/devices", nil, "")
		if code != http.StatusOK {
			return fmt.Errorf("devices: %d %s", code, body)
		}
		return nil
	})
	require.True(t, f.gateFreeSoon(), "nobody holds the gate while desk's dial hangs")
	release()
}

// gateFreeSoon reports whether the gate is free on both sides within prompt.
func (f *chatFix) gateFreeSoon() bool {
	deadline := time.Now().Add(prompt)
	for time.Now().Before(deadline) {
		if httpapi.GateFree(f.chat) {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// With one machine's identification hanging, an authorised plain message on
// a thread of another, verified machine commits and is answered at once.
func TestAHangingMachineDoesNotBlockWorkOnAnother(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	box := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	f.addDesk()
	entered, release := f.ident.hang(t, deskHost)
	f.kickVerify() // the verifier, or the next caller, starts identifying desk
	waitFor(t, entered, "desk's identification")

	within(t, "a message on box", func() error { return sendAndAck(w, "send-box", box.ID) })
	release()
}

// kickVerify asks the verifier for a pass without waiting for it.
func (f *chatFix) kickVerify() {
	f.t.Helper()
	go func() {
		select {
		case f.verifyTicks <- f.clock.Now():
		case <-time.After(10 * time.Second):
		}
	}()
}

// helloAfterPaused reads the next hello frame that does not say paused: a
// machine that has no record yet is identified in the background, never
// under the gate, and an open socket may say paused until it is.
func (w *wsc) helloAfterPaused() httpapi.HelloFrame {
	w.t.Helper()
	for {
		h := w.nextHello()
		if h.Capabilities.Approval != agent.ApprovalPaused {
			return h
		}
	}
}

// identifiedFirst has the machines identified before a socket opens: a
// socket never identifies inline (hotfix 0.4.1), so a test that opens one
// first would see paused until the background identification is done.
func (f *chatFix) identifiedFirst() {
	f.t.Helper()
	f.verifyAll("")
}

// ---- B: only machines chat may run on are chat's to verify ----

// verifierPass makes the verifier run one whole pass and waits for it: it
// takes a tick only between passes.
func (f *chatFix) verifierPass() {
	f.t.Helper()
	f.verifyTicks <- f.clock.Now()
	f.verifyTicks <- f.clock.Now()
}

// A configured machine chat is not allowed on, offline: the verifier never
// dials it, approvals are not paused, a session is minted, a thread on an
// allowed machine is created and a plain message there commits.
func TestANotAllowedOfflineMachineHasNoBearing(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox"}))
	f.ident.setFail(spareHost, true) // offline

	phone := f.bootstrap()
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone), "not paused")
	require.True(t, f.commitGateOpen())
	box := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": box.ID, "text": "go"}).OK)

	before := f.ident.callsFor(spareHost)
	f.verifierPass()
	require.Equal(t, before, f.ident.callsFor(spareHost), "the verifier never dials a machine chat may not run on")
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
}

// The live case: a machine with a recorded identity is taken off the chat
// machines and is offline (every dial hangs to its timeout) when the hub
// restarts. It is not start pending: once the allowed machines are verified,
// approvals resume, it was never dialled, and work on an allowed machine
// commits. Added to the selection, it matters again (approvals pause until
// it is verified); removed, it stops mattering at once.
func TestANotAllowedMachineIsNotStartPendingAndFollowsTheSelection(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	f.verifyAll(phone) // all three recorded, spare included
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox"}))
	entered, release := f.ident.hang(t, spareHost)

	f.restart()
	f.server(rootPhone)
	f.startupDone()
	calls := f.ident.callsFor(spareHost)
	require.True(t, f.commitGateOpen(), "spare is not start pending")
	phone = f.mint(rootPhone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	box := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	require.True(t, w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": box.ID, "text": "go"}).OK)
	require.Equal(t, calls, f.ident.callsFor(spareHost), "spare was never dialled")

	// Added to the selection: identified then, and until it is, it pauses
	// approvals and takes no work.
	code, body, _ := f.call(rootPhone, "PUT", "/api/chat/machines", map[string]any{"machines": []string{"box", "bobbox", "spare"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	waitFor(t, entered, "spare's identification after it was selected")
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone))
	code, _, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
	require.Equal(t, http.StatusConflict, code, "no work on a machine not verified in this run")

	// Removed again (here straight in the settings, as the paused page
	// cannot save it): no bearing, at once, with no restart and no dial.
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox"}))
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	require.True(t, w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": box.ID, "text": "again"}).OK)
	release()
}
