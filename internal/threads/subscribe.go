package threads

import (
	"sync"

	"github.com/martoast/papaya/internal/agent"
)

// Subscriber limits (12 R2, 02 section 2.3).
const (
	// Before the synced frame, live events wait in a catch-up buffer. If it
	// overflows, the subscription starts over from a new snapshot.
	catchUpMaxFrames = 256
	catchUpMaxBytes  = 2 << 20
	// After it, a subscriber that falls this far behind is dropped; it can
	// resubscribe with its last seq.
	liveMaxFrames = 1000
	liveMaxBytes  = 8 << 20
	// frameOverhead approximates a frame's envelope in the byte budgets.
	frameOverhead = 64
)

// SyncedFrame ends the replay or snapshot of a subscription: every frame
// after it is live, with Seq greater than this one.
type SyncedFrame struct {
	Type     string `json:"type"` // agent.FrameThreadSynced
	ThreadID string `json:"threadId"`
	Seq      int64  `json:"seq"`
}

type queued struct {
	frame any
	size  int
}

// Subscription is one browser's view of one thread. Its frames are, in order:
// an agent.SnapshotFrame or the missed agent.EventFrames, a SyncedFrame, then
// live agent.EventFrames and agent.StreamFrames. The channel is closed when
// the subscription ends: by Close, because the subscriber fell too far behind,
// or because the thread or the manager stopped.
type Subscription struct {
	a        *actor
	threadID string
	out      chan any
	wake     chan struct{}
	done     chan struct{}
	once     sync.Once

	mu        sync.Mutex
	initial   []any // snapshot or replay, not yet sent
	watermark int64
	queue     []queued
	bytes     int
	synced    bool // the synced frame has been taken: the queue is live
	restart   bool // the catch-up buffer overflowed: snapshot again
	closed    bool
}

func newSubscription(a *actor, threadID string) *Subscription {
	return &Subscription{
		a: a, threadID: threadID, out: make(chan any),
		wake: make(chan struct{}, 1), done: make(chan struct{}),
	}
}

// Frames returns the subscription's frames. It is closed when the
// subscription ends.
func (s *Subscription) Frames() <-chan any { return s.out }

// Close ends the subscription. It is safe to call more than once.
func (s *Subscription) Close() {
	s.once.Do(func() {
		s.mu.Lock()
		s.closed, s.queue, s.initial = true, nil, nil
		s.mu.Unlock()
		close(s.done)
	})
}

// reset starts the subscription over at watermark w. The actor calls it with
// the frames read at w, before any live frame above w can be pushed.
func (s *Subscription) reset(initial []any, w int64) {
	s.mu.Lock()
	s.initial, s.watermark = initial, w
	s.queue, s.bytes, s.synced, s.restart = nil, 0, false, false
	s.mu.Unlock()
	s.signal()
}

func (s *Subscription) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// push queues one frame without ever blocking the actor. It returns false
// when the subscription has ended and should be forgotten.
func (s *Subscription) push(f any, size int, stream bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	if s.restart {
		return true // the next snapshot covers it
	}
	maxFrames, maxBytes := liveMaxFrames, liveMaxBytes
	if !s.synced {
		maxFrames, maxBytes = catchUpMaxFrames, catchUpMaxBytes
	}
	// Streaming text is best-effort: it is the first thing dropped when the
	// subscriber is behind, and the committed item replaces it anyway.
	if stream && (len(s.queue) >= maxFrames/2 || s.bytes >= maxBytes/2) {
		return true
	}
	if len(s.queue)+1 > maxFrames || s.bytes+size > maxBytes {
		if !s.synced {
			s.restart, s.queue, s.bytes = true, nil, 0
			s.signal()
			return true
		}
		s.closed, s.queue, s.initial = true, nil, nil
		s.once.Do(func() { close(s.done) })
		return false
	}
	s.queue = append(s.queue, queued{frame: f, size: size})
	s.bytes += size
	s.signal()
	return true
}

// pump moves frames to the subscriber's channel at the subscriber's pace.
func (s *Subscription) pump() {
	defer s.Close()
	defer close(s.out)
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		if s.restart {
			s.mu.Unlock()
			if !s.resnapshot() {
				return
			}
			continue
		}
		var next any
		switch {
		case len(s.initial) > 0:
			next, s.initial = s.initial[0], s.initial[1:]
		case !s.synced:
			next = SyncedFrame{Type: agent.FrameThreadSynced, ThreadID: s.threadID, Seq: s.watermark}
			s.synced = true
		case len(s.queue) > 0:
			q := s.queue[0]
			s.queue = s.queue[1:]
			s.bytes -= q.size
			next = q.frame
		}
		s.mu.Unlock()
		if next == nil {
			select {
			case <-s.wake:
			case <-s.done:
				return
			}
			continue
		}
		select {
		case s.out <- next:
		case <-s.done:
			return
		}
	}
}

// resnapshot asks the actor for a new snapshot after the catch-up buffer
// overflowed. It reports false when the thread has stopped.
func (s *Subscription) resnapshot() bool {
	reply := make(chan error, 1)
	select {
	case s.a.subReqs <- subReq{sub: s, resnap: true, reply: reply}:
	case <-s.a.done:
		return false
	case <-s.done:
		return false
	}
	select {
	case err := <-reply:
		return err == nil
	case <-s.a.done:
		return false
	case <-s.done:
		return false
	}
}
