package hub

import (
	"testing"
	"time"
)

// A host that just failed the resumable scan is skipped by the next one, and
// asked again once unreachableFor has passed or it answers.
func TestUnreachableHostsAreSkippedForAWhile(t *testing.T) {
	h := &Hub{unreachable: map[Target]unreach{}}
	t1 := Target{Host: "workstation-2", User: "alice"}
	other := Target{Host: "workstation", User: "alice"}
	now := time.Now()

	if h.recentlyUnreachable(t1, now) {
		t.Fatal("unknown host treated as unreachable")
	}
	h.markReachable(t1, false, time.Now())
	if !h.recentlyUnreachable(t1, time.Now()) {
		t.Fatal("host that just failed was not skipped")
	}
	if h.recentlyUnreachable(other, time.Now()) {
		t.Fatal("one host failing skipped another")
	}
	if h.recentlyUnreachable(t1, time.Now().Add(unreachableFor+time.Second)) {
		t.Fatal("host still skipped after unreachableFor")
	}

	h.markReachable(t1, false, time.Now())
	h.markReachable(t1, true, time.Now())
	if h.recentlyUnreachable(t1, time.Now()) {
		t.Fatal("host that answered is still skipped")
	}
}

// A host that keeps failing is skipped for twice as long each time, up to
// unreachableMax; answering once resets it.
func TestUnreachableSkipGrowsWithRepeatedFailures(t *testing.T) {
	h := &Hub{unreachable: map[Target]unreach{}}
	t1 := Target{Host: "laptop", User: "alice"}
	h.markReachable(t1, false, time.Now())
	time.Sleep(time.Millisecond)
	h.markReachable(t1, false, time.Now())
	if !h.recentlyUnreachable(t1, time.Now().Add(unreachableFor+time.Second)) {
		t.Fatal("a second failure is not skipped for longer")
	}
	for range 20 {
		time.Sleep(time.Millisecond)
		h.markReachable(t1, false, time.Now())
	}
	if !h.recentlyUnreachable(t1, time.Now().Add(unreachableMax-time.Minute)) {
		t.Fatal("not skipped up to the cap")
	}
	if h.recentlyUnreachable(t1, time.Now().Add(unreachableMax+time.Second)) {
		t.Fatal("skipped past the cap")
	}
	h.markReachable(t1, true, time.Now())
	h.markReachable(t1, false, time.Now())
	if h.recentlyUnreachable(t1, time.Now().Add(unreachableFor+time.Second)) {
		t.Fatal("an answer did not reset the run of failures")
	}
}

// Concurrent scans that share one failed dial count one failure: an attempt
// that began before the last counted failure adds nothing.
func TestUnreachableConcurrentFailuresCountOnce(t *testing.T) {
	h := &Hub{unreachable: map[Target]unreach{}}
	t1 := Target{Host: "laptop", User: "alice"}
	began := time.Now()
	time.Sleep(time.Millisecond)
	h.markReachable(t1, false, began)
	h.markReachable(t1, false, began) // the other scan, same attempt window
	if h.recentlyUnreachable(t1, time.Now().Add(unreachableFor+time.Second)) {
		t.Fatal("one outage counted twice")
	}
}

// A failed scan that began before the host was seen answering again (a
// terminal reached it meanwhile) does not bring the skip back.
func TestUnreachableOlderFailureAfterRecoveryIsIgnored(t *testing.T) {
	h := &Hub{unreachable: map[Target]unreach{}}
	t1 := Target{Host: "laptop", User: "alice"}
	began := time.Now()
	time.Sleep(time.Millisecond)
	h.markReachable(t1, true, time.Now()) // recovery seen
	h.markReachable(t1, false, began)     // the slow, older scan's failure
	if h.recentlyUnreachable(t1, time.Now()) {
		t.Fatal("an older failure hid a recovered host")
	}
	time.Sleep(time.Millisecond)
	h.markReachable(t1, false, time.Now())
	if !h.recentlyUnreachable(t1, time.Now()) {
		t.Fatal("a newer failure is not counted")
	}
}
