package hub

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
)

// socketServer serves one Socket per connection and hands it to the test.
func socketServer(t *testing.T, o SocketOptions) (*httptest.Server, chan *Socket) {
	t.Helper()
	got := make(chan *Socket, 4)
	up := Upgrader(nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := UpgradeSocket(up, w, r, o)
		if err != nil {
			return
		}
		got <- s
		<-s.Done()
		s.Wait()
	}))
	t.Cleanup(srv.Close)
	return srv, got
}

func dialSocket(t *testing.T, srv *httptest.Server, origin string) *websocket.Conn {
	t.Helper()
	h := http.Header{}
	if origin != "" {
		h.Set("Origin", origin)
	}
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), h)
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}

func TestSocketCarriesJSONBothWays(t *testing.T) {
	srv, got := socketServer(t, SocketOptions{})
	c := dialSocket(t, srv, srv.URL)
	s := <-got

	require.True(t, s.Send(map[string]string{"type": "hello"}))
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	typ, data, err := c.ReadMessage()
	require.NoError(t, err)
	require.Equal(t, websocket.TextMessage, typ)
	require.JSONEq(t, `{"type":"hello"}`, string(data))

	// Binary frames are not part of this socket's protocol and are skipped.
	require.NoError(t, c.WriteMessage(websocket.BinaryMessage, []byte{1, 2}))
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)))
	select {
	case in := <-s.Incoming():
		require.Equal(t, `{"type":"ping"}`, string(in))
	case <-time.After(10 * time.Second):
		t.Fatal("no incoming frame")
	}

	// The client going away ends the socket and every goroutine of it.
	c.Close()
	<-s.Done()
	s.Wait()
	_, open := <-s.Incoming()
	require.False(t, open, "Incoming is closed when the socket ends")
	require.False(t, s.Send(map[string]string{"type": "late"}), "nothing is queued on a closed socket")
}

func TestSocketKeepsTheOriginCheck(t *testing.T) {
	srv, _ := socketServer(t, SocketOptions{})
	h := http.Header{"Origin": {"https://evil.example"}}
	_, resp, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http"), h)
	require.Error(t, err)
	require.Equal(t, http.StatusForbidden, resp.StatusCode)
}

func TestASlowClientIsDroppedAndSendSaysSo(t *testing.T) {
	srv, got := socketServer(t, SocketOptions{QueueFrames: 4, QueueBytes: 1 << 20})
	c := dialSocket(t, srv, "")
	s := <-got

	// The client reads nothing. Once the network buffers are full the writer
	// stalls, the queue fills, and Send must report the drop instead of
	// buffering without limit.
	big := strings.Repeat("x", 256<<10)
	dropped := false
	for i := 0; i < 4000 && !dropped; i++ {
		dropped = !s.Send(map[string]string{"pad": big})
	}
	require.True(t, dropped, "a client that never reads must be dropped")
	<-s.Done()
	s.Wait()
	_ = c
}

func TestTheByteBudgetAloneDropsAClient(t *testing.T) {
	srv, got := socketServer(t, SocketOptions{QueueFrames: 1000, QueueBytes: 64 << 10})
	dialSocket(t, srv, "")
	s := <-got
	// One frame larger than the whole budget can never be queued.
	require.False(t, s.Send(map[string]string{"pad": strings.Repeat("y", 128<<10)}))
	<-s.Done()
	s.Wait()
}

// A guarded frame is authorised again when the writer takes it: frames queued
// while the writer was stalled, whose guard says no by the time it is
// released, are never written, and what the guard queues instead is.
func TestAGuardIsAskedAtDequeueAndDropsTheFrame(t *testing.T) {
	stall := make(chan struct{})
	entered := make(chan struct{}, 1)
	var armed atomic.Bool
	srv, got := socketServer(t, SocketOptions{BeforeWrite: func() {
		if armed.CompareAndSwap(true, false) {
			entered <- struct{}{}
			<-stall
		}
	}})
	c := dialSocket(t, srv, "")
	s := <-got

	var allowed atomic.Bool
	allowed.Store(true)
	asked := make(chan string, 4)
	guard := func(name string) Guard {
		return func() (bool, func()) {
			asked <- name
			if allowed.Load() {
				return true, nil
			}
			// What a revocation sends in place of the frame: unguarded.
			s.Send(map[string]string{"type": "closed", "for": name})
			return false, nil
		}
	}

	armed.Store(true)
	require.True(t, s.SendGuarded(map[string]string{"type": "snapshot", "secret": "s1"}, guard("snapshot")))
	<-entered // the writer holds the snapshot, not yet examined
	require.True(t, s.SendGuarded(map[string]string{"type": "event", "secret": "s2"}, guard("event")))
	allowed.Store(false) // the revocation, while both wait
	close(stall)

	var frames []string
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	for len(frames) < 2 {
		_, data, err := c.ReadMessage()
		require.NoError(t, err)
		frames = append(frames, string(data))
	}
	for _, f := range frames {
		require.NotContains(t, f, "secret", "a dropped frame's bytes were written")
	}
	require.JSONEq(t, `{"type":"closed","for":"snapshot"}`, frames[0])
	require.JSONEq(t, `{"type":"closed","for":"event"}`, frames[1])
	require.Equal(t, "snapshot", <-asked)
	require.Equal(t, "event", <-asked)

	// An unguarded frame, and a guarded one still allowed, go through.
	allowed.Store(true)
	require.True(t, s.SendGuarded(map[string]string{"type": "ok"}, guard("ok")))
	_, data, err := c.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"ok"}`, string(data))
}

// gatedGuard is a guard that holds the read side of gate from its check
// until the writer releases it, as the chat's dequeue check does; while
// revoked is set it drops the frame and queues an unguarded notice instead.
func gatedGuard(s *Socket, gate *sync.RWMutex, revoked *atomic.Bool, name string) Guard {
	return func() (bool, func()) {
		gate.RLock()
		if revoked.Load() {
			gate.RUnlock()
			s.Send(map[string]string{"type": "dropped", "for": name})
			return false, nil
		}
		return true, gate.RUnlock
	}
}

// A guard's hold spans the check and the write: a revocation that takes the
// other side while a frame is between its check and its write waits until
// the frame is written, and the next queued frame, checked after it, is
// dropped.
func TestAGuardHoldsItsGateFromTheCheckThroughTheWrite(t *testing.T) {
	stall := make(chan struct{})
	entered := make(chan struct{}, 1)
	var armed atomic.Bool
	srv, got := socketServer(t, SocketOptions{BeforeHandoff: func() {
		if armed.CompareAndSwap(true, false) {
			entered <- struct{}{}
			<-stall
		}
	}})
	c := dialSocket(t, srv, "")
	s := <-got

	var gate sync.RWMutex
	var revoked atomic.Bool
	armed.Store(true)
	require.True(t, s.SendGuarded(map[string]string{"type": "first", "secret": "s1"}, gatedGuard(s, &gate, &revoked, "first")))
	<-entered // checked and authorised; not yet written
	require.True(t, s.SendGuarded(map[string]string{"type": "second", "secret": "s2"}, gatedGuard(s, &gate, &revoked, "second")))

	// The revocation: it cannot take the gate while the first frame is
	// between its check and its write.
	require.False(t, gate.TryLock(), "the gate was free between the check and the write")
	locked := make(chan struct{})
	go func() {
		gate.Lock()
		revoked.Store(true)
		gate.Unlock()
		close(locked)
	}()
	// Wait until the revocation is queued on the gate: a waiting writer makes
	// TryRLock fail. The writer, released, must then hand the gate to the
	// revocation before the next frame's check.
	for gate.TryRLock() {
		gate.RUnlock()
		runtime.Gosched()
	}
	close(stall)
	<-locked

	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	_, data, err := c.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"first","secret":"s1"}`, string(data), "the frame that crossed the handoff before the revocation")
	_, data, err = c.ReadMessage()
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"dropped","for":"second"}`, string(data), "the frame checked after the revocation")
}

// stallListener hands out connections whose writes, while stalled is set,
// block until the write deadline the writer set and then fail as a deadline
// does: a client that stopped reading, without filling real buffers.
type stallListener struct {
	net.Listener
	stalled *atomic.Bool
}

func (l stallListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &stallConn{Conn: c, stalled: l.stalled}, nil
}

type stallConn struct {
	net.Conn
	stalled  *atomic.Bool
	mu       sync.Mutex
	deadline time.Time
}

func (c *stallConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *stallConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *stallConn) Write(p []byte) (int, error) {
	if !c.stalled.Load() {
		return c.Conn.Write(p)
	}
	c.mu.Lock()
	d := c.deadline
	c.mu.Unlock()
	if d.IsZero() {
		return 0, os.ErrDeadlineExceeded // never unbounded in a test
	}
	timer := time.NewTimer(time.Until(d))
	defer timer.Stop()
	<-timer.C
	return 0, os.ErrDeadlineExceeded
}

// A write that stalls holds its guard's gate for at most the handoff
// deadline: then the socket is closed, the hold is released, and the
// revocation waiting on the gate proceeds.
func TestAStalledHandoffHitsItsDeadlineAndFreesTheGate(t *testing.T) {
	var stalled atomic.Bool
	entered := make(chan struct{}, 1)
	got := make(chan *Socket, 1)
	up := Upgrader(nil)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := UpgradeSocket(up, w, r, SocketOptions{HandoffWriteTimeout: 50 * time.Millisecond, BeforeHandoff: func() {
			select {
			case entered <- struct{}{}:
			default:
			}
		}})
		if err != nil {
			return
		}
		got <- s
		<-s.Done()
		s.Wait()
	}))
	srv.Listener = stallListener{Listener: srv.Listener, stalled: &stalled}
	srv.Start()
	t.Cleanup(srv.Close)
	dialSocket(t, srv, "")
	s := <-got

	var gate sync.RWMutex
	var revoked atomic.Bool
	stalled.Store(true)
	require.True(t, s.SendGuarded(map[string]string{"type": "stuck"}, gatedGuard(s, &gate, &revoked, "stuck")))
	<-entered // authorised, the gate held, the write about to stall
	locked := make(chan struct{})
	go func() {
		gate.Lock()
		revoked.Store(true)
		gate.Unlock()
		close(locked)
	}()
	// The deadline released the gate, and the socket was closed.
	<-locked
	<-s.Done()
	s.Wait()
	require.False(t, s.Send(map[string]string{"type": "late"}), "nothing is queued on a closed socket")
}
