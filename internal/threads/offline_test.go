package threads

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
)

// Offline means only that the hub tried to reach the thread's machine or
// runner and could not. The runner ends every connection once its agent
// process has exited (endOnExit), so the end of a process the hub expected
// (an idle close, a completed stop) must not read as a lost machine: found by
// walking a release candidate, where every idle-closed chat showed "Offline".

// offlineHarness is an idle-closing harness whose runner ends connections as
// the real one does, and whose retries wait an hour: an armed retry is a
// timer of an hour that only the test fires.
func offlineHarness(t *testing.T) *harness {
	h := newHarness(t)
	h.idleClose = idleAfter
	h.backoff = time.Hour
	h.r.mu.Lock()
	h.r.endOnExit = true
	h.r.mu.Unlock()
	h.m.Close()
	h.m = h.newManager()
	return h
}

// offlineFlags lists the Offline flag of every thread event after seq: what
// a shell subscriber is sent.
func offlineFlags(t *testing.T, h *harness, threadID string, after int64) []bool {
	t.Helper()
	var out []bool
	for _, ev := range h.events(threadID) {
		if ev.Kind != agent.EventThread || ev.Seq <= after {
			continue
		}
		var th agent.Thread
		if err := json.Unmarshal(ev.Payload, &th); err != nil {
			t.Fatal(err)
		}
		out = append(out, th.Offline)
	}
	return out
}

func anyTrue(bs []bool) bool {
	for _, b := range bs {
		if b {
			return true
		}
	}
	return false
}

// waitConnsEnded waits until every connection of the thread has ended and
// the actor has dealt with it: the actor closes a connection while it
// handles its end (dropLink), and a command after that is handled only once
// that is done.
func waitConnsEnded(t *testing.T, h *harness, threadID string) {
	t.Helper()
	waitFor(t, "the connections closed", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		for _, c := range h.r.thread(threadID).conns {
			select {
			case <-c.closed:
			default:
				return false
			}
		}
		return true
	})
	barrier := "barrier"
	h.mustDo(alice, agent.ClientCommand{Type: agent.CmdThreadSet, ThreadID: threadID, Title: &barrier})
}

// assertOnline checks that the thread is idle and not offline, in the store
// and in every thread event after seq, with no outage notice and no retry
// armed.
func assertOnline(t *testing.T, h *harness, threadID string, after int64, when string) {
	t.Helper()
	got := h.thread(threadID)
	if got.Offline || got.Status != agent.ThreadIdle || got.LastError != "" || got.Attention.Kind != "" {
		t.Fatalf("%s: stored thread offline %v status %s error %q attention %+v", when, got.Offline, got.Status, got.LastError, got.Attention)
	}
	if fl := offlineFlags(t, h, threadID, after); anyTrue(fl) {
		t.Fatalf("%s: thread events sent offline: %v", when, fl)
	}
	if n := len(noticesOf(h, threadID, "offline")); n != 0 {
		t.Fatalf("%s: %d outage notices", when, n)
	}
	if n := h.timers.armed(time.Hour); n != 0 {
		t.Fatalf("%s: %d retries armed", when, n)
	}
}

// An idle close: the hint accepted, the exit logged, the connection ended by
// the runner. The thread stays idle and online, nothing is retried, and the
// next message resumes in process N+1 without the thread ever reading
// offline.
func TestIdleCloseIsNotOffline(t *testing.T) {
	h := offlineHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	before := h.thread(th.ID).LastSeq
	attaches := h.r.attachCount()

	h.timers.fire(idleAfter)
	waitHints(t, h, th.ID, 1)
	if !h.r.idleClose(th.ID) {
		t.Fatal("the runner did not close the process on the hint")
	}
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
	waitConnsEnded(t, h, th.ID)
	assertOnline(t, h, th.ID, before, "after the idle close")
	if n := h.r.attachCount(); n != attaches {
		t.Fatalf("%d attaches after the close: nothing needed the runner", n-attaches)
	}

	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
		t.Fatalf("the run after the close: %+v", r)
	}
	if got := h.r.running(th.ID); got != "run1.2" {
		t.Fatalf("running %q, want process N+1", got)
	}
	assertOnline(t, h, th.ID, before, "after the resumed turn")
}

// A completed stop through the runner (a forced stop of the working turn):
// the process exits, the runner ends the connection, the run is interrupted,
// and the thread is idle and online with nothing retried.
func TestCompletedStopIsNotOffline(t *testing.T) {
	h := offlineHarness(t)
	th := h.create(askOpened())
	a1 := h.send(th.ID, "work")
	h.pendingRequest(th.ID)
	before := h.thread(th.ID).LastSeq

	h.mustDo(alice, forceStop(th.ID, "c-force"))
	waitFor(t, "the run interrupted", func() bool {
		return h.runs(th.ID)[0].Status == agent.RunInterrupted && h.thread(th.ID).Status == agent.ThreadIdle
	})
	waitConnsEnded(t, h, th.ID)
	assertOnline(t, h, th.ID, before, "after the stop")
	if r := h.runs(th.ID)[0]; r.ID != a1.RunID {
		t.Fatalf("run %+v", r)
	}

	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
		t.Fatalf("the run after the stop: %+v", r)
	}
	if fl := offlineFlags(t, h, th.ID, before); anyTrue(fl) {
		t.Fatalf("thread events sent offline: %v", fl)
	}
}

// A connection lost while a process runs is an outage: offline, one notice
// once reattaching fails too, a retry armed; online again on recovery.
func TestConnectionLossMidRunIsOffline(t *testing.T) {
	h := offlineHarness(t)
	th := h.create(askOpened())
	h.send(th.ID, "work")
	h.pendingRequest(th.ID)
	before := h.thread(th.ID).LastSeq

	h.r.mu.Lock()
	h.r.failAtt = 1
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "the thread offline", func() bool { return h.thread(th.ID).Offline })
	waitFor(t, "a retry armed", func() bool { return h.timers.armed(time.Hour) == 1 })
	if h.timers.fire(time.Hour) != 1 {
		t.Fatal("no retry to fire")
	}
	waitFor(t, "the reattach failed, with its notice", func() bool { return len(noticesOf(h, th.ID, "offline")) == 1 })
	waitFor(t, "the next retry armed", func() bool { return h.timers.armed(time.Hour) == 1 })
	if fl := offlineFlags(t, h, th.ID, before); len(fl) == 0 || !fl[len(fl)-1] {
		t.Fatalf("thread events since the loss: %v", fl)
	}

	h.timers.fire(time.Hour)
	waitFor(t, "the thread online again", func() bool { return !h.thread(th.ID).Offline })
	if fl := offlineFlags(t, h, th.ID, before); fl[len(fl)-1] {
		t.Fatalf("thread events since the loss: %v", fl)
	}
	if n := len(noticesOf(h, th.ID, "offline")); n != 1 {
		t.Fatalf("%d outage notices after the recovery", n)
	}
	if got := h.thread(th.ID); got.PendingRequestID == "" || got.Status != agent.ThreadWaiting {
		t.Fatalf("the run after the recovery: %+v", got)
	}
}

// After an idle close, a message that needs the runner and cannot reach the
// machine is an outage: offline with a notice and a retry; once the machine
// answers, the message is delivered and the thread is online.
func TestAttachFailureForAMessageIsOffline(t *testing.T) {
	h := offlineHarness(t)
	th := idleThread(t, h)
	waitArmed(t, h, idleAfter)
	h.timers.fire(idleAfter)
	waitHints(t, h, th.ID, 1)
	h.r.idleClose(th.ID)
	waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
	waitConnsEnded(t, h, th.ID)
	if h.thread(th.ID).Offline {
		t.Fatal("offline after the idle close")
	}

	h.r.mu.Lock()
	h.r.unreachable = true
	h.r.mu.Unlock()
	h.send(th.ID, "again")
	waitFor(t, "the thread offline", func() bool { return h.thread(th.ID).Offline })
	waitFor(t, "a retry armed", func() bool { return h.timers.armed(time.Hour) == 1 })
	if n := len(noticesOf(h, th.ID, "offline")); n != 1 {
		t.Fatalf("%d outage notices, want 1", n)
	}

	h.r.mu.Lock()
	h.r.unreachable = false
	h.r.mu.Unlock()
	h.timers.fire(time.Hour)
	h.waitIdle(th.ID, 2)
	waitFor(t, "the thread online again", func() bool { return !h.thread(th.ID).Offline })
}

// restartHub stops the manager and starts a new one on the same store, as a
// hub restart does.
func restartHub(t *testing.T, h *harness) {
	t.Helper()
	h.m.Close()
	h.m = h.newManager()
	if err := h.m.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// After a hub restart: (a) a thread with no process (idle-closed before) is
// not offline and nothing is dialled for it, even when an older hub stored
// the flag; (b) a thread whose process still runs is reattached and online;
// (c) a thread whose process runs on a machine that cannot be reached is
// offline with its notice, and a thread with no process on that machine is
// not, until a message needs the machine.
func TestOfflineAfterARestart(t *testing.T) {
	t.Run("a: no process", func(t *testing.T) {
		h := offlineHarness(t)
		th := idleThread(t, h)
		waitArmed(t, h, idleAfter)
		h.timers.fire(idleAfter)
		waitHints(t, h, th.ID, 1)
		h.r.idleClose(th.ID)
		waitFor(t, "the process forgotten", func() bool { return h.thread(th.ID).RunnerProc == "" })
		waitConnsEnded(t, h, th.ID)

		attaches := h.r.attachCount()
		restartHub(t, h)
		if got := h.thread(th.ID); got.Offline {
			t.Fatalf("offline after the restart: %+v", got)
		}

		// The flag as a hub with the defect left it.
		h.m.Close()
		yes := true
		if _, err := h.mem.CommitBatch(context.Background(), th.ID, store.Batch{ThreadPatch: &store.ThreadPatch{Offline: &yes}}); err != nil {
			t.Fatal(err)
		}
		updated := h.thread(th.ID).UpdatedAt
		before := h.thread(th.ID).LastSeq
		restartHub(t, h)
		got := h.thread(th.ID)
		if got.Offline || got.UpdatedAt != updated {
			t.Fatalf("a stored flag after the restart: offline %v, updated %d -> %d", got.Offline, updated, got.UpdatedAt)
		}
		if fl := offlineFlags(t, h, th.ID, before); len(fl) != 1 || fl[0] {
			t.Fatalf("thread events of the restart: %v", fl)
		}
		time.Sleep(20 * time.Millisecond)
		if n := h.r.attachCount(); n != attaches {
			t.Fatalf("%d attaches for a thread with no process", n-attaches)
		}
		h.send(th.ID, "again")
		h.waitIdle(th.ID, 2)
		if h.thread(th.ID).Offline {
			t.Fatal("offline after the next message")
		}
	})

	t.Run("b: process running", func(t *testing.T) {
		h := offlineHarness(t)
		th := idleThread(t, h)
		attaches := h.r.attachCount()
		restartHub(t, h)
		waitFor(t, "the process reattached", func() bool { return h.r.attachCount() > attaches })
		waitArmed(t, h, idleAfter)
		if got := h.thread(th.ID); got.Offline || got.RunnerProc != "run1.1" {
			t.Fatalf("after the restart: %+v", got)
		}
	})

	t.Run("c: machine unreachable", func(t *testing.T) {
		h := offlineHarness(t)
		running := idleThread(t, h)
		closed := idleThread(t, h)
		waitFor(t, "two idle timers", func() bool { return h.timers.armed(idleAfter) == 2 })
		h.timers.fire(idleAfter)
		waitHints(t, h, closed.ID, 1)
		h.r.idleClose(closed.ID)
		waitFor(t, "the process forgotten", func() bool { return h.thread(closed.ID).RunnerProc == "" })
		waitConnsEnded(t, h, closed.ID)
		if hs := h.r.hintsOf(running.ID); len(hs) != 1 {
			t.Fatalf("hints of the running thread: %+v", hs)
		}

		h.m.Close()
		h.r.mu.Lock()
		h.r.unreachable = true
		h.r.mu.Unlock()
		restartHub(t, h)
		waitFor(t, "the running thread offline", func() bool { return h.thread(running.ID).Offline })
		if n := len(noticesOf(h, running.ID, "offline")); n != 1 {
			t.Fatalf("%d outage notices, want 1", n)
		}
		if h.thread(closed.ID).Offline {
			t.Fatal("a thread with no process is offline without being tried")
		}
		h.send(closed.ID, "again")
		waitFor(t, "the thread offline once a message needs the machine", func() bool { return h.thread(closed.ID).Offline })
	})
}
