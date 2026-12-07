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
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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

// maxKeyBytes bounds the key file.
const maxKeyBytes = 4 << 10

// ErrKeyFile is the refusal of a key file that is not a private regular
// file holding one key. It never says more about the file's content.
var ErrKeyFile = errors.New("the voice key file must be a private regular file (no access for others, writable by its owner only) holding one key")

// key reads the provider key, per call, from the operator's mounted file
// (reviews/conductor-integ-2ed56b7.md, key ruling): the path is resolved,
// the target must be a regular file that nobody but its owner (and group,
// read-only) may access, and the read is bounded. Anything else fails
// closed.
func (l *Live) key() (string, error) {
	if l == nil || l.KeyFile == "" {
		return "", ErrOff
	}
	return readKeyFile(l.KeyFile)
}

func readKeyFile(path string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ErrOff
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", ErrOff
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm()&0o037 != 0 || fi.Size() > maxKeyBytes {
		return "", ErrKeyFile
	}
	b, err := io.ReadAll(io.LimitReader(f, maxKeyBytes+1))
	if err != nil || len(b) > maxKeyBytes {
		return "", ErrKeyFile
	}
	k := strings.TrimSpace(string(b))
	if k == "" || strings.ContainsFunc(k, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return "", ErrKeyFile
	}
	return k, nil
}

func or(s, d string) string {
	if s == "" {
		return d
	}
	return s
}

// sessionConfig is the GPT-Live session the hub opens. What the model must
// know from the start (the overview) and what it does first (the greeting)
// are the session's initial input, so they are there before the first word
// (GPT-Live training, lessons 3-4); the checks are Decisions triggers on
// the model's own transcript (lesson 6).
func (l *Live) sessionConfig(o Options) map[string]any {
	cfg := map[string]any{
		"model":        or(l.Model, "gpt-live-1.1"),
		"instructions": o.Instructions,
		"audio":        map[string]any{"output": map[string]any{"voice": or(l.Voice, "marin")}},
		"delegation":   map[string]any{"type": "client"},
	}
	var input []any
	for _, text := range []string{o.Context, o.Opening} {
		if strings.TrimSpace(text) != "" {
			input = append(input, map[string]any{"type": "message", "role": "developer",
				"content": []any{map[string]any{"type": "input_text", "text": text}}})
		}
	}
	if len(input) > 0 {
		cfg["input"] = input
	}
	if len(o.Checks) > 0 {
		// One trigger per transcript watched: the model's speech, the
		// person's.
		var said, heard []any
		for _, c := range o.Checks {
			q := map[string]any{"type": "predicate", "name": c.Name, "instructions": c.Instructions}
			if c.OnPerson {
				heard = append(heard, q)
			} else {
				said = append(said, q)
			}
		}
		var triggers []any
		for _, t := range []struct {
			event string
			qs    []any
		}{{"session.output_transcript.delta", said}, {"session.input_transcript.delta", heard}} {
			if len(t.qs) > 0 {
				triggers = append(triggers, map[string]any{"type": "decisions", "event_type": t.event,
					"decisions": map[string]any{"questions": t.qs}})
			}
		}
		cfg["triggers"] = triggers
	}
	return cfg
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
	return c, out.Transport.SDP, nil
}

// providerError is the provider's error message, clipped; never the request.
// providerError is a provider error body in words safe for users and logs:
// the error's code only, never its message, which may quote the key or the
// session ("Incorrect API key provided: sk-…").
func providerError(raw []byte) string {
	var e struct {
		Error struct {
			Code string `json:"code"`
			Type string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil {
		if c := safeCode(or(e.Error.Code, e.Error.Type)); c != "" {
			return c
		}
	}
	return "no reason given"
}

// safeCode keeps an error code only if it looks like one (a short word of
// letters, digits, dots, dashes and underscores).
func safeCode(c string) string {
	if c == "" || len(c) > 64 {
		return ""
	}
	for _, r := range c {
		if !(r == '_' || r == '-' || r == '.' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return ""
		}
	}
	return c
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
	who   string          // who spoke last
	utter strings.Builder // the current utterance
	asked strings.Builder // the caller's words since the last delegation
	turns []string        // the call's last turns, for delegations

	sentMu    sync.Mutex
	sent      map[string]string // event id -> its type (the last 64)
	sentOrder []string
	ended     bool
	closeOne  sync.Once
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

// maxAppend bounds one append's content. GPT-Live answered invalid_value
// (param content) to a 1,800-character status board on the try-out; a few
// short sentences pass. Longer context is split (Know) or clipped.
const maxAppend = 600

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
	id := eventID()
	c.noteSent(id, kind)
	return c.send(map[string]any{"type": kind, "event_id": id, "delegation_id": d, "content": clip(text, maxAppend)})
}

// noteSent remembers what kind of event an id was (the last 64), so a
// provider error about one can say which.
func (c *liveCall) noteSent(id, kind string) {
	c.sentMu.Lock()
	defer c.sentMu.Unlock()
	if c.sent == nil {
		c.sent = map[string]string{}
	}
	c.sent[id] = kind
	c.sentOrder = append(c.sentOrder, id)
	if len(c.sentOrder) > 64 {
		delete(c.sent, c.sentOrder[0])
		c.sentOrder = c.sentOrder[1:]
	}
}

func (c *liveCall) sentKind(id string) string {
	c.sentMu.Lock()
	defer c.sentMu.Unlock()
	return c.sent[id]
}

func (c *liveCall) Say(_ context.Context, delegation, text string) error {
	return c.appendEvent("session.commentary.append", delegation, text)
}

func (c *liveCall) Know(_ context.Context, delegation, text string) error {
	// Context may be long (the status board): it goes in pieces, each
	// within maxAppend, split at line ends.
	for _, part := range splitAppend(text, maxAppend) {
		if err := c.appendEvent("session.thinking.append", delegation, part); err != nil {
			return err
		}
	}
	return nil
}

// splitAppend cuts text into pieces of at most n runes, at line ends where
// it can (a line longer than n is cut where it must be).
func splitAppend(text string, n int) []string {
	var out []string
	var cur []rune
	flush := func() {
		if s := strings.TrimSpace(string(cur)); s != "" {
			out = append(out, s)
		}
		cur = cur[:0]
	}
	for _, line := range strings.Split(text, "\n") {
		r := []rune(line)
		for len(r) > n {
			flush()
			out = append(out, string(r[:n]))
			r = r[n:]
		}
		if len(cur)+len(r)+1 > n {
			flush()
		}
		if len(cur) > 0 {
			cur = append(cur, '\n')
		}
		cur = append(cur, r...)
	}
	flush()
	return out
}

func (c *liveCall) Instruct(_ context.Context, text string) error {
	return c.appendEvent("session.instructions.append", "", text)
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
		text := strings.TrimSpace(c.utter.String())
		c.emit(Event{Kind: EventCaption, Who: c.who, Text: text, Final: true})
		c.remember(c.who, text)
	}
	c.utter.Reset()
	c.who = ""
}

// Transcript kept for delegations: the last turns, both sides.
const (
	keepTurns = 16
	keepRunes = 4000
)

func (c *liveCall) remember(who, text string) {
	name := "Person"
	if who == WhoAgent {
		name = "Voice"
	}
	c.turns = append(c.turns, name+": "+text)
	if len(c.turns) > keepTurns {
		c.turns = c.turns[len(c.turns)-keepTurns:]
	}
}

// transcript is the call so far (the kept turns), at most keepRunes, the
// most recent kept whole.
func (c *liveCall) transcript() string {
	out := strings.Join(c.turns, "\n")
	if r := []rune(out); len(r) > keepRunes {
		out = "…" + string(r[len(r)-keepRunes:])
	}
	return out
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
			Event struct {
				Type     string `json:"type"`
				Decision struct {
					Answers []struct {
						Type        string  `json:"type"`
						Name        string  `json:"name"`
						Probability float64 `json:"probability"`
					} `json:"answers"`
				} `json:"decision"`
			} `json:"event"`
			Error struct {
				Message string `json:"message"`
				Code    string `json:"code"`
				Param   string `json:"param"`
				EventID string `json:"event_id"`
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
			c.emit(Event{Kind: EventDelegate, Delegation: m.Delegation.ID, Text: asked, Context: c.transcript()})
		case "decision.event":
			// A check's answer (a Decisions trigger): one event per answer
			// of type predicate.
			for _, a := range m.Event.Decision.Answers {
				if m.Event.Type == "decision.completed" && a.Type == "predicate" && a.Name != "" {
					c.emit(Event{Kind: EventCheck, Check: a.Name, Probability: a.Probability})
				}
			}
		case "session.paused":
			c.finish()
			c.emit(Event{Kind: EventState, State: "paused"})
		case "session.resumed":
			c.emit(Event{Kind: EventState, State: "listening"})
		case "session.usage.updated":
			c.emit(Event{Kind: EventState, Seconds: m.Usage.Seconds})
		case "error":
			// The code, the field it names and which of our events it was
			// about: names only, never the message (it can quote values).
			text := or(safeCode(m.Error.Code), "provider error")
			if p := safeCode(m.Error.Param); p != "" {
				text += " param=" + p
			}
			if kind := c.sentKind(m.Error.EventID); kind != "" {
				text += " on=" + kind
			}
			c.emit(Event{Kind: EventError, Text: text})
		case "session.closed":
			c.finish()
			c.ended = true
			c.emit(Event{Kind: EventEnded, Reason: or(m.Reason, "closed"), Seconds: m.Usage.Seconds})
			return
		}
	}
}
