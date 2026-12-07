package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/voice"
)

func fastVoice(t *testing.T) {
	httpapi.SetVoiceTiming(20*time.Millisecond, 50*time.Millisecond)
	t.Cleanup(func() { httpapi.SetVoiceTiming(time.Second, 5*time.Second) })
}

func instructedWith(c *fakeCall, part string) bool {
	for _, k := range c.instructions() {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

func knownWith(c *fakeCall, part string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range c.known {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

// During a call the voice is told, unprompted, when an agent starts and
// finishes; it knows which chat the person opens on screen; the next call
// opens with what changed since this one.
func TestVoiceSpeaksUpKnowsTheScreenAndBriefs(t *testing.T) {
	fastVoice(t)
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: holdAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	builder := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "builder", "cwd": "/work/b"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})

	code, callID := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	require.Contains(t, call.opts.Instructions, "Personality:")
	require.Eventually(t, func() bool { return knownWith(call, "Status of the person's sessions") }, 5*time.Second, 10*time.Millisecond)
	require.False(t, knownWith(call, "Since the person's last call"), "no last call yet")

	// The builder starts: not worth interrupting for.
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "HOLD and build"})
	require.True(t, ack.OK, "%s", ack.raw)

	// The person opens the builder's chat: known.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": builder.ID})
	require.Eventually(t, func() bool { return knownWith(call, "the chat builder open on screen") }, 5*time.Second, 10*time.Millisecond)

	// The builder finishes (stopped): told.
	ack = w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": builder.ID})
	require.True(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return instructedWith(call, "builder ended its turn") }, 5*time.Second, 10*time.Millisecond, "%v", call.instructions())
	require.False(t, instructedWith(call, "started working"), "a start interrupted the call")

	// Hang up; the builder works again; the next call opens with that.
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	ack = w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "HOLD again"})
	require.True(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		for _, r := range f.runsOf(builder.ID) {
			if r.Status == agent.RunRunning {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)
	code, _ = f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	next := fv.last()
	require.Eventually(t, func() bool { return knownWith(next, "Since the person's last call") }, 5*time.Second, 10*time.Millisecond)
	require.True(t, knownWith(next, "builder started working"))
}

// "That's all, thanks": a short goodbye, then the hub hangs up. A request
// made on the call is remembered for the next one.
func TestVoiceEndsWhenThePersonIsDoneAndRemembers(t *testing.T) {
	fastVoice(t)
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	code, _ := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	require.Len(t, call.opts.Checks, 2)

	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "tell the builder to run the tests"}
	f.waitVoiceRun(cond.ID, 1)

	call.events <- voice.Event{Kind: voice.EventCheck, Check: "ends_call", Probability: 0.6}
	time.Sleep(100 * time.Millisecond)
	require.False(t, instructedWith(call, "goodbye"), "a weak signal ended the call")
	call.events <- voice.Event{Kind: voice.EventCheck, Check: "ends_call", Probability: 0.95}
	require.Eventually(t, func() bool { return instructedWith(call, "goodbye") }, 5*time.Second, 10*time.Millisecond)
	require.False(t, call.hasEnded(), "hung up before the goodbye")
	time.Sleep(600 * time.Millisecond)
	call.events <- voice.Event{Kind: voice.EventCaption, Who: voice.WhoAgent, Text: "Talk soon.", Final: true}
	require.Eventually(t, call.hasEnded, 5*time.Second, 10*time.Millisecond)

	code, _ = f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	next := fv.last()
	require.Eventually(t, func() bool { return knownWith(next, `"tell the builder to run the tests"`) }, 5*time.Second, 10*time.Millisecond)
}

// With the person's opt-in readout, the voice knows what each agent last
// said (instant answers); without it, names and states only.
func TestVoiceReadoutIsOptIn(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	b := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "builder", "cwd": "/work/b"})
	w := f.dial(rootPhone, dialOpts{cookie: phone})
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": b.ID, "text": "build it"})
	require.True(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool {
		r := f.runsOf(b.ID)
		return len(r) == 1 && r[0].Status == agent.RunCompleted
	}, 10*time.Second, 10*time.Millisecond)

	code, callID := f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call := fv.last()
	require.Eventually(t, func() bool { return knownWith(call, "Status of the person's sessions") }, 5*time.Second, 10*time.Millisecond)
	require.False(t, knownWith(call, "last said"), "the readout is off by default")
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)

	// A hub-wide "1" or another person's login is no opt-in.
	for _, v := range []string{"1", alice} {
		t.Setenv("PAPAYA_VOICE_READOUT", v)
		code, callID = f.startCall(rootPhone, phone, cond.ID)
		require.Equal(t, http.StatusOK, code)
		c := fv.last()
		require.Eventually(t, func() bool { return knownWith(c, "Status of the person's sessions") }, 5*time.Second, 10*time.Millisecond)
		require.False(t, knownWith(c, "last said"), "readout for %q", v)
		code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+callID, nil, phone)
		require.Equal(t, http.StatusNoContent, code)
	}
	t.Setenv("PAPAYA_VOICE_READOUT", alice+", "+root)
	code, _ = f.startCall(rootPhone, phone, cond.ID)
	require.Equal(t, http.StatusOK, code)
	call = fv.last()
	require.Eventually(t, func() bool { return knownWith(call, "what each agent last said") }, 5*time.Second, 10*time.Millisecond)
	require.True(t, knownWith(call, "done: "), "the builder's last words are known")
}
