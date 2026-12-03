package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/store"
)

// shellSub is one shell subscription in a test: its socket, its poller's
// tick and the seq of every shell frame it received, in order.
type shellSub struct {
	t    *testing.T
	w    *wsc
	tick chan time.Time
	seqs []int64
	snap frame
}

func subscribeShell(t *testing.T, f *chatFix, id ident) *shellSub {
	t.Helper()
	w := f.dial(id, dialOpts{})
	w.send(map[string]any{"type": agent.CmdShellSubscribe})
	snap := w.next()
	require.Equal(t, agent.FrameShellSnapshot, snap.Type, "%s", snap.raw)
	return &shellSub{t: t, w: w, tick: <-f.tickers, seqs: []int64{snap.Seq}, snap: snap}
}

// poll ticks the poller and reads shell frames until one matches done; every
// frame's seq must be strictly greater than the previous shell frame's, as
// the page drops anything at or below the last seq it applied.
func (s *shellSub) poll(done func(frame) bool) frame {
	s.t.Helper()
	s.tick <- time.Now()
	for {
		fr := s.w.next()
		switch fr.Type {
		case agent.FrameShellSnapshot, agent.FrameShellThread, agent.FrameShellRemoved:
		default:
			continue
		}
		prev := s.seqs[len(s.seqs)-1]
		require.Greaterf(s.t, fr.Seq, prev, "shell frames must rise strictly (after %v): %s", s.seqs, fr.raw)
		s.seqs = append(s.seqs, fr.Seq)
		if done(fr) {
			return fr
		}
	}
}

func isRowOf(id string) func(frame) bool {
	return func(fr frame) bool {
		return fr.Type == agent.FrameShellThread && threadOf(fr) == id
	}
}

func isRemovalOf(id string) func(frame) bool {
	return func(fr frame) bool { return fr.Type == agent.FrameShellRemoved && fr.ThreadID == id }
}

func threadOf(fr frame) string {
	var row struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(fr.Thread, &row)
	return row.ID
}

// touch commits a change to a thread, as a turn would: a thread event the
// sidebar poller turns into a row.
func touch(t *testing.T, f *chatFix, id, title string) {
	t.Helper()
	_, err := f.mem.CommitBatch(context.Background(), id, store.Batch{
		ThreadPatch: &store.ThreadPatch{Title: &title},
		Events:      []agent.Event{{ThreadID: id, Kind: agent.EventThread, Payload: []byte(`{}`)}},
	})
	require.NoError(t, err)
}

func listed(threads []agent.Thread, id string) bool {
	for _, t := range threads {
		if t.ID == id {
			return true
		}
	}
	return false
}

// Found by the browser walkthrough: after a delete answered 204, the shell
// sent the thread's row and then its removal with the same seq, and the page
// dropped the removal. Every shell frame on a subscription now rises
// strictly, ending with the removal, on every open sidebar; a new
// subscription's snapshot no longer lists the thread.
func TestADeletedThreadsRemovalRisesPastItsLastRow(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	other := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	subs := []*shellSub{subscribeShell(t, f, alicePhone), subscribeShell(t, f, alicePhone)}

	touch(t, f, th.ID, "working")
	for _, s := range subs {
		s.poll(isRowOf(th.ID))
	}
	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	for _, s := range subs {
		s.poll(isRemovalOf(th.ID))
	}

	// And with nothing between the snapshot and the delete: the removal
	// still rises past the snapshot.
	fresh := subscribeShell(t, f, alicePhone)
	require.False(t, listed(fresh.snap.Threads, th.ID), "a new snapshot lists a deleted thread")
	require.True(t, listed(fresh.snap.Threads, other.ID))
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+other.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	fresh.poll(isRemovalOf(other.ID))

	// Updates after a removal rise past it too.
	third := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	fresh.poll(isRowOf(third.ID))

	// Resubscribing on the same socket starts again with a snapshot that no
	// longer has either.
	fresh.w.send(map[string]any{"type": agent.CmdShellSubscribe})
	again := fresh.w.until(func(fr frame) bool { return fr.Type == agent.FrameShellSnapshot })
	require.False(t, listed(again.Threads, th.ID))
	require.False(t, listed(again.Threads, other.ID))
	require.True(t, listed(again.Threads, third.ID))
}

// A thread that stops being visible to the caller (the admin takes the
// machine away) leaves the sidebar with a removal above the row before it.
func TestAThreadThatBecomesInvisibleIsRemovedAboveItsLastRow(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	subs := []*shellSub{subscribeShell(t, f, alicePhone), subscribeShell(t, f, alicePhone)}

	touch(t, f, th.ID, "working")
	for _, s := range subs {
		s.poll(isRowOf(th.ID))
	}
	code, body, _ := f.call(rootPhone, "PUT", "/api/team", map[string]any{"members": []setup.Member{
		{Login: alice, Machines: []string{"spare"}},
		{Login: bob, Machines: []string{"bobbox"}},
	}}, "")
	require.Equalf(t, http.StatusOK, code, "%s", body)
	for _, s := range subs {
		s.poll(isRemovalOf(th.ID))
	}

	fresh := subscribeShell(t, f, alicePhone)
	require.False(t, listed(fresh.snap.Threads, th.ID), "a new snapshot lists a thread she may no longer see")
}

// A deletion that has to wait (202) shows the row as being deleted; when it
// completes the removal comes above that row.
func TestAPendingDeletionsRemovalRisesPastTheDeletingRow(t *testing.T) {
	f := newChatFix(t, fixOpts{})
	th := f.createThread(alicePhone, "", map[string]string{"machine": "box"})
	gen := int64(1)
	_, err := f.mem.CommitBatch(context.Background(), th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{AttachGen: &gen}})
	require.NoError(t, err)
	subs := []*shellSub{subscribeShell(t, f, alicePhone), subscribeShell(t, f, alicePhone)}

	f.runners.setUnreachable(true)
	code, body, _ := f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusAccepted, code, "%s", body)
	for _, s := range subs {
		row := s.poll(isRowOf(th.ID))
		require.Contains(t, string(row.Thread), string(agent.AttentionDeleting), "%s", row.raw)
	}

	f.runners.setUnreachable(false)
	code, body, _ = f.call(alicePhone, "DELETE", "/api/threads/"+th.ID, nil, "")
	require.Equalf(t, http.StatusNoContent, code, "%s", body)
	for _, s := range subs {
		s.poll(isRemovalOf(th.ID))
	}
	fresh := subscribeShell(t, f, alicePhone)
	require.False(t, listed(fresh.snap.Threads, th.ID))
}
