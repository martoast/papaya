package hub

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const (
	writeWait      = 10 * time.Second
	pongWait       = 60 * time.Second
	pingPeriod     = (pongWait * 9) / 10
	maxMessageSize = 1 << 20 // generous for paste; images go through /upload
	sendQueueDepth = 256

	// handoffWriteWait bounds the write of a guarded frame: its guard's hold
	// (the read side of a policy gate) is kept until the write returns, so
	// this is the longest a slow client can delay a revocation.
	handoffWriteWait = 5 * time.Second

	// compressMinBytes is the smallest frame worth deflating.
	compressMinBytes = 512
)

// pongEvent answers a client's {"type":"ping"}. The browser cannot see
// WebSocket-level pongs, so this is how a page that has just come back from
// the background finds out whether the socket it still holds is alive.
var pongEvent = []byte(`{"type":"pong"}`)

type wsMessage struct {
	binary bool
	data   []byte
	// guard, when set, is asked by the writer immediately before the frame
	// is written (see Guard). Terminal frames carry none, so their path is
	// exactly what it was.
	guard Guard
}

// Guard authorises a frame at its handoff to the network. The socket's
// writer calls it when it takes the frame from the queue. ok false drops the
// frame unwritten. ok true hands the frame over: the writer writes it, with
// a bounded deadline, and calls release (when not nil) only after the write
// has returned, successfully or not.
//
// So whatever the guard acquires and keeps until release (the read side of a
// policy gate) is held from the check through the handoff: anything that
// takes the other side happens entirely before the check (the frame is
// dropped) or entirely after the handoff (the frame was already written).
// The write is bounded by the socket's handoff deadline (5 s by default); a
// write that misses it closes the socket, and release runs all the same.
// A guard must not block for long; it may call Send (to queue a frame
// explaining a drop) but must not wait for the writer.
type Guard func() (ok bool, release func())

// wsConn wraps a WebSocket with the single-writer discipline gorilla requires.
//
// Every frame goes through send and is written by exactly one goroutine.
// Calling WriteMessage from two places is the classic source of interleaved,
// corrupt frames, and it is why nothing else in this package touches conn.
type wsConn struct {
	conn      *websocket.Conn
	send      chan wsMessage
	done      chan struct{}
	closeOnce sync.Once

	// maxBytes, when positive, bounds the bytes waiting in send as well as
	// the number of frames; queued counts them. The terminal socket leaves it
	// at zero: its frames are bounded by count alone, as they always were.
	maxBytes int64
	queued   atomic.Int64

	// beforeWrite, when set, runs in the writer as each queued frame is taken,
	// before its guard is asked; beforeHandoff after a guard said yes, while
	// what it holds is held, just before the write. Tests stall the writer
	// with them; the terminal socket never sets them.
	beforeWrite   func()
	beforeHandoff func()
	// handoffWait bounds the write of a guarded frame (handoffWriteWait).
	handoffWait time.Duration
}

func newWSConn(c *websocket.Conn) *wsConn {
	return newWSConnSized(c, sendQueueDepth, 0)
}

func newWSConnSized(c *websocket.Conn, depth int, maxBytes int64) *wsConn {
	return &wsConn{
		conn:     c,
		send:     make(chan wsMessage, depth),
		done:     make(chan struct{}),
		maxBytes: maxBytes,
	}
}

// enqueue queues a frame. If the client is too slow to drain the queue we drop
// the socket rather than the bytes: a reconnect replays the full ring buffer,
// whereas dropped frames would corrupt the terminal silently.
func (c *wsConn) enqueue(m wsMessage) {
	select {
	case <-c.done:
	case c.send <- m:
	default:
		log.Printf("ws: send queue full, closing slow client")
		c.close()
	}
}

// tryEnqueue queues a frame and reports whether it was queued. A client that
// is too slow (the queue is full by count or by bytes) is dropped, as enqueue
// drops it, and false tells the caller so it can stop producing for it.
func (c *wsConn) tryEnqueue(m wsMessage) bool {
	select {
	case <-c.done:
		return false
	default:
	}
	n := int64(len(m.data))
	if c.maxBytes > 0 && c.queued.Add(n) > c.maxBytes {
		c.queued.Add(-n)
		log.Printf("ws: send queue over its byte budget, closing slow client")
		c.close()
		return false
	}
	select {
	case c.send <- m:
		return true
	default:
		if c.maxBytes > 0 {
			c.queued.Add(-n)
		}
		log.Printf("ws: send queue full, closing slow client")
		c.close()
		return false
	}
}

func (c *wsConn) close() {
	c.closeOnce.Do(func() {
		close(c.done)
		c.conn.Close()
	})
}

// writePump is the sole writer for this socket, pings included.
func (c *wsConn) writePump() {
	ticker := time.NewTicker(pingPeriod)
	defer func() {
		ticker.Stop()
		c.close()
	}()

	for {
		select {
		case <-c.done:
			return

		case m := <-c.send:
			if c.beforeWrite != nil {
				c.beforeWrite()
			}
			// The last cancellable point (docs/chat/12-review-resolutions.md
			// T7): a frame authorised when it was queued is authorised again
			// as it is taken, so nothing queued before a revocation is
			// written after it. The guard's hold is kept until the write
			// below returns, so the check and the handoff are one step for a
			// revocation: the linearisation point of a guarded frame is the
			// guard's acquisition of that hold.
			wait := writeWait
			var release func()
			if m.guard != nil {
				ok, rel := m.guard()
				if !ok {
					if c.maxBytes > 0 {
						c.queued.Add(-int64(len(m.data)))
					}
					continue
				}
				release, wait = rel, c.handoffWait
				if wait <= 0 {
					wait = handoffWriteWait
				}
				if c.beforeHandoff != nil {
					c.beforeHandoff()
				}
			}
			c.conn.SetWriteDeadline(time.Now().Add(wait))
			typ := websocket.TextMessage
			if m.binary {
				typ = websocket.BinaryMessage
			}
			// Compress only what is worth it. A reattach replays the whole ring
			// (256 KB of escape sequences, ~10x smaller deflated) and that replay,
			// times every tab, is most of what a phone waits for when it reopens
			// the app. A keystroke's echo is a few bytes and deflate would only
			// add latency and framing to it. A no-op when the browser did not
			// negotiate permessage-deflate.
			c.conn.EnableWriteCompression(len(m.data) >= compressMinBytes)
			err := c.conn.WriteMessage(typ, m.data)
			if release != nil {
				release()
			}
			if c.maxBytes > 0 {
				c.queued.Add(-int64(len(m.data)))
			}
			if err != nil {
				return
			}

		case <-ticker.C:
			c.conn.SetWriteDeadline(time.Now().Add(writeWait))
			if err := c.conn.WriteMessage(websocket.PingMessage, nil); err != nil {
				return
			}
		}
	}
}

// control is a client-to-server JSON message.
type control struct {
	Type string `json:"type"`
	Cols int    `json:"cols"`
	Rows int    `json:"rows"`
	// presence: is this device's page visible, and is the tab in use there.
	Visible bool `json:"visible"`
	Active  bool `json:"active"`
}

// readPump feeds client input to the shell until the socket dies.
func (c *wsConn) readPump(s *Session) {
	defer c.close()

	c.conn.SetReadLimit(maxMessageSize)
	c.conn.SetReadDeadline(time.Now().Add(pongWait))
	c.conn.SetPongHandler(func(string) error {
		// Pongs are what distinguish a quiet client from a dead one; without
		// this the socket leaks until the process exits.
		c.conn.SetReadDeadline(time.Now().Add(pongWait))
		s.mu.Lock()
		s.lastSeen = time.Now()
		s.mu.Unlock()
		return nil
	})

	for {
		typ, data, err := c.conn.ReadMessage()
		if err != nil {
			return
		}

		switch typ {
		case websocket.BinaryMessage:
			// Hot path: raw keystrokes, straight to stdin, no parsing.
			if err := s.WriteInput(data); err != nil {
				return
			}
			// Typing is using: this device's size wins until another is used.
			s.markUsed(c)

		case websocket.TextMessage:
			var msg control
			if err := json.Unmarshal(data, &msg); err != nil {
				continue
			}
			switch msg.Type {
			case "resize":
				s.resizeFrom(c, msg.Cols, msg.Rows)
			case "presence":
				s.presence(c, msg.Visible, msg.Active)
			case "ping":
				// The read deadline was already extended by the read itself; the
				// reply lets the client tell a live socket from one that a phone's
				// suspend left looking open but dead.
				c.enqueue(wsMessage{data: pongEvent})
			}
		}
	}
}

// Upgrader builds the WebSocket upgrader with an origin check pinned to the
// serving host, so a page on another origin cannot open a socket using the
// browser's tailnet access.
func Upgrader(allowedHosts []string) *websocket.Upgrader {
	allowed := make(map[string]bool, len(allowedHosts))
	for _, h := range allowedHosts {
		if h = strings.TrimSpace(strings.ToLower(h)); h != "" {
			allowed[h] = true
		}
	}

	return &websocket.Upgrader{
		ReadBufferSize:  4096,
		WriteBufferSize: 4096,
		// permessage-deflate, negotiated only if the browser offers it (every
		// current one does). What is compressed is decided per frame in
		// writePump.
		EnableCompression: true,
		CheckOrigin: func(r *http.Request) bool {
			origin := r.Header.Get("Origin")
			if origin == "" {
				// Non-browser client. It already passed tailnet identity checks.
				return true
			}
			u, err := url.Parse(origin)
			if err != nil {
				return false
			}
			oh := strings.ToLower(u.Hostname())
			if oh == strings.ToLower(hostOnly(r.Host)) {
				return true
			}
			return allowed[oh]
		},
	}
}

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

// ServeWS upgrades the request and runs the session's pumps until the socket
// closes. The caller has already verified ownership.
func ServeWS(up *websocket.Upgrader, w http.ResponseWriter, r *http.Request, s *Session) {
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return // Upgrade already wrote an error response
	}

	c := newWSConn(conn)
	go c.writePump()

	s.attach(c)
	c.readPump(s)
	s.detach(c)
}

// Socket is a second kind of WebSocket served through the same single writer
// as the terminal socket: every frame is queued and written by the write pump
// of this file, so nothing outside it ever writes to a connection. It carries
// JSON text frames both ways. The chat socket (/ws/chat) is one.
//
// A Socket is created by UpgradeSocket and ends when the client goes away,
// when it is too slow to drain its queue, or when Close is called.
type Socket struct {
	c  *wsConn
	in chan []byte
	wg sync.WaitGroup
}

// SocketOptions bounds a Socket. Zero values take the defaults.
type SocketOptions struct {
	// QueueFrames and QueueBytes bound the frames waiting to be written. A
	// client that lets either fill is dropped rather than buffered without
	// limit (docs/chat/10-performance-memory.md section 10.3). Defaults: 1000
	// frames, 8 MB.
	QueueFrames int
	QueueBytes  int64
	// MaxMessageBytes is the largest frame accepted from the client. Default
	// 1 MB, as for the terminal socket.
	MaxMessageBytes int64
	// BeforeWrite, when set, runs in the socket's writer each time it takes a
	// frame from the queue, before the frame's guard is asked; BeforeHandoff
	// after a guard said yes, while the guard's hold is held, just before the
	// write. They exist for tests, which stall the writer with them; leave
	// them nil.
	BeforeWrite   func()
	BeforeHandoff func()
	// HandoffWriteTimeout bounds the write of a guarded frame, and so how
	// long a slow client can hold what its guard holds (Guard). Past it the
	// socket is closed. Default 5 s. Unguarded frames keep the terminal
	// socket's deadline.
	HandoffWriteTimeout time.Duration
}

// UpgradeSocket upgrades the request with up (whose Origin check applies) and
// starts the socket's write pump and read pump. On error the upgrader has
// already answered the request.
func UpgradeSocket(up *websocket.Upgrader, w http.ResponseWriter, r *http.Request, o SocketOptions) (*Socket, error) {
	if o.QueueFrames <= 0 {
		o.QueueFrames = 1000
	}
	if o.QueueBytes <= 0 {
		o.QueueBytes = 8 << 20
	}
	if o.MaxMessageBytes <= 0 {
		o.MaxMessageBytes = maxMessageSize
	}
	conn, err := up.Upgrade(w, r, nil)
	if err != nil {
		return nil, err
	}
	s := &Socket{c: newWSConnSized(conn, o.QueueFrames, o.QueueBytes), in: make(chan []byte)}
	s.c.beforeWrite, s.c.beforeHandoff = o.BeforeWrite, o.BeforeHandoff
	s.c.handoffWait = o.HandoffWriteTimeout
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.c.writePump()
	}()
	go func() {
		defer s.wg.Done()
		s.readPump(o.MaxMessageBytes)
	}()
	return s, nil
}

// readPump delivers the client's text frames until the socket dies. Pings
// and pongs keep it alive exactly as on the terminal socket.
func (s *Socket) readPump(limit int64) {
	defer close(s.in)
	defer s.c.close()
	conn := s.c.conn
	conn.SetReadLimit(limit)
	conn.SetReadDeadline(time.Now().Add(pongWait))
	conn.SetPongHandler(func(string) error {
		conn.SetReadDeadline(time.Now().Add(pongWait))
		return nil
	})
	for {
		typ, data, err := conn.ReadMessage()
		if err != nil {
			return
		}
		// Any frame shows the client is alive, as on the terminal socket.
		conn.SetReadDeadline(time.Now().Add(pongWait))
		if typ != websocket.TextMessage {
			continue
		}
		select {
		case s.in <- data:
		case <-s.c.done:
			return
		}
	}
}

// Send queues v as one JSON text frame. It returns false when the frame was
// not queued: the socket has closed, or the client was too slow and has just
// been dropped. A caller stops producing for a socket once Send fails.
func (s *Socket) Send(v any) bool {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("ws: encode frame: %v", err)
		return false
	}
	return s.c.tryEnqueue(wsMessage{data: data})
}

// SendGuarded queues v like Send, with a guard the writer asks immediately
// before writing it (see Guard): if the guard answers false the frame is
// dropped and never reaches the client; if true, what the guard holds is
// released after the write returned. The guard runs on the writer goroutine.
func (s *Socket) SendGuarded(v any, guard Guard) bool {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("ws: encode frame: %v", err)
		return false
	}
	return s.c.tryEnqueue(wsMessage{data: data, guard: guard})
}

// Incoming delivers the client's text frames, in order. It is closed when the
// socket ends.
func (s *Socket) Incoming() <-chan []byte { return s.in }

// Done is closed when the socket has ended, for whatever reason.
func (s *Socket) Done() <-chan struct{} { return s.c.done }

// Close ends the socket. It is safe to call more than once and from any
// goroutine.
func (s *Socket) Close() { s.c.close() }

// Wait blocks until the socket's own goroutines have finished. Call it after
// Close, or after Done, to know nothing of the socket is left running.
func (s *Socket) Wait() { s.wg.Wait() }

// DialSocket opens a client WebSocket (the hub calling out, e.g. to a voice
// provider) served by the same single writer as every other socket here:
// frames go through Send and are written by this file's write pump only.
func DialSocket(ctx context.Context, d *websocket.Dialer, url string, h http.Header, o SocketOptions) (*Socket, *http.Response, error) {
	if d == nil {
		d = websocket.DefaultDialer
	}
	if o.QueueFrames <= 0 {
		o.QueueFrames = 1000
	}
	if o.QueueBytes <= 0 {
		o.QueueBytes = 8 << 20
	}
	if o.MaxMessageBytes <= 0 {
		o.MaxMessageBytes = maxMessageSize
	}
	conn, resp, err := d.DialContext(ctx, url, h)
	if err != nil {
		return nil, resp, err
	}
	s := &Socket{c: newWSConnSized(conn, o.QueueFrames, o.QueueBytes), in: make(chan []byte)}
	s.c.handoffWait = o.HandoffWriteTimeout
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		s.c.writePump()
	}()
	go func() {
		defer s.wg.Done()
		s.readPump(o.MaxMessageBytes)
	}()
	return s, resp, nil
}
