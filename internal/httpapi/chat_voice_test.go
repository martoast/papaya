package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/voice"
)

// fakeVoice is a voice provider: the test plays what the caller says.
type fakeVoice struct {
	mu    sync.Mutex
	calls []*fakeCall
}

func (v *fakeVoice) Start(_ context.Context, sdp string, o voice.Options) (voice.Call, string, error) {
	c := &fakeCall{id: "live_test", events: make(chan voice.Event, 16), opts: o}
	v.mu.Lock()
	v.calls = append(v.calls, c)
	v.mu.Unlock()
	return c, "v=0 answer", nil
}

func (v *fakeVoice) last() *fakeCall {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.calls[len(v.calls)-1]
}

type fakeCall struct {
	id     string
	events chan voice.Event
	opts   voice.Options
	mu     sync.Mutex
	said   []string
	once   sync.Once
}

func (c *fakeCall) ID() string                 { return c.id }
func (c *fakeCall) Events() <-chan voice.Event { return c.events }
func (c *fakeCall) Say(_ context.Context, d, text string) error {
	c.mu.Lock()
	c.said = append(c.said, d+"|"+text)
	c.mu.Unlock()
	return nil
}
func (c *fakeCall) Know(context.Context, string, string) error { return nil }
func (c *fakeCall) End(context.Context) error {
	c.once.Do(func() {
		c.events <- voice.Event{Kind: voice.EventEnded, Reason: "close_requested"}
		close(c.events)
	})
	return nil
}
func (c *fakeCall) spoken() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.said...)
}

func createConductor(t *testing.T, f *chatFix, cookie string) agent.Thread {
	t.Helper()
	code, body, _ := f.call(rootPhone, "POST", "/api/threads", map[string]any{"machine": "box", "agent": agent.KindClaude, "cwd": "/work/project", "conductor": true}, cookie)
	require.Equalf(t, http.StatusCreated, code, "create conductor: %s", body)
	var th agent.Thread
	require.NoError(t, json.Unmarshal(body, &th))
	require.True(t, th.Conductor)
	return th
}

func TestVoiceCallToTheConductor(t *testing.T) {
	fv := &fakeVoice{}
	f := newChatFix(t, fixOpts{script: echoAgent(), voice: fv})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	other := f.createThread(rootPhone, phone, map[string]string{"machine": "box", "name": "builder"})
	body := map[string]string{"threadId": cond.ID, "sdp": "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\n"}

	// Only the person, from an approved device, starts a call.
	for name, c := range map[string]struct {
		id     ident
		cookie string
	}{
		"a member":                       {alicePhone, ""},
		"a worker":                       {rootBox, ""},
		"a worker with the phone cookie": {rootBox, phone},
		"the phone without a session":    {rootPhone, ""},
	} {
		code, _, _ := f.call(c.id, "POST", "/api/chat/voice/session", body, c.cookie)
		require.Equalf(t, http.StatusForbidden, code, name)
	}
	// Only to a Conductor.
	code, out, _ := f.call(rootPhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": other.ID, "sdp": body["sdp"]}, phone)
	require.Equal(t, http.StatusConflict, code, string(out))

	code, out, _ = f.call(rootPhone, "POST", "/api/chat/voice/session", body, phone)
	require.Equal(t, http.StatusOK, code, string(out))
	var started struct{ CallID, SDP string }
	require.NoError(t, json.Unmarshal(out, &started))
	require.Equal(t, "live_test", started.CallID)
	require.Equal(t, "v=0 answer", started.SDP)
	call := fv.last()
	require.Contains(t, call.opts.Instructions, "Conductor")

	// What the person says goes to the Conductor as their message; its answer is spoken.
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d1", Text: "is builder done"}
	require.Eventually(t, func() bool {
		for _, s := range call.spoken() {
			if strings.HasPrefix(s, "d1|done: ") {
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "answer never spoken: %v", call.spoken())
	runs, err := f.mem.ListRuns(context.Background(), cond.ID)
	require.NoError(t, err)
	require.Len(t, runs, 1)
	require.Equal(t, agent.OriginVoice, runs[0].Origin)

	// Nothing heard: asked again, nothing sent.
	call.events <- voice.Event{Kind: voice.EventDelegate, Delegation: "d2", Text: "  "}
	require.Eventually(t, func() bool {
		for _, s := range call.spoken() {
			if strings.HasPrefix(s, "d2|") {
				return true
			}
		}
		return false
	}, 5*time.Second, 10*time.Millisecond)

	// Someone else cannot hang up the call; the person can, and the end is noted.
	code, _, _ = f.call(alicePhone, "DELETE", "/api/chat/voice/"+started.CallID, nil, "")
	require.NotEqual(t, http.StatusNoContent, code)
	code, _, _ = f.call(rootPhone, "DELETE", "/api/chat/voice/"+started.CallID, nil, phone)
	require.Equal(t, http.StatusNoContent, code)
	require.Eventually(t, func() bool {
		items, _, err := f.mem.ListItems(context.Background(), cond.ID, 50, "")
		if err != nil {
			return false
		}
		for _, it := range items {
			var n agent.Notice
			if it.Type == agent.ItemNotice && json.Unmarshal(it.Payload, &n) == nil && n.Cause == "voice_call" && strings.HasPrefix(n.Text, "Voice call · ") {
				return true
			}
		}
		return false
	}, 10*time.Second, 10*time.Millisecond, "call end never noted")
	runs, _ = f.mem.ListRuns(context.Background(), cond.ID)
	require.Len(t, runs, 1, "a call's end or an empty request started a run")
}

func TestVoiceOffWithoutADriver(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent()})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	code, _, _ := f.call(rootPhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": cond.ID, "sdp": "v=0\r\n"}, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
}
