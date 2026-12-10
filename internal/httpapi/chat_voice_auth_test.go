package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/voice"
)

// Voice calls carry their device's authority, no more (reviews/conductor-integ-2ed56b7.md
// findings 1 and 2; Alex 2026-12-06 dropped the confirm card): a spoken
// request is sent at once as a voice run; the call's
// frames reach only that session; revocation, replacement and hang-up end
// the call behind a fence.

var rootTablet = ident{root, "nRootTablet", "roottablet"}

const testSDP = "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\n"

func (f *chatFix) startCall(id ident, cookie, threadID string) (int, string) {
	f.t.Helper()
	code, body, _ := f.call(id, "POST", "/api/chat/voice/session", map[string]string{"threadId": threadID, "sdp": testSDP}, cookie)
	var out struct{ CallID string }
	_ = json.Unmarshal(body, &out)
	return code, out.CallID
}

func frameMap(t *testing.T, fr frame) map[string]any {
	t.Helper()
	var m map[string]any
	require.NoError(t, json.Unmarshal(fr.raw, &m))
	return m
}

// allowVoice turns Conductor calls on or off for node, from the phone.
func (f *chatFix) allowVoice(cookie, node string, on bool) int {
	f.t.Helper()
	code, _, _ := f.call(rootPhone, "PUT", "/api/chat/voice/devices/"+node, map[string]bool{"on": on}, cookie)
	return code
}

// noFrame reads w for d and fails if a frame matches. It leaves w unusable
// (a read deadline passed): call it last on a socket.
func noFrame(t *testing.T, w *wsc, d time.Duration, bad func(frame) bool) {
	t.Helper()
	w.conn.SetReadDeadline(time.Now().Add(d))
	for {
		_, data, err := w.conn.ReadMessage()
		if err != nil {
			return
		}
		var fr frame
		require.NoError(t, json.Unmarshal(data, &fr))
		fr.raw = data
		require.Falsef(t, bad(fr), "an unexpected frame: %s", data)
	}
}

func (f *chatFix) runsOf(threadID string) []agent.Run {
	f.t.Helper()
	runs, err := f.mem.ListRuns(context.Background(), threadID)
	require.NoError(f.t, err)
	return runs
}

func spokenWith(c *fakeCall, prefix string) bool {
	for _, s := range c.spoken() {
		if strings.Contains(s, prefix) {
			return true
		}
	}
	return false
}

// waitVoiceRun waits until the Conductor has n runs and returns them.
func (f *chatFix) waitVoiceRun(threadID string, n int) []agent.Run {
	f.t.Helper()
	require.Eventually(f.t, func() bool { return len(f.runsOf(threadID)) >= n }, 10*time.Second, 10*time.Millisecond)
	return f.runsOf(threadID)
}

// The happy path (Alex, 2026-12-06: "it should just do the thing I asked"):
// a spoken request starts a voice run at once, with no card to confirm; a
// repeated delegation is sent once; a second device of the same person sees
// nothing of the call and cannot hang it up.
func TestVoiceSendsASpokenRequestAtOnce(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, rootTablet.node)
	tablet := f.mint(rootTablet)
	cond := createConductor(t, f, phone)
	wPhone := f.dial(rootPhone, dialOpts{cookie: phone})
	wTablet := f.dial(rootTablet, dialOpts{cookie: tablet})

	code, callID := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	require.NotContains(t, call.opts.Context, "last said", "the provider gets status fields only")

	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "summarise the day"}
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "summarise the day"}
	runs := f.waitVoiceRun(cond.ID, 1)
	require.Equal(t, agent.OriginVoice, runs[0].Origin)
	require.Eventually(t, func() bool { return spokenWith(call, "d1|Sent to the Conductor") }, 5*time.Second, 10*time.Millisecond, "%v", call.spoken())
	require.Eventually(t, func() bool { return spokenWith(call, "d1|The Conductor answered: done: ") }, 10*time.Second, 10*time.Millisecond, "%v", call.spoken())
	require.Len(t, f.runsOf(cond.ID), 1, "a repeated delegation was sent twice")

	// Another device of the same person cannot hang up; nor can the phone
	// without its session cookie.
	code, _, _ = f.call(rootTablet, "DELETE", "/api/chat/voice/"+callID, nil, tablet)
	require.Equal(t, http.StatusNotFound, code)
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, "")
	require.Equal(t, http.StatusNotFound, code)

	// Captions reach the call's session only.
	call.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoYou, Text: "private words", Final: true}
	wPhone.until(func(fr frame) bool { return fr.Type == "voice.caption" })
	noFrame(t, wTablet, 300*time.Millisecond, func(fr frame) bool { return strings.HasPrefix(fr.Type, "voice.") })

	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.True(t, call.hasEnded())
}

// The session that asked for the call is revoked while the provider sets
// it up: the call never starts, and the provider's side is hung up.
func TestVoiceSessionRevokedBeforeTheProviderAnswers(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	inSetup, release := make(chan struct{}), make(chan struct{})
	fv.started = func() {
		close(inSetup)
		<-release
	}
	done := f.asyncCall(rootPhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": cond.ID, "sdp": testSDP}, phone)
	<-inSetup
	code, _, _ := f.call(rootPhone, "DELETE", "/api/chat/session", nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	close(release)
	require.Equal(t, http.StatusForbidden, <-done)
	require.True(t, fv.last().hasEnded(), "the provider's call was left open")
}

// Revoked mid-call: a caption queued before the revocation is never
// written after it, the call ends, and the provider hears nothing more.
func TestVoiceRevocationMidCallIsAFence(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	httpapi.SetSocketBeforeWrite(f.chat, held.pass)
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	code, _ := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	spokenBefore := len(call.spoken())

	// A caption the writer has taken but not yet checked.
	held.armed.Store(true)
	call.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoAgent, Text: "after-the-fence", Final: true}
	<-held.entered
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/session", nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	release()

	require.Eventually(t, call.hasEnded, 5*time.Second, 10*time.Millisecond, "the call outlived the revocation")
	require.Len(t, call.spoken(), spokenBefore, "the provider was given something after the revocation")
	require.Empty(t, f.runsOf(cond.ID))
	noFrame(t, w, 300*time.Millisecond, func(fr frame) bool { return strings.Contains(string(fr.raw), "after-the-fence") })
}

// Hang-up: the device is told the call ended by the person.
func TestVoiceHangUpEndsTheCall(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	code, callID := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()

	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	state := frameMap(t, w.until(func(fr frame) bool { return fr.Type == "voice.state" && strings.Contains(string(fr.raw), `"ended"`) }))
	require.Equal(t, "you", state["reason"])
	require.True(t, call.hasEnded())
	require.Empty(t, f.runsOf(cond.ID))
}

// A request decided before the hang-up is still sent after it; its answer
// is not spoken to a call that has ended.
func TestVoiceSendFinishesAfterHangUp(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	held := newGateOnce()
	release := held.releaseOnTestEnd(t)
	httpapi.SetCommitGateWait(f.chat, held.pass)
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	code, callID := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()

	held.armed.Store(true)
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "summarise the day"}
	<-held.entered // the send is decided, about to commit
	hung := f.asyncCall(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Eventually(t, call.hasEnded, 5*time.Second, 10*time.Millisecond)
	release()
	require.Equal(t, http.StatusNoContent, <-hung)
	runs := f.waitVoiceRun(cond.ID, 1)
	require.Equal(t, agent.OriginVoice, runs[0].Origin)
	f.waitRun(runs[0].ID, agent.RunCompleted)
	require.False(t, spokenWith(call, "The Conductor answered"), "an ended call was spoken to")
}

// A call from another device replaces the first: the first ends and its id
// is gone; the second's frames reach only its own device.
func TestVoiceReplacementEndsTheFirstCall(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	f.enrol(rootPhone, phone, rootTablet.node)
	tablet := f.mint(rootTablet)
	cond := createConductor(t, f, phone)
	wPhone := f.dial(rootPhone, dialOpts{cookie: phone})
	wTablet := f.dial(rootTablet, dialOpts{cookie: tablet})

	code, first := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	firstCall := fv.last()
	// The hang-up of the first and its replacement, at once.
	hung := f.asyncCall(rootPhone, "DELETE", "/api/chat/voice/"+first, nil, phone)
	code, second := f.startCall(rootTablet, tablet, cond.ID)
	require.Equal(t, http.StatusOK, code)
	code = <-hung
	require.Contains(t, []int{http.StatusNoContent, http.StatusNotFound}, code)
	require.True(t, firstCall.hasEnded())
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+first, nil, phone)
	require.Equal(t, http.StatusNotFound, code, "the replaced call is gone")

	secondCall := fv.last()
	require.False(t, secondCall.hasEnded())
	secondCall.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoYou, Text: "status please", Final: true}
	wTablet.until(func(fr frame) bool { return fr.Type == "voice.caption" })
	noFrame(t, wPhone, 300*time.Millisecond, func(fr frame) bool { return fr.Type == "voice.caption" })
	code, _, _ = f.call(rootTablet, "DELETE", "/api/chat/voice/"+second, nil, tablet)
	require.Equal(t, http.StatusNoContent, code)
}

// A call from a device that runs agents (here the machine "box"), as from
// Alex's MacBook (2026-12-06): it starts like any call, what it sends
// carries that device's authority, never a person's, and only the person
// turns its calls on or off.
func TestVoiceCallFromADeviceThatRunsAgents(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)

	// Off until the person turns calls on for that computer, from an
	// enrolled device; the computer itself cannot.
	code, body, _ := f.call(rootBox, "POST", "/api/chat/voice/session", map[string]string{"threadId": cond.ID, "sdp": testSDP}, "")
	require.Equalf(t, http.StatusForbidden, code, "%s", body)
	require.Contains(t, string(body), "voice_off")
	code, _, _ = f.call(rootBox, "PUT", "/api/chat/voice/devices/"+rootBox.node, map[string]bool{"on": true}, "")
	require.Equal(t, http.StatusForbidden, code, "a computer that runs agents turned its own calls on")
	require.Equal(t, http.StatusNoContent, f.allowVoice(phone, rootBox.node, true))

	code, callID := f.startCall(rootBox, "", cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "check the build"}
	runs := f.waitVoiceRun(cond.ID, 1)
	require.Equal(t, agent.OriginVoice, runs[0].Origin)
	require.NotEqual(t, store.AuthorityPerson, runs[0].Decider.Authority, "a worker device's send never carries a person's authority")

	// The phone is another device: it cannot hang this call up.
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Equal(t, http.StatusNotFound, code)

	// A device of another person cannot start a call on this Conductor.
	code, _ = f.startCall(alicePhone, "", cond.ID)
	require.NotEqual(t, http.StatusOK, code)

	// Turning calls off from the phone ends the live call on that computer.
	require.Equal(t, http.StatusNoContent, f.allowVoice(phone, rootBox.node, false))
	require.Eventually(t, call.hasEnded, 5*time.Second, 10*time.Millisecond, "the call outlived its device's permission")
	code, _ = f.startCall(rootBox, "", cond.ID)
	require.Equal(t, http.StatusForbidden, code)
}

// Sol's review of 271f8e9: a call from a device with no person session never
// replaces one opened on an enrolled device, and such calls are rate limited
// before the provider is contacted.
func TestWorkerCallsCannotEvictAndAreRateLimited(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	require.Equal(t, http.StatusNoContent, f.allowVoice(phone, rootBox.node, true))

	code, phoneCall := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	code, _ = f.startCall(rootBox, "", cond.ID)
	require.Equal(t, http.StatusConflict, code, "a worker call replaced the phone's call")
	require.False(t, fv.last().hasEnded(), "the phone's call was ended")
	before := len(fv.calls)

	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+phoneCall, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	ok := 0
	const perHour = 6 // voiceToklessPerHour
	for range perHour + 2 {
		c, _ := f.startCall(rootBox, "", cond.ID)
		if c == http.StatusOK {
			ok++
		} else {
			require.Equal(t, http.StatusTooManyRequests, c)
		}
	}
	require.Equal(t, perHour, ok)
	fv.mu.Lock()
	n := len(fv.calls)
	fv.mu.Unlock()
	require.Equal(t, before+ok, n, "a refused start still reached the provider")
}

// Alex, 2026-12-06: "set it all up for me". A device that runs no agents (a
// phone, not enrolled) calls with no setup at all; a Papaya machine still
// needs calls turned on, which the hub host's operator can do
// (papaya voice-calls on) as well as an enrolled device.
func TestCallsNeedNoSetupOffMachinesAndTheOperatorTurnsMachinesOn(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)

	code, _ := f.startCall(rootTablet, "", cond.ID)
	require.Equal(t, http.StatusOK, code, "a phone that runs no agents was refused a call")

	code, _ = f.startCall(rootBox, "", cond.ID)
	require.Equal(t, http.StatusForbidden, code, "a machine called before calls were turned on")

	op := f.operatorServer()
	put := func(body map[string]any) int {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest("PUT", op.URL+"/operator/voice/devices", bytes.NewReader(b))
		res, err := op.Client().Do(req)
		require.NoError(t, err)
		res.Body.Close()
		return res.StatusCode
	}
	require.Equal(t, http.StatusNotFound, put(map[string]any{"login": root, "machine": "nowhere", "on": true}))
	require.Equal(t, http.StatusNoContent, put(map[string]any{"login": root, "machine": "box", "on": true}))
	code, _ = f.startCall(rootBox, "", cond.ID)
	require.Equal(t, http.StatusOK, code)
}

// With any device approving (the default), the person calls the Conductor
// from a device with no session while another machine is offline.
func TestVoiceCallFromAnyDeviceWhileAMachineIsOffline(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv, anyDevice: true})
	f.verifyAll("")
	cond := createConductor(t, f, "")
	f.ident.setFail(spareHost, true) // offline when the hub restarts
	f.restart()
	f.server(rootPhone)
	f.startupDone()
	code, _ := f.startCall(rootPhone, "", cond.ID)
	require.Equal(t, http.StatusOK, code)
}
