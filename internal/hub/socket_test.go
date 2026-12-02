package hub

import (
	"net/http"
	"net/http/httptest"
	"strings"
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
	guard := func(name string) func() bool {
		return func() bool {
			asked <- name
			if allowed.Load() {
				return true
			}
			// What a revocation sends in place of the frame: unguarded.
			s.Send(map[string]string{"type": "closed", "for": name})
			return false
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
