package voice

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/martoast/papaya/internal/hub"
)

// Live is the OpenAI GPT-Live driver: WebRTC from the browser through the
// hub's SDP proxy (POST /v1/live/sessions), client delegation, and a sideband
// socket (/v1/live/sessions/{id}/attach) the hub uses to hear transcripts and
// delegations and to answer them.
type Live struct {
	KeyFile string // a file holding the API key; read for each call, never logged
	Model   string // default gpt-live-1.1
	Voice   string // default marin
	BaseURL string // default https://api.openai.com
	WSURL   string // default wss://api.openai.com
	HTTP    *http.Client
	Dialer  *websocket.Dialer
}

func (l *Live) key() (string, error) {
	if l == nil || l.KeyFile == "" {
		return "", ErrOff
	}
	b, err := os.ReadFile(l.KeyFile)
	if err != nil {
		return "", ErrOff
	}
	k := strings.TrimSpace(string(b))
	if k == "" {
		return "", ErrOff
	}
	return k, nil
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// sessionConfig is the GPT-Live session the hub opens.
func (l *Live) sessionConfig(o Options) map[string]any {
	return map[string]any{
		"model":        or(l.Model, "gpt-live-1.1"),
		"instructions": o.Instructions,
		"audio":        map[string]any{"output": map[string]any{"voice": or(l.Voice, "marin")}},
		"delegation":   map[string]any{"type": "client"},
	}
}

// Start implements Driver.
func (l *Live) Start(ctx context.Context, sdpOffer string, o Options) (Call, string, error) {
	key, err := l.key()
	if err != nil {
		return nil, "", err
	}
	body, _ := json.Marshal(map[string]any{
		"session":   l.sessionConfig(o),
		"transport": map[string]any{"type": "webrtc", "sdp": sdpOffer},
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, or(l.BaseURL, "https://api.openai.com")+"/v1/live/sessions", bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	hc := l.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("could not reach the voice provider: %w", errors.Unwrap(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode/100 != 2 {
		return nil, "", fmt.Errorf("the voice provider refused the call (%d): %s", resp.StatusCode, providerError(raw))
	}
	var out struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
		Transport struct {
			SDP string `json:"sdp"`
		} `json:"transport"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Session.ID == "" || out.Transport.SDP == "" {
		return nil, "", errors.New("the voice provider's answer was not understood")
	}
	c, err := l.attach(ctx, key, out.Session.ID)
	if err != nil {
		l.hangup(key, out.Session.ID)
		return nil, "", err
	}
	if o.Context != "" {
		_ = c.Know(ctx, "", o.Context)
	}
	return c, out.Transport.SDP, nil
}

// providerError is the provider's error message, clipped; never the request.
func providerError(raw []byte) string {
	var e struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error.Message != "" {
		m := e.Error.Message
		if len(m) > 300 {
			m = m[:300]
		}
		return m
	}
	return "no reason given"
}

// hangup ends a session whose sideband never attached.
func (l *Live) hangup(key, id string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, or(l.BaseURL, "https://api.openai.com")+"/v1/live/sessions/"+id+"/hangup", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if resp, err := http.DefaultClient.Do(req); err == nil {
		resp.Body.Close()
	}
}

func (l *Live) attach(ctx context.Context, key, id string) (*liveCall, error) {
	d := l.Dialer
	if d == nil {
		d = &websocket.Dialer{HandshakeTimeout: 15 * time.Second}
	}
	conn, resp, err := hub.DialSocket(ctx, d, or(l.WSURL, "wss://api.openai.com")+"/v1/live/sessions/"+id+"/attach", http.Header{"Authorization": {"Bearer " + key}}, hub.SocketOptions{MaxMessageBytes: 4 << 20})
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return nil, fmt.Errorf("could not attach to the call (%d)", code)
	}
	return newLiveCall(id, conn), nil
}

// wsConn is what a liveCall needs of a socket (hub.Socket; a test fakes it).
// Writes go through the hub's single write pump.
type wsConn interface {
	Send(v any) bool
	Incoming() <-chan []byte
	Close()
}

type liveCall struct {
	id     string
	conn   wsConn
	events chan Event

	// The reader's state.
	who      string          // who spoke last
	utter    strings.Builder // the current utterance
	asked    strings.Builder // the caller's words since the last delegation
	ended    bool
	closeOne sync.Once
}

func newLiveCall(id string, conn wsConn) *liveCall {
	c := &liveCall{id: id, conn: conn, events: make(chan Event, 256)}
	go c.read()
	return c
}

func (c *liveCall) ID() string           { return c.id }
func (c *liveCall) Events() <-chan Event { return c.events }

func eventID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "pp_" + hex.EncodeToString(b[:])
}

// maxAppend keeps one append under the provider's 500-token limit.
const maxAppend = 1800

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	cut := strings.LastIndexAny(s[:n], ".!?\n")
	if cut < n/2 {
		cut = n
	}
	return strings.TrimSpace(s[:cut]) + "…"
}

func (c *liveCall) send(v map[string]any) error {
	if !c.conn.Send(v) {
		return errors.New("the call's connection is closed")
	}
	return nil
}

func (c *liveCall) appendEvent(kind, delegation, text string) error {
	var d any
	if delegation != "" {
		d = delegation
	}
	return c.send(map[string]any{"type": kind, "event_id": eventID(), "delegation_id": d, "content": clip(text, maxAppend)})
}

func (c *liveCall) Say(_ context.Context, delegation, text string) error {
	return c.appendEvent("session.commentary.append", delegation, text)
}

func (c *liveCall) Know(_ context.Context, delegation, text string) error {
	return c.appendEvent("session.thinking.append", delegation, text)
}

func (c *liveCall) End(context.Context) error {
	err := c.send(map[string]any{"type": "session.close"})
	// The reader ends on session.closed; close the socket if it never comes.
	go func() {
		time.Sleep(5 * time.Second)
		c.conn.Close()
	}()
	return err
}

func (c *liveCall) emit(e Event) {
	select {
	case c.events <- e:
	default: // a stalled reader of events loses captions, never the call
	}
}

// finish ends the current utterance.
func (c *liveCall) finish() {
	if c.who != "" && c.utter.Len() > 0 {
		c.emit(Event{Kind: EventCaption, Who: c.who, Text: strings.TrimSpace(c.utter.String()), Final: true})
	}
	c.utter.Reset()
	c.who = ""
}

func (c *liveCall) caption(who, delta string) {
	if c.who != who {
		c.finish()
		c.who = who
		if who == WhoAgent {
			c.emit(Event{Kind: EventState, State: "speaking"})
		} else {
			c.emit(Event{Kind: EventState, State: "listening"})
		}
	}
	c.utter.WriteString(delta)
	if who == WhoYou {
		c.asked.WriteString(delta)
	}
	c.emit(Event{Kind: EventCaption, Who: who, Text: strings.TrimSpace(c.utter.String())})
}

func (c *liveCall) read() {
	defer func() {
		c.finish()
		if !c.ended {
			c.emit(Event{Kind: EventEnded, Reason: "disconnected"})
		}
		c.closeOne.Do(func() { close(c.events) })
		c.conn.Close()
	}()
	for {
		msg, ok := <-c.conn.Incoming()
		if !ok {
			return
		}
		var m struct {
			Type       string `json:"type"`
			Delta      string `json:"delta"`
			Reason     string `json:"reason"`
			Delegation struct {
				ID string `json:"id"`
			} `json:"delegation"`
			Usage struct {
				Seconds float64 `json:"seconds"`
			} `json:"usage"`
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal(msg, &m) != nil {
			continue
		}
		switch m.Type {
		case "session.input_transcript.delta":
			c.caption(WhoYou, m.Delta)
		case "session.output_transcript.delta":
			c.caption(WhoAgent, m.Delta)
		case "session.delegation.created":
			c.finish()
			asked := strings.TrimSpace(c.asked.String())
			c.asked.Reset()
			c.emit(Event{Kind: EventDelegate, Delegation: m.Delegation.ID, Text: asked})
		case "session.paused":
			c.finish()
			c.emit(Event{Kind: EventState, State: "paused"})
		case "session.resumed":
			c.emit(Event{Kind: EventState, State: "listening"})
		case "session.usage.updated":
			c.emit(Event{Kind: EventState, Seconds: m.Usage.Seconds})
		case "error":
			c.emit(Event{Kind: EventError, Text: clip(m.Error.Message+" "+m.Error.Code, 300)})
		case "session.closed":
			c.finish()
			c.ended = true
			c.emit(Event{Kind: EventEnded, Reason: or(m.Reason, "closed"), Seconds: m.Usage.Seconds})
			return
		}
	}
}
