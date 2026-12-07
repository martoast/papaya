package httpapi_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/httpapi"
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
	require.NotContains(t, call.opts.Context, "Since the person's last call", "no last call yet")

	// The builder starts: told.
	ack := w.do(map[string]any{"type": agent.CmdMessageSend, "threadId": builder.ID, "text": "HOLD and build"})
	require.True(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return instructedWith(call, "builder started working") }, 5*time.Second, 10*time.Millisecond, "%v", call.instructions())

	// The person opens the builder's chat: known.
	w.send(map[string]any{"type": agent.CmdThreadSubscribe, "threadId": builder.ID})
	require.Eventually(t, func() bool { return knownWith(call, "the chat builder open on screen") }, 5*time.Second, 10*time.Millisecond)

	// The builder finishes (stopped): told.
	ack = w.do(map[string]any{"type": agent.CmdRunInterrupt, "threadId": builder.ID})
	require.True(t, ack.OK, "%s", ack.raw)
	require.Eventually(t, func() bool { return instructedWith(call, "builder finished") }, 5*time.Second, 10*time.Millisecond, "%v", call.instructions())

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
	require.Contains(t, fv.last().opts.Context, "Since the person's last call")
	require.Contains(t, fv.last().opts.Context, "builder started working")
}
