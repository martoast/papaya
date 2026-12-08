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
