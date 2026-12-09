package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// Tests for the third revision of B7 (reviews/chat-core-b7-452bf5b.md): each
// reproduces the interleaving the review names, with hooks and channels,
// never with sleeps.

// asyncCall makes one request as id on its own goroutine, without the
// testing package (which must not fail from another goroutine), and returns
// the status on the channel (0 when the request itself failed).
func (f *chatFix) asyncCall(id ident, method, path string, body any, cookie string) <-chan int {
	srv := f.server(id)
	out := make(chan int, 1)
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	go func() {
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(raw))
		if err != nil {
			out <- 0
			return
		}
		req.Header.Set("Origin", srv.URL)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: "papaya_chat_session", Value: cookie})
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			out <- 0
			return
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		out <- resp.StatusCode
	}()
	return out
}

// asyncRevocations are the revocations of the second revision's tests, as
// requests that can run on another goroutine.
var asyncRevocations = []struct {
	name   string
	member bool // the socket ends rather than answering
	revoke func(f *chatFix, rootSession, aliceSession string) <-chan int
}{
	{"member removed", true, func(f *chatFix, phone, _ string) <-chan int {
		return f.asyncCall(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, phone)
	}},
	{"device removed", false, func(f *chatFix, phone, _ string) <-chan int {
		return f.asyncCall(rootPhone, "DELETE", "/api/chat/devices/"+alicePhone.node, nil, phone)
	}},
	{"session revoked", false, func(f *chatFix, _, alice string) <-chan int {
		return f.asyncCall(alicePhone, "DELETE", "/api/chat/session", nil, alice)
	}},
}

type builtCaller struct {
	caller agent.Caller
	err    error
}

// ackOrEnd reads w until the ack of clientID or the end of the socket, and
// returns the ack (ok false when the socket ended first).
func ackOrEnd(t *testing.T, w *wsc, clientID string) (frame, bool) {
	t.Helper()
	for {
		w.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
		_, data, err := w.conn.ReadMessage()
		if err != nil {
			var ne interface{ Timeout() bool }
			if errors.As(err, &ne) && ne.Timeout() {
				t.Fatalf("neither an ack nor the end of the socket: %v", err)
			}
			return frame{}, false
		}
		var fr frame
		require.NoError(t, json.Unmarshal(data, &fr))
		fr.raw = data
		if fr.Type == agent.FrameAck && fr.ClientID == clientID {
			return fr, true
		}
	}
}

// requireUnanswered checks the request is still pending, unanswered, and no
// answer line reached the outbox.
func (f *chatFix) requireUnanswered(threadID, requestID string) {
	f.t.Helper()
	stored, err := f.mem.GetRequest(context.Background(), requestID)
	require.NoError(f.t, err)
	require.Equal(f.t, agent.ReqPending, stored.Status)
	require.Empty(f.t, stored.AnsweredBy, "the request was answered")
	require.Empty(f.t, stored.Answer)
	require.Zero(f.t, countOf(f.outboxKinds(threadID), "respond"), "an answer reached the outbox")
}

// ---- finding 1: authority and version are captured together ----

// A transition holds the gate's write side from its durable version bump
// until its change is applied. A command that arrives in that window cannot
// build its caller until the transition is complete, and the caller it then
// builds has the new version AND the new authority, so it is refused.
func TestACallerCannotBeBuiltInsideAPolicyTransition(t *testing.T) {
	for _, rv := range asyncRevocations {
		t.Run(rv.name, func(t *testing.T) {
			f := newChatFix(t, fixOpts{script: askingAgent()})
			bumped, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			free := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(free) // a failure must not leave the transition holding the gate
			var armed, watch atomic.Bool
			httpapi.SetAfterBump(f.chat, func() {
				if armed.CompareAndSwap(true, false) {
					bumped <- struct{}{}
					<-release
				}
			})
			waiting := make(chan struct{}, 16)
			built := make(chan builtCaller, 16)
			httpapi.SetGateWait(f.chat, func(login string) {
				if watch.Load() && login == alice {
					waiting <- struct{}{}
				}
			})
			httpapi.SetCallerBuilt(f.chat, func(login string, c agent.Caller, err error) {
				if watch.Load() && login == alice {
					built <- builtCaller{c, err}
				}
			})

			phone, aliceSession := f.aliceApprover()
			th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
			w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
			req := w.pendingRequest(th.ID)
			// The read loop is idle: every frame sent so far was handled.
			w.send(map[string]any{"type": agent.CmdPing})
			w.until(func(fr frame) bool { return fr.Type == agent.FramePong })
			before := f.policy()

			armed.Store(true)
			done := rv.revoke(f, phone, aliceSession)
			<-bumped // the new version is durable; the change is not applied yet
			watch.Store(true)
			w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-mid", "requestId": req.ID, "decision": agent.DecideAllow})
			select {
			case <-waiting: // the command waits for the gate
			case b := <-built:
				t.Fatalf("a caller was built inside the transition: %+v (%v)", b.caller, b.err)
			}
			free()
			require.Contains(t, []int{http.StatusOK, http.StatusNoContent}, <-done)

			b := <-built // the first caller built after the transition
			now := f.clock.Now().UnixMilli()
			if b.err == nil {
				require.Equal(t, before+1, b.caller.Policy, "the new version")
				require.False(t, b.caller.MayApprove(now), "with the new authority: %+v", b.caller)
			} else {
				require.True(t, rv.member, "only a removed member has no caller: %v", b.err)
			}
			ack, answered := ackOrEnd(t, w, "c-mid")
			if rv.member {
				require.False(t, answered, "the removed member's socket ends: %s", ack.raw)
			} else {
				require.True(t, answered)
				require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
			}
			f.requireUnanswered(th.ID, req.ID)
		})
	}
}

// ---- finding 2: a session that expires after the decision check ----

// The approval is held AFTER the manager's own MayApprove check and BEFORE
// its commit while the session ends by the clock alone (no policy version
// moves). The store's clock at the commit refuses it: the request stays
// pending, no answer line, no receipt (so a retry is decided afresh).
func TestAnApprovalHeldPastItsSessionsEndDoesNotCommit(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	_, aliceSession := f.aliceApprover()
	th := f.createThread(alicePhone, aliceSession, map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{cookie: aliceSession})
	req := w.pendingRequest(th.ID)
	p := f.policy()

	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	f.db.setHooks(func(_ string, b store.Batch) {
		if len(b.ExpectPending) > 0 {
			held.pass()
		}
	}, nil, nil)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-late", "requestId": req.ID, "decision": agent.DecideAllow})
	// Decided with MayApprove true; the batch is on its way to the store.
	<-held.entered
	// The session's end exactly: MayApprove is false from here.
	f.clock.advance(12 * time.Hour)
	release()

	ack := w.ack("c-late")
	require.Equal(t, "forbidden", ack.Code, "%s", ack.raw)
	require.Equal(t, "your confirmation expired; confirm it is you and try again", ack.Error)
	f.requireUnanswered(th.ID, req.ID)
	require.False(t, f.hasReceipt(alice, "c-late"), "no receipt: the retry is decided afresh")
	require.Equal(t, p, f.policy(), "the clock alone ended it: no policy version moved")

	// Confirmed again on the same device, the same command commits.
	fresh := f.mint(alicePhone)
	w2 := f.dial(alicePhone, dialOpts{cookie: fresh})
	w2.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-late", "requestId": req.ID, "decision": agent.DecideAllow})
	ack2 := w2.ack("c-late")
	require.True(t, ack2.OK, "%s", ack2.raw)
}

// A live session is never evicted to make room for a new one: at the cap
// the mint is refused (429, approval "confirm"), and an approval in flight on
// an existing session commits.
func TestTheSessionCapRefusesAMintAndEvictsNothing(t *testing.T) {
	f := newChatFix(t, fixOpts{script: askingAgent()})
	httpapi.SetSessionCap(f.chat, 2) // per login: two of hers
	_, first := f.aliceApprover()
	second := f.mint(alicePhone)
	th := f.createThread(alicePhone, first, map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{cookie: first})
	req := w.pendingRequest(th.ID)

	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	f.db.setHooks(func(_ string, b store.Batch) {
		if len(b.ExpectPending) > 0 {
			held.pass()
		}
	}, nil, nil)
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdRequestRespond, "clientId": "c-first", "requestId": req.ID, "decision": agent.DecideAllow})
	<-held.entered

	code, body, _ := f.call(alicePhone, "POST", "/api/chat/session", nil, "")
	require.Equal(t, http.StatusTooManyRequests, code, "%s", body)
	var refusal map[string]string
	require.NoError(t, json.Unmarshal(body, &refusal))
	require.Equal(t, "too_many_sessions", refusal["code"])
	require.NotEmpty(t, refusal["error"])
	release()

	ack := w.ack("c-first")
	require.True(t, ack.OK, "the session in flight was not evicted: %s", ack.raw)
	require.True(t, f.dial(alicePhone, dialOpts{cookie: second}).hello.Capabilities.ApproveHere, "nor the other one")
}

// ---- finding 3: the dequeue check and the handoff are one step ----

// The writer is held AFTER a frame's authorisation check and BEFORE its
// write. A revocation started then waits for the write to finish (the gate's
// read side is held across both), so the frame that crossed the check is
// written before the revocation takes effect, and the next queued frame,
// checked after it, is dropped.
func TestARevocationWaitsForAFrameBetweenItsCheckAndItsWrite(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	queued := make(chan any, 256)
	httpapi.SetFrameQueued(f.chat, func(v any) {
		select {
		case queued <- v:
		default:
		}
	})
	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	httpapi.SetBeforeHandoff(f.chat, held.pass)
	// written: a handoff completed after the held frame was released, which
	// can only be the held frame's own write (nothing else is written to
	// either socket in between).
	var written, releasedHold atomic.Bool
	httpapi.SetAfterHandoff(f.chat, func() {
		if releasedHold.Load() {
			written.Store(true)
		}
	})
	sawWritten := make(chan bool, 1)
	var armedBump atomic.Bool
	httpapi.SetAfterBump(f.chat, func() {
		if armedBump.CompareAndSwap(true, false) {
			sawWritten <- written.Load()
		}
	})
	lockWaiting := make(chan struct{}, 1)
	httpapi.SetLockWait(f.chat, func() {
		select {
		case lockWaiting <- struct{}{}:
		default:
		}
	})

	phone := f.bootstrap()
	th := f.createThread(alicePhone, "", map[string]string{"machine": "spare"})
	w := f.dial(alicePhone, dialOpts{})
	held.armed.Store(true)
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": th.ID})
	<-held.entered // the snapshot passed its check; not yet written
	require.False(t, httpapi.GateFree(f.chat), "the gate is held between the check and the write")
	ack := f.dial(rootPhone, dialOpts{cookie: phone}).do(map[string]any{"type": agent.CmdMessageSend, "threadId": th.ID, "text": "secret-from-admin"})
	require.True(t, ack.OK, "%s", ack.raw)
	for v := range queued {
		if ev, ok := v.(agent.EventFrame); ok && ev.ThreadID == th.ID {
			break // an event for her is queued behind the snapshot
		}
	}

	for len(lockWaiting) > 0 {
		<-lockWaiting
	}
	armedBump.Store(true)
	done := f.asyncCall(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{{Login: bob, Machines: []string{"bobbox"}}}}, phone)
	<-lockWaiting // the revocation is about to ask for the write side
	for !httpapi.GateWriterWaiting(f.chat) {
		runtime.Gosched() // until it is queued on the gate
	}
	releasedHold.Store(true)
	release()
	require.Equal(t, http.StatusOK, <-done)
	require.True(t, <-sawWritten, "the revocation took effect before the frame between its check and its write was written")

	closed, raw, ended := drainUntilEnd(w, th.ID)
	if !ended {
		require.Equal(t, "forbidden", closed.Code)
	}
	require.NotEmpty(t, raw)
	require.Contains(t, raw[0], agent.FrameThreadSnapshot, "the frame that crossed the handoff was written")
	for _, r := range raw {
		require.NotContains(t, r, "secret-from-admin", "a frame checked after the revocation was written")
	}
}

// ---- finding 4: execution is bound to the verified endpoint ----

// verifyAll records every configured machine's identity now.
func (f *chatFix) verifyAll(cookie string) {
	f.t.Helper()
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", nil, cookie)
	require.Equalf(f.t, http.StatusOK, code, "%s", body)
}

func (f *chatFix) recorded(host string) setup.MachineID {
	f.t.Helper()
	for _, m := range f.settings.MachineIDs() {
		if m.Host == host {
			return m
		}
	}
	f.t.Fatalf("no identity recorded for %s", host)
	return setup.MachineID{}
}

// approval is what a new socket of id with cookie says about approving.
func (f *chatFix) approval(id ident, cookie string) string {
	f.t.Helper()
	return f.dial(id, dialOpts{cookie: cookie}).hello.Capabilities.Approval
}

// The name of a verified machine is pointed at another node between its
// verification and the next dial. The connection is checked on itself: it
// reaches the other node, so nothing is sent, the target is quarantined
// before any work is dispatched, and approvals stop install-wide.
func TestARetargetBetweenVerificationAndDialSendsNothing(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)
	box := f.createThread(rootPhone, phone, map[string]string{"machine": "box"})
	require.Equal(t, "node:nBox", box.Machine, "the target is the verified identity, not a name")
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	p := f.policy()

	f.ident.set("spare.tail0000.ts.net", "nImposter") // the retarget; no verification runs
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
	require.Equalf(t, http.StatusConflict, code, "%s", body)
	require.Zero(t, f.targets.sentTo("node:nSpare"), "a connection to the wrong node was handed out")
	require.Zero(t, f.targets.sentTo("node:nImposter"))
	require.True(t, f.recorded("spare.tail0000.ts.net").Changed, "quarantined")
	require.Greater(t, f.policy(), p, "as a policy transition")
	require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "approvals are off")
	require.False(t, f.mayMint(rootPhone))
	f.requireNoCreationOn("node:nSpare")

	// Execution goes through the same check: the box still passes, the
	// retargeted name is refused.
	conn, err := f.chat.DialTarget(t.Context(), "node:nBox", "dev")
	require.NoError(t, err)
	require.Equal(t, "box.tail0000.ts.net", conn.Host)
	conn.Close()
	_, err = f.chat.DialTarget(t.Context(), "node:nSpare", "dev")
	require.Error(t, err)

	// The admin accepts what answers now; approvals resume. The spare's
	// threads (none here) would stay bound to nSpare, which no name reaches.
	code, body, _ = f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{"spare.tail0000.ts.net"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	_, err = f.chat.DialTarget(t.Context(), "node:nSpare", "dev")
	require.Error(t, err, "the old identity is reached by no name now")
}

// requireNoCreationOn checks no thread exists on target and nothing was
// claimed there.
func (f *chatFix) requireNoCreationOn(target string) {
	f.t.Helper()
	ts, err := f.mem.ListThreads(context.Background(), storeAll)
	require.NoError(f.t, err)
	for _, th := range ts {
		require.NotEqual(f.t, target, th.Machine, "a thread was created on %s", target)
	}
	_, claimed, err := f.mem.ClaimMachineAccount(context.Background(), target, "uid-dev", "probe@example.com")
	require.NoError(f.t, err)
	require.True(f.t, claimed, "a claim on %s was left behind", target)
}

// The same retarget while the quarantine cannot be recorded (the identity
// save fails, or the policy bump does): the fail-closed latch keeps
// approvals off and the target unusable although the record on disk still
// says trusted; once persistence works, the next verification records the
// quarantine and lifts the latch, and an admin's acceptance resumes
// approvals.
func TestAQuarantineThatCannotBeRecordedFailsClosed(t *testing.T) {
	for _, c := range []struct {
		name   string
		break_ func(f *chatFix)
		mend   func(f *chatFix)
	}{
		{"the identity save fails", func(f *chatFix) {
			httpapi.SetSaveIDErr(f.chat, func(m setup.MachineID) error {
				if m.Changed {
					return errors.New("fake: disk full")
				}
				return nil
			})
		}, func(f *chatFix) { httpapi.SetSaveIDErr(f.chat, nil) }},
		{"the policy bump fails", func(f *chatFix) {
			f.db.setHooks(nil, nil, errors.New("fake: disk full"))
		}, func(f *chatFix) { f.db.setHooks(nil, nil, nil) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newChatFix(t, fixOpts{})
			phone := f.bootstrap()
			f.verifyAll(phone)
			c.break_(f)
			f.ident.set("spare.tail0000.ts.net", "nImposter")
			code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
			require.Equalf(t, http.StatusConflict, code, "%s", body)
			require.Zero(t, f.targets.sentTo("node:nSpare"))
			require.False(t, f.recorded("spare.tail0000.ts.net").Changed, "the quarantine could not be recorded")
			require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "the latch keeps approvals off")
			require.False(t, f.mayMint(rootPhone))
			_, err := f.chat.DialTarget(t.Context(), "node:nSpare", "dev")
			require.Error(t, err, "the latched target is unusable")
			code, _, _ = f.call(rootPhone, "POST", "/api/threads", map[string]string{"machine": "spare", "cwd": "/w", "agent": "claude"}, phone)
			require.Equal(t, http.StatusConflict, code)

			// Persistence works again: the next verification records the
			// quarantine, which replaces the latch.
			c.mend(f)
			f.verifyAll(phone)
			require.True(t, f.recorded("spare.tail0000.ts.net").Changed)
			require.Equal(t, agent.ApprovalPaused, f.approval(rootPhone, phone), "the recorded quarantine")
			code, body, _ = f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{"spare.tail0000.ts.net"}}, phone)
			require.Equalf(t, http.StatusOK, code, "%s", body)
			require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone), "recovered")
		})
	}
}

// Every alias of one node resolves to one key, and is dialled and checked
// as that key.
func TestAliasesResolveToOneCheckedKey(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.ident.set("100.64.0.2", "nBox")
	f.ident.set("box-alias.example.com", "nBox")
	for _, typed := range []string{"100.64.0.2", "box-alias.example.com", "BOX"} {
		th := f.createThread(rootPhone, "", map[string]string{"machine": typed, "sshUser": "dev", "name": "a-" + typed})
		require.Equal(t, "node:nBox", th.Machine, typed)
	}
	require.Equal(t, 3, f.targets.sentTo("node:nBox"), "each resolution used a checked connection to the key")
	conn, err := f.chat.DialTarget(t.Context(), "node:nBox", "dev")
	require.NoError(t, err)
	require.Equal(t, "box.tail0000.ts.net", conn.Host, "the setup machine's name is dialled for the key")
	conn.Close()
}

// ---- contract follow-ups ----

// The approval state of the hello frame, for each state and across the
// transitions between them on one open socket.
func TestTheApprovalStateFollowsEveryTransition(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	phone := f.bootstrap()
	f.verifyAll(phone)

	// The socket followed through the transitions, opened first so its
	// approval ticker is the first one made.
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	tick := <-f.capsTickers
	require.Equal(t, agent.ApprovalHere, w.hello.Capabilities.Approval)

	require.Equal(t, agent.ApprovalHere, f.approval(rootPhone, phone))
	require.Equal(t, agent.ApprovalConfirm, f.approval(rootPhone, ""))
	require.Equal(t, agent.ApprovalOtherDevice, f.approval(rootBox, ""), "a worker")
	require.Equal(t, agent.ApprovalEnrol, f.approval(alicePhone, ""), "not enrolled: a member may enrol it")

	// A machine answers as another node: paused, on the next tick.
	f.ident.set("spare.tail0000.ts.net", "nImposter")
	f.verifyAll(phone)
	tick <- f.clock.Now()
	h := w.nextHello().Capabilities
	require.Equal(t, agent.ApprovalPaused, h.Approval)
	require.False(t, h.ApproveHere)

	// Accepted: here again.
	code, body, _ := f.call(rootPhone, "POST", "/api/chat/machines/verify", map[string]any{"accept": []string{"spare.tail0000.ts.net"}}, phone)
	require.Equalf(t, http.StatusOK, code, "%s", body)
	tick <- f.clock.Now()
	h = w.nextHello().Capabilities
	require.Equal(t, agent.ApprovalHere, h.Approval)
	require.True(t, h.ApproveHere)

	// The session ends: confirm.
	f.clock.advance(12 * time.Hour)
	tick <- f.clock.Now()
	require.Equal(t, agent.ApprovalConfirm, w.nextHello().Capabilities.Approval)
}

// "Confirm it is you": from an enrolled device with no session the page
// posts to /api/chat/session (same origin, no body), gets the cookie, and a
// new socket says approval "here". Refusals carry the state the page shows.
func TestConfirmItIsYouThroughTheRealHandlers(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	f.bootstrap()
	f.verifyAll("")
	require.Equal(t, agent.ApprovalConfirm, f.approval(rootPhone, ""))

	code, body, resp := f.call(rootPhone, "POST", "/api/chat/session", nil, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	var ok map[string]int64
	require.NoError(t, json.Unmarshal(body, &ok))
	require.Positive(t, ok["expiresAt"])
	var cookie string
	for _, c := range resp.Cookies() {
		if c.Name == "papaya_chat_session" {
			cookie = c.Value
			require.True(t, c.HttpOnly)
			require.True(t, c.Secure)
			require.Equal(t, http.SameSiteStrictMode, c.SameSite)
		}
	}
	require.NotEmpty(t, cookie)
	w := f.dial(rootPhone, dialOpts{cookie: cookie})
	require.Equal(t, agent.ApprovalHere, w.hello.Capabilities.Approval)
	require.True(t, w.hello.Capabilities.ApproveHere)

	refusal := func(id ident) (int, map[string]string) {
		code, body, _ := f.call(id, "POST", "/api/chat/session", nil, "")
		var out map[string]string
		require.NoErrorf(t, json.Unmarshal(body, &out), "%s", body)
		require.NotEmpty(t, out["error"], "the page shows the error")
		return code, out
	}
	code, out := refusal(alicePhone)
	require.Equal(t, http.StatusForbidden, code, "not enrolled")
	require.Equal(t, "not_enrolled", out["code"])
	f.enrol(rootPhone, cookie, rootBox.node)
	code, out = refusal(rootBox)
	require.Equal(t, http.StatusForbidden, code, "an enrolled worker")
	require.Equal(t, "worker", out["code"])
	f.ident.set("spare.tail0000.ts.net", "nImposter")
	f.verifyAll(cookie)
	code, out = refusal(rootPhone)
	require.Equal(t, http.StatusConflict, code, "paused")
	require.Equal(t, "paused", out["code"])

	// Without the page's Origin it is refused before anything.
	code, body, _ = f.callOrigin(rootPhone, "POST", "/api/chat/session", nil, "", false)
	require.Equal(t, http.StatusForbidden, code)
	require.JSONEq(t, `{"error":"this needs the Papaya page","code":"forbidden"}`, string(body))
}

// A command.status whose receipt lookup fails answers state error, never an
// ack.
func TestCommandStatusLookupFailureIsAnError(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	w := f.dial(rootPhone, dialOpts{})
	f.db.failReceipts(errors.New("fake: disk unreadable"))
	st := w.status("c-1")
	require.Equal(t, agent.StatusError, st.State)
	require.Nil(t, st.Ack)
	require.NotEmpty(t, st.Error)
	f.db.failReceipts(nil)
	require.Equal(t, noneStatus("c-1"), w.status("c-1"))
}

// ---- SHOULD: the claim journal keeps what it could not reconcile ----

// A claim journalled before a crash; at the restart the reconciliation's
// read of the threads fails once: the entry stays, and the retry finds it.
func TestAFailedReconciliationKeepsTheClaimForTheRetry(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	require.NoError(t, httpapi.JournalClaim(f.chat, "node:nBox", "node:nBox", "uid-dev", root))

	// The restart: a new Chat over the same store and state directory.
	restarted := httpapi.NewChat(httpapi.ChatOptions{Store: f.db, Manager: f.mgr, Now: f.clock.Now, StateDir: f.stateDir, EnrolledApprovals: true})
	t.Cleanup(func() { restarted.Close() })
	f.db.failNextList(errors.New("fake: database busy"))
	_, err := restarted.CheckClaims(t.Context())
	require.Error(t, err)

	stranded, err := restarted.CheckClaims(t.Context())
	require.NoError(t, err)
	require.Equal(t, []httpapi.StrandedClaim{{Machine: "node:nBox", Key: "node:nBox", Account: "uid-dev", Owner: root}}, stranded)
	again, err := restarted.CheckClaims(t.Context())
	require.NoError(t, err)
	require.Empty(t, again, "reconciled once, then gone")
}
