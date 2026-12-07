package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/voice"
)

// fakeVoice is a voice provider: the test plays what the caller says.
type fakeVoice struct {
	mu    sync.Mutex
	calls []*fakeCall
	// started, when set, is called before Start returns (the provider's
	// setup taking its time).
	started func()
}

func (v *fakeVoice) Start(_ context.Context, sdp string, o voice.Options) (voice.Call, string, error) {
	v.mu.Lock()
	c := &fakeCall{id: fmt.Sprintf("live_%d", len(v.calls)+1), events: make(chan voice.Event, 16), opts: o}
	v.calls = append(v.calls, c)
	hook := v.started
	v.mu.Unlock()
	if hook != nil {
		hook()
	}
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
	known  []string
	ended  bool
	// instructed: what Instruct was given.
	instructed []string
	once       sync.Once
}

func (c *fakeCall) ID() string                 { return c.id }
func (c *fakeCall) Events() <-chan voice.Event { return c.events }
func (c *fakeCall) Say(_ context.Context, d, text string) error {
	c.mu.Lock()
	c.said = append(c.said, d+"|"+text)
	c.mu.Unlock()
	return nil
}
func (c *fakeCall) Know(_ context.Context, d, text string) error {
	c.mu.Lock()
	c.known = append(c.known, d+"|"+text)
	c.mu.Unlock()
	return nil
}
func (c *fakeCall) Instruct(_ context.Context, text string) error {
	c.mu.Lock()
	c.instructed = append(c.instructed, text)
	c.mu.Unlock()
	return nil
}
func (c *fakeCall) instructions() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.instructed...)
}
func (c *fakeCall) hasEnded() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ended
}
func (c *fakeCall) End(context.Context) error {
	c.mu.Lock()
	c.ended = true
	c.mu.Unlock()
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

func TestVoiceOffWithoutADriver(t *testing.T) {
	f := newChatFix(t, fixOpts{script: echoAgent()})
	phone := f.bootstrap()
	cond := createConductor(t, f, phone)
	code, _, _ := f.call(rootPhone, "POST", "/api/chat/voice/session", map[string]string{"threadId": cond.ID, "sdp": "v=0\r\n"}, phone)
	require.Equal(t, http.StatusServiceUnavailable, code)
}
