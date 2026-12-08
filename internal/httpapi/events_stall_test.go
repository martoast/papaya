package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/tsnode"
)

// stallWriter is a browser that stopped reading: after the stream's first
// line, every write blocks until the write deadline has passed.
type stallWriter struct {
	h        http.Header
	mu       sync.Mutex
	deadline time.Time
	writes   int
	wake     chan struct{}
	stalled  chan struct{} // closed when a write first blocks (if set)
	once     sync.Once
}

func (w *stallWriter) Header() http.Header { return w.h }
func (w *stallWriter) WriteHeader(int)     {}
func (w *stallWriter) Flush()              {}

func (w *stallWriter) SetWriteDeadline(t time.Time) error {
	w.mu.Lock()
	w.deadline = t
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}

func (w *stallWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	w.writes++
	first := w.writes == 1
	w.mu.Unlock()
	if first {
		return len(p), nil
	}
	if w.stalled != nil {
		w.once.Do(func() { close(w.stalled) })
	}
	for {
		w.mu.Lock()
		d := w.deadline
		w.mu.Unlock()
		if !d.IsZero() && !time.Now().Before(d) {
			return 0, errors.New("write deadline exceeded")
		}
		wait := time.Second
		if !d.IsZero() {
			wait = time.Until(d)
		}
		select {
		case <-w.wake:
		case <-time.After(wait):
		}
	}
}

// A stream blocked in a write (a browser that stopped reading) ends as
// shutdown starts, and a write never blocks past its deadline
// (reviews/cold-hub-76244ca.md).
func TestEventStreamStalledWriterEndsOnShutdown(t *testing.T) {
	old := eventWriteTimeout
	eventWriteTimeout = time.Minute // only the shutdown can end it in time
	t.Cleanup(func() { eventWriteTimeout = old })
	s := &Server{events: newBroker()}
	w := &stallWriter{h: http.Header{}, wake: make(chan struct{}, 1)}
	r := httptest.NewRequest("GET", "/api/events", nil)
	r = r.WithContext(tsnode.WithUser(r.Context(), "alice@example.com"))
	done := make(chan struct{})
	go func() {
		s.serveEvents(w, r)
		close(done)
	}()
	// The stream is open; an event makes it write, and the write stalls.
	for s.events.count("alice@example.com") == 0 {
		time.Sleep(time.Millisecond)
	}
	s.events.publish("alice@example.com", map[string]string{"type": "theme"})
	time.Sleep(50 * time.Millisecond)
	select {
	case <-done:
		t.Fatal("the stream ended before shutdown")
	default:
	}
	start := time.Now()
	s.CloseEvents()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stalled write held the stream past shutdown")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
}

// Without a shutdown, a stalled write ends at its own deadline.
func TestEventStreamStalledWriterHasADeadline(t *testing.T) {
	old := eventWriteTimeout
	eventWriteTimeout = 200 * time.Millisecond
	t.Cleanup(func() { eventWriteTimeout = old })
	s := &Server{events: newBroker()}
	w := &stallWriter{h: http.Header{}, wake: make(chan struct{}, 1)}
	r := httptest.NewRequest("GET", "/api/events", nil)
	r = r.WithContext(tsnode.WithUser(r.Context(), "alice@example.com"))
	done := make(chan struct{})
	go func() {
		s.serveEvents(w, r)
		close(done)
	}()
	for s.events.count("alice@example.com") == 0 {
		time.Sleep(time.Millisecond)
	}
	s.events.publish("alice@example.com", map[string]string{"type": "theme"})
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stalled write never timed out")
	}
}

// The opening write of a stream stalls (the browser never reads): shutdown
// still ends it at once.
func TestEventStreamStalledOpeningWriteEndsOnShutdown(t *testing.T) {
	old := eventWriteTimeout
	eventWriteTimeout = time.Minute
	t.Cleanup(func() { eventWriteTimeout = old })
	s := &Server{events: newBroker()}
	w := &stallWriter{h: http.Header{}, wake: make(chan struct{}, 1), writes: 1, stalled: make(chan struct{})} // the first write stalls too
	r := httptest.NewRequest("GET", "/api/events", nil)
	r = r.WithContext(tsnode.WithUser(r.Context(), "alice@example.com"))
	done := make(chan struct{})
	go func() {
		s.serveEvents(w, r)
		close(done)
	}()
	select {
	case <-w.stalled:
	case <-time.After(3 * time.Second):
		t.Fatal("the opening write never stalled")
	}
	s.CloseEvents()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stalled opening write held the stream past shutdown")
	}
}
