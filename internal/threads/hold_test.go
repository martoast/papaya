package threads

import (
	"slices"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

// A cold start (no runner yet) holds one transport from its first attach
// through the attach after the start, and releases it then: the steps share
// one connection, and none outlives the operation (reviews/cold-hub-b2dbc3a.md).
func TestColdStartHoldsOneTransportAcrossItsSteps(t *testing.T) {
	h := newHarness(t)
	h.r.mu.Lock()
	h.r.holdable = true
	h.r.mu.Unlock()
	th := h.create(echoAgent())
	h.send(th.ID, "hello")
	waitFor(t, "the run to complete", func() bool { return lastRun(h, th.ID).Status == agent.RunCompleted })
	h.r.mu.Lock()
	ev := slices.Clone(h.r.events)
	h.r.mu.Unlock()
	want := []string{"hold", "attach", "attach", "release"}
	if len(ev) < len(want) || !slices.Equal(ev[:len(want)], want) {
		t.Fatalf("events %v, want %v first", ev, want)
	}
	if n := slices.Index(ev, "release"); slices.Contains(ev[n+1:], "hold") {
		t.Fatalf("a second hold: %v", ev)
	}
}

// The actor stops while a cold start is held at the launch gate: the start's
// result, with its transport hold, may be queued (connRes is buffered) and
// never read, or dropped by the worker; either way the hold is released by
// the time the manager has closed (reviews/cold-hub-e62c1d7.md).
func TestColdStartHoldIsReleasedWhenTheActorStops(t *testing.T) {
	for i := range 12 {
		h := newHarness(t)
		g := withDispatchGate(h)
		h.r.mu.Lock()
		h.r.holdable = true
		h.r.mu.Unlock()
		th := h.create(echoAgent())
		reached, _ := holdLaunch(g, 1)
		h.send(th.ID, "go")
		waitClosed(t, "the launch held at the gate", reached)
		h.m.Close()
		h.r.mu.Lock()
		ev := slices.Clone(h.r.events)
		h.r.mu.Unlock()
		holds, releases := 0, 0
		for _, e := range ev {
			switch e {
			case "hold":
				holds++
			case "release":
				releases++
			}
		}
		if holds != 1 || releases != 1 {
			t.Fatalf("run %d: %d holds, %d releases after the manager closed: %v", i, holds, releases, ev)
		}
	}
}
