package threads

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// nextFrame reads one frame, failing the test if none comes in time.
func nextFrame(t *testing.T, s *Subscription) any {
	t.Helper()
	select {
	case f, ok := <-s.Frames():
		if !ok {
			t.Fatal("the subscription ended")
		}
		return f
	case <-time.After(10 * time.Second):
		t.Fatal("no frame")
	}
	return nil
}

// watcher records what one subscriber saw.
type watcher struct {
	mu       sync.Mutex
	snapSeq  int64
	synced   int64 // -1 until the synced frame
	seqs     []int64
	problems []string
	done     chan struct{}
}

func watch(s *Subscription) *watcher {
	w := &watcher{synced: -1, snapSeq: -1, done: make(chan struct{})}
	go func() {
		defer close(w.done)
		for f := range s.Frames() {
			w.mu.Lock()
			switch f := f.(type) {
			case agent.SnapshotFrame:
				if w.synced >= 0 {
					w.problems = append(w.problems, "snapshot after synced")
				}
				w.snapSeq = f.Seq
			case SyncedFrame:
				if f.Seq != w.snapSeq && len(w.seqs) == 0 {
					w.problems = append(w.problems, fmt.Sprintf("synced at %d, snapshot at %d", f.Seq, w.snapSeq))
				}
				w.synced = f.Seq
			case agent.EventFrame:
				if w.synced < 0 {
					w.problems = append(w.problems, fmt.Sprintf("event %d before synced", f.Seq))
				}
				w.seqs = append(w.seqs, f.Seq)
			case agent.StreamFrame:
			default:
				w.problems = append(w.problems, fmt.Sprintf("unexpected frame %T", f))
			}
			w.mu.Unlock()
		}
	}()
	return w
}

// upTo reports whether the watcher has seen everything up to seq.
func (w *watcher) upTo(seq int64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.synced >= seq || (len(w.seqs) > 0 && w.seqs[len(w.seqs)-1] >= seq)
}

func TestSubscribeSnapshotThenLiveUnderAConcurrentTurn(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	rng := rand.New(rand.NewSource(7))
	const subscribers = 4
	joinAt := make([]int, subscribers)
	for i := range joinAt {
		joinAt[i] = rng.Intn(40) // events seen in the store before this subscriber joins
	}
	type joined struct {
		sub *Subscription
		w   *watcher
	}
	results := make(chan joined, subscribers)
	var wg sync.WaitGroup
	for i := 0; i < subscribers; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			// Join once n events are committed (three turns make more
			// than 40).
			tick := time.NewTicker(100 * time.Microsecond)
			defer tick.Stop()
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); <-tick.C {
				if evs, _, _ := h.st.ListEventsAfter(bg, th.ID, 0, 0, 0); len(evs) >= n {
					break
				}
			}
			sub, err := h.m.Subscribe(bg, alice, th.ID, nil)
			if err != nil {
				t.Error(err)
				return
			}
			results <- joined{sub, watch(sub)}
		}(joinAt[i])
	}
	// Three turns in a row: the second and third queue behind the first.
	for i := 0; i < 3; i++ {
		h.send(th.ID, fmt.Sprintf("turn %d", i))
	}
	h.waitIdle(th.ID, 3)
	wg.Wait()
	close(results)
	final := h.thread(th.ID).LastSeq
	all := h.events(th.ID)
	for j := range results {
		waitFor(t, "a subscriber to catch up", func() bool { return j.w.upTo(final) })
		j.sub.Close()
		<-j.w.done
		j.w.mu.Lock()
		if len(j.w.problems) > 0 {
			t.Errorf("subscriber: %v", j.w.problems)
		}
		var want []int64
		for _, ev := range all {
			if ev.Seq > j.w.synced {
				want = append(want, ev.Seq)
			}
		}
		if fmt.Sprint(j.w.seqs) != fmt.Sprint(want) {
			t.Errorf("subscriber synced at %d saw %v, want %v", j.w.synced, j.w.seqs, want)
		}
		j.w.mu.Unlock()
	}
	h.noMisses(p)
}

func TestSubscribeResume(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)
	evs := h.events(th.ID)
	w := evs[len(evs)-1].Seq

	t.Run("small gap: the missed events", func(t *testing.T) {
		after := evs[len(evs)/2].Seq
		sub, err := h.m.Subscribe(bg, alice, th.ID, &after)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		for _, ev := range evs {
			if ev.Seq <= after {
				continue
			}
			f, ok := nextFrame(t, sub).(agent.EventFrame)
			if !ok || f.Seq != ev.Seq || f.Event.Kind != ev.Kind || string(f.Event.Payload) != string(ev.Payload) {
				t.Fatalf("replay: got %+v, want event %d", f, ev.Seq)
			}
		}
		if f, ok := nextFrame(t, sub).(SyncedFrame); !ok || f.Seq != w {
			t.Fatalf("after the replay: %+v", f)
		}
	})

	t.Run("cursor ahead of the thread: a snapshot", func(t *testing.T) {
		ahead := w + 1000
		sub, err := h.m.Subscribe(bg, alice, th.ID, &ahead)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		if f, ok := nextFrame(t, sub).(agent.SnapshotFrame); !ok || f.Seq != w {
			t.Fatalf("first frame: %+v", f)
		}
	})

	t.Run("large gap: a snapshot", func(t *testing.T) {
		for i := 0; i < 130; i++ {
			title := fmt.Sprintf("title %d", i)
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
		}
		now := h.thread(th.ID).LastSeq
		sub, err := h.m.Subscribe(bg, alice, th.ID, &w)
		if err != nil {
			t.Fatal(err)
		}
		defer sub.Close()
		f, ok := nextFrame(t, sub).(agent.SnapshotFrame)
		if !ok || f.Seq != now || f.Thread.Title != "title 129" || len(f.Runs) != 1 {
			t.Fatalf("first frame: %+v", f)
		}
		if s, ok := nextFrame(t, sub).(SyncedFrame); !ok || s.Seq != now {
			t.Fatalf("second frame: %+v", s)
		}
	})
}

func TestSubscribePrunedCursor(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)
	// Every event so far is older than the cutoff: the thread is pruned
	// through its last sequence, and two more changes come after it.
	mark := h.thread(th.ID).LastSeq
	if n, err := h.mem.PruneEventsBefore(bg, testNow+1); err != nil || n == 0 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	for _, title := range []string{"a", "b"} {
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	}
	now := h.thread(th.ID).LastSeq
	if _, outcome, _ := h.st.ListEventsAfter(bg, th.ID, 0, 0, 0); outcome != store.ReplayPruned {
		t.Fatalf("setup: replay from 0 is %v", outcome)
	}
	kept, _, err := h.st.ListEventsAfter(bg, th.ID, mark, 0, 0)
	if err != nil || len(kept) != 2 || kept[0].Seq <= mark {
		t.Fatalf("setup: kept %+v, mark %d, %v", kept, mark, err)
	}
	subscribe := func(after int64) *Subscription {
		t.Helper()
		sub, err := h.m.Subscribe(bg, alice, th.ID, &after)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sub.Close)
		return sub
	}
	synced := func(sub *Subscription) {
		t.Helper()
		if f, ok := nextFrame(t, sub).(SyncedFrame); !ok || f.Seq != now {
			t.Fatalf("expected synced at %d: %+v", now, f)
		}
	}

	t.Run("below the pruned mark: a snapshot", func(t *testing.T) {
		sub := subscribe(mark - 1)
		f, ok := nextFrame(t, sub).(agent.SnapshotFrame)
		if !ok || f.Seq != now || f.Thread.Title != "b" {
			t.Fatalf("first frame: %+v", f)
		}
		synced(sub)
	})
	t.Run("exactly at the pruned mark: the events after it", func(t *testing.T) {
		sub := subscribe(mark)
		for _, ev := range kept {
			if f, ok := nextFrame(t, sub).(agent.EventFrame); !ok || f.Seq != ev.Seq {
				t.Fatalf("replay: %+v, want event %d", f, ev.Seq)
			}
		}
		synced(sub)
	})
	t.Run("current cursor: an empty replay, not a snapshot", func(t *testing.T) {
		synced(subscribe(now))
	})
	t.Run("too many events: a snapshot", func(t *testing.T) {
		for i := 0; i < 130; i++ {
			title := fmt.Sprintf("t%d", i)
			h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
		}
		now = h.thread(th.ID).LastSeq
		sub := subscribe(mark)
		if f, ok := nextFrame(t, sub).(agent.SnapshotFrame); !ok || f.Seq != now {
			t.Fatalf("first frame: %+v", f)
		}
		synced(sub)
	})
}

func TestSlowSubscriberIsDroppedWithoutBlocking(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	slow, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer slow.Close()
	nextFrame(t, slow) // snapshot
	nextFrame(t, slow) // synced; then it stops reading
	fast, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	fw := watch(fast)

	const changes = liveMaxFrames + 100
	for i := 0; i < changes; i++ {
		title := fmt.Sprintf("title %d", i)
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	}
	// The thread keeps working with the slow subscriber stuck.
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)

	got := 0
	deadline := time.After(10 * time.Second)
	for open := true; open; {
		select {
		case _, open = <-slow.Frames():
			if open {
				got++
			}
		case <-deadline:
			t.Fatal("the slow subscriber was never dropped")
		}
	}
	if got >= changes {
		t.Fatalf("the slow subscriber received %d frames, more than its queue holds", got)
	}
	final := h.thread(th.ID).LastSeq
	waitFor(t, "the other subscriber to catch up", func() bool { return fw.upTo(final) })
	fast.Close()
	<-fw.done
	fw.mu.Lock()
	defer fw.mu.Unlock()
	if len(fw.problems) > 0 || len(fw.seqs) < changes {
		t.Fatalf("the reading subscriber: %d events, problems %v", len(fw.seqs), fw.problems)
	}
	for i := 1; i < len(fw.seqs); i++ {
		if fw.seqs[i] <= fw.seqs[i-1] {
			t.Fatalf("events out of order at %d", i)
		}
	}
}

func TestCloseLeaksNoGoroutines(t *testing.T) {
	base := runtime.NumGoroutine()
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	sub, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	w := watch(sub)
	h.send(th.ID, "ls")
	h.waitIdle(th.ID, 1)
	// A dropped connection and its reattach leave goroutines behind if
	// anything is not released.
	h.r.mu.Lock()
	attaches := len(h.r.attaches)
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "the reattach", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		return len(h.r.attaches) > attaches
	})
	h.m.Close()
	select {
	case <-w.done: // the subscription's channel was closed
	case <-time.After(10 * time.Second):
		t.Fatal("Close left the subscription open")
	}
	waitFor(t, fmt.Sprintf("goroutines back to %d", base), func() bool { return runtime.NumGoroutine() <= base })
	if ack := h.do(alice, agent.ClientCommand{Type: agent.CmdMessageSend, ThreadID: th.ID, Text: "late"}); ack.OK || ack.Code != CodeBusy {
		t.Fatalf("a command after Close: %+v", ack)
	}
}

func TestCatchUpOverflowRestartsFromASnapshot(t *testing.T) {
	h := newHarness(t)
	th := h.create(nil)
	sub, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	first := h.thread(th.ID).LastSeq
	// Nothing is read while more than the catch-up buffer commits.
	const changes = catchUpMaxFrames + 50
	for i := 0; i < changes; i++ {
		title := fmt.Sprintf("title %d", i)
		h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	}
	last := h.thread(th.ID).LastSeq
	var snap agent.SnapshotFrame
	for {
		f := nextFrame(t, sub)
		if s, ok := f.(agent.SnapshotFrame); ok {
			snap = s
			continue
		}
		synced, ok := f.(SyncedFrame)
		if !ok {
			t.Fatalf("before synced: %T", f)
		}
		if synced.Seq != snap.Seq {
			t.Fatalf("synced at %d, last snapshot at %d", synced.Seq, snap.Seq)
		}
		break
	}
	// The buffer overflowed, so the subscription started over from a newer
	// snapshot instead of replaying hundreds of events.
	if snap.Seq < first+catchUpMaxFrames {
		t.Fatalf("snapshot at %d: the catch-up buffer did not restart (first %d)", snap.Seq, first)
	}
	if snap.Seq != last || snap.Thread.Title != fmt.Sprintf("title %d", changes-1) {
		t.Fatalf("snapshot at %d with %q, thread at %d", snap.Seq, snap.Thread.Title, last)
	}
	title := "after"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: th.ID, Title: &title})
	if f, ok := nextFrame(t, sub).(agent.EventFrame); !ok || f.Seq != last+1 {
		t.Fatalf("first live frame: %+v", f)
	}
}

func TestStreamFramesAreLiveOnly(t *testing.T) {
	h := newHarness(t)
	p := newPlayer(t, "01-plain-tool")
	th := h.create(p)
	sub, err := h.m.Subscribe(bg, alice, th.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	nextFrame(t, sub) // snapshot
	nextFrame(t, sub) // synced
	ack := h.send(th.ID, "ls")
	revs := map[string]int{}
	committed := map[string]bool{}
	for done := false; !done; {
		switch f := nextFrame(t, sub).(type) {
		case agent.StreamFrame:
			if committed[f.ItemID] {
				t.Errorf("stream for %s after its item was committed", f.ItemID)
			}
			if f.Rev != revs[f.ItemID]+1 || f.RunID != ack.RunID {
				t.Errorf("stream frame %+v after rev %d", f, revs[f.ItemID])
			}
			revs[f.ItemID] = f.Rev
		case agent.EventFrame:
			switch f.Event.Kind {
			case agent.EventItem:
				var it agent.Item
				_ = json.Unmarshal(f.Event.Payload, &it)
				committed[it.ID] = true
			case agent.EventRun:
				var r agent.Run
				_ = json.Unmarshal(f.Event.Payload, &r)
				done = r.Status == agent.RunCompleted
			}
		}
	}
	if len(revs) == 0 {
		t.Fatal("no streaming text was published")
	}
	for id := range revs {
		if !committed[id] {
			t.Errorf("streamed item %s was never committed", id)
		}
	}
	// runner_seq stops at the last line that changed something durable: the
	// result. The receipt line after it only lives in memory.
	h.waitIdle(th.ID, 1)
	log := h.r.logOf(th.ID)
	var resultSeq int64
	for _, l := range log {
		var m struct {
			Type string `json:"type"`
		}
		if l.Src == "agent" && json.Unmarshal(l.Line, &m) == nil && m.Type == "result" {
			resultSeq = l.Seq
		}
	}
	if got := h.thread(th.ID).RunnerSeq; got != resultSeq || got >= int64(len(log)) {
		t.Fatalf("runner_seq %d, result at %d, log ends at %d", got, resultSeq, len(log))
	}
}
