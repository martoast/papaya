package httpapi_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/runner"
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
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox", "spare", "desk"}))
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
//
// Changed by the hub review (blocking 1): the machine was identified once
// (its record names the node it is) before it went offline. One never
// identified at all leaves who it is unknown, and that pauses approvals
// (TestAnEnrolledNodeHostingTerminalWorkCannotApproveWhileUnidentified).
func TestANotAllowedOfflineMachineHasNoBearing(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	require.NoError(t, f.settings.SetChatMachines([]string{"box", "bobbox"}))

	// Every machine with no record is identified; then spare goes offline.
	phone := f.bootstrap()
	f.ident.setFail(spareHost, true)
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

// ---- C: the start-up pause covers approvals and the unverified machine ----

// hubWrote waits until the hub has written a line containing text to
// thread's runner (the work was dispatched), for up to ten seconds.
func (f *chatFix) hubWrote(threadID, text string) bool {
	return f.hubWroteWithin(threadID, text, 10*time.Second)
}

func (f *chatFix) hubWroteWithin(threadID, text string, d time.Duration) bool {
	f.t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		f.runners.mu.Lock()
		found := false
		if l, ok := f.runners.threads[threadID]; ok {
			for _, ln := range l.lines {
				if ln.Src == runner.SrcHub && strings.Contains(string(ln.Line), text) {
					found = true
				}
			}
		}
		f.runners.mu.Unlock()
		if found {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
	return false
}

// An allowed machine that does not answer at start keeps approvals paused
// install-wide and takes no work, while a plain message to a thread on
// another, verified machine commits and is dispatched; the refusal of work
// on the unverified machine names it.
func TestAMachinePendingAtStartPausesApprovalsAndItsOwnWorkOnly(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	box := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	spare := f.createThread(rootPhone, phone, map[string]string{"machine": "spare"})

	f.ident.setFail(spareHost, true) // offline when the hub restarts
	f.restart()
	f.server(rootPhone)
	f.startupDone()

	// The pause, as the reviewer's rule keeps it: no approvals anywhere.
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, ""))

	w := f.dial(rootPhone, dialOpts{})
	// A plain message on box, verified in this run: committed and sent.
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": box.ID, "text": "box-after-restart"})
	require.Truef(t, ack.OK, "%s", ack.raw)
	require.True(t, f.hubWrote(box.ID, "box-after-restart"), "dispatched to box")

	// Work on spare itself: refused, nothing stored, and the words say why.
	outbox := len(f.outboxKinds(spare.ID))
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": spare.ID, "text": "spare-after-restart"})
	require.False(t, ack.OK)
	require.Equal(t, "forbidden", ack.Code)
	require.Contains(t, ack.Error, "spare")
	require.Contains(t, ack.Error, "not verified")
	require.False(t, f.hubWroteWithin(spare.ID, "spare-after-restart", 300*time.Millisecond))
	require.Equal(t, outbox, len(f.outboxKinds(spare.ID)), "nothing queued for spare")

	// A new chat (Alex, 2026-12-11: one offline laptop refused every new chat
	// on every machine): on box, verified in this run, it is created; on
	// spare, refused in words about spare's own request, the install's
	// pending list never named (Sol); one with full access, which carries a
	// person's authority, refused while approvals are paused.
	created := f.createThread(rootPhone, "", map[string]string{"machine": "box"})
	require.NotEmpty(t, created.ID)
	code, body, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "agent": agent.KindClaude, "cwd": "/work/project"}, "")
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.Contains(t, string(body), "spare is not verified yet")
	require.NotContains(t, string(body), "box")
	code, body, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "box", "agent": agent.KindClaude, "cwd": "/work/project", "permMode": agent.ModeFull}, "")
	require.Equalf(t, http.StatusForbidden, code, "full access while approvals are paused: %s", body)

	// Spare answers: everything resumes.
	f.ident.setFail(spareHost, false)
	f.verifierPass()
	phone = f.mint(rootPhone)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": spare.ID, "text": "spare-later"})
	require.Truef(t, ack.OK, "%s", ack.raw)
}

// ---- D: backoff and quiet logs for a machine that does not answer ----

// logLines captures the standard logger until the test ends.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// count is the number of captured lines containing all of subs.
func (l *logLines) count(subs ...string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, line := range strings.Split(l.buf.String(), "\n") {
		all := line != ""
		for _, s := range subs {
			all = all && strings.Contains(line, s)
		}
		if all {
			n++
		}
	}
	return n
}

func captureLog(t *testing.T) *logLines {
	l := &logLines{}
	prev := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(prev) })
	return l
}

// nextRetryAsked is the next wait the verifier asks for before a retry.
func (f *chatFix) nextRetryAsked() time.Duration {
	f.t.Helper()
	select {
	case d := <-f.retryAsked:
		return d
	case <-time.After(10 * time.Second):
		f.t.Fatal("the verifier asked for no retry")
		return 0
	}
}

// An allowed machine that does not answer at start is retried by the
// verifier itself, 5 s after the first failure, doubling up to the
// verification interval; it is logged when it starts failing, then at most
// once per 10 minutes, and once when it answers again.
func TestAnUnreachableMachineIsRetriedWithBackoffAndLoggedRarely(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	f.ident.setFail(spareHost, true)
	logs := captureLog(t)
	f.restart()
	f.server(rootPhone) // the start-up pass fails spare

	// Doubling from 5 s, capped at a minute (verifyRetryCap): a machine that
	// is not trusted yet blocks every chat on it, so it is never left for the
	// full 10-minute interval (2026-12-06).
	want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second}
	for range 16 {
		want = append(want, time.Minute)
	}
	var got []time.Duration
	var elapsed time.Duration
	for range want {
		d := f.nextRetryAsked()
		got = append(got, d)
		calls := f.ident.callsFor(spareHost)
		f.clock.advance(d)
		elapsed += d
		f.retryFire <- f.clock.Now()
		// The retry dialled spare once (and nothing else retried it).
		for f.ident.callsFor(spareHost) == calls {
			time.Sleep(time.Millisecond)
		}
		require.Equal(t, calls+1, f.ident.callsFor(spareHost))
	}
	require.Equal(t, want, got)
	f.nextRetryAsked() // the last failure is recorded and its retry asked

	lines := logs.count("machine "+spareHost, "not verified")
	require.Equal(t, 1, logs.count("machine "+spareHost+" is not verified"), "one line when it starts failing")
	require.LessOrEqual(t, lines, 1+int(elapsed/(10*time.Minute)), "then at most one line per 10 minutes over %v", elapsed)
	require.Equal(t, 2, lines, "21 attempts over %v: logged at the start, then once after 10 minutes", elapsed)

	// It answers: logged once, verified, and no further retry is asked.
	f.ident.setFail(spareHost, false)
	f.clock.advance(10 * time.Minute)
	f.retryFire <- f.clock.Now()
	f.startupDone() // a tick between passes: the retry pass has returned
	require.Equal(t, 1, logs.count("machine "+spareHost+" answers again"))
	require.True(t, f.commitGateOpen())
	select {
	case d := <-f.retryAsked:
		t.Fatalf("a verified machine is not retried (asked %v)", d)
	default:
	}
}

// The start-up pass identifies the machines all at once: two machines that
// do not answer are both being identified at the same time, so the pass
// waits for one identification window, not one per machine (cold start).
func TestStartupVerifyIdentifiesMachinesAtOnce(t *testing.T) {
	f := newChatFix(t, fixOpts{onePerson: true})
	phone := f.bootstrap()
	f.verifyAll(phone)
	enteredSpare, releaseSpare := f.ident.hang(t, spareHost)
	enteredDesk, releaseDesk := f.ident.hang(t, "bobbox.tail0000.ts.net")

	f.restart()
	f.server(rootPhone)
	waitFor(t, enteredSpare, "spare's identification")
	waitFor(t, enteredDesk, "the other machine's identification, while spare's still hangs")
	releaseSpare()
	releaseDesk()
}
