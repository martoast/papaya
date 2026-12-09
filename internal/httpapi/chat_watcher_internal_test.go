package httpapi

import (
	"testing"
	"time"

	"github.com/martoast/papaya/internal/conductor"
)

func TestWatcherSignals(t *testing.T) {
	var w watcher
	t0 := time.UnixMilli(1_800_000_000_000)
	at := func(m int) time.Time { return t0.Add(time.Duration(m) * time.Minute) }
	busy := conductor.Chat{ID: "a", Name: "A", State: "working", Seq: 1}
	failed := conductor.Chat{ID: "b", Name: "B", State: "failed", Failure: "boom"}
	kinds := func(s []watchSignal) (out []string) {
		for _, x := range s {
			out = append(out, x.ChatID+":"+x.Kind)
		}
		return
	}
	if got := kinds(w.observe([]conductor.Chat{busy, failed}, at(0))); len(got) != 0 {
		t.Fatalf("first look (already failed is not news): %v", got)
	}
	// A working chat whose events move is fine; one that goes quiet is silent.
	busy.Seq = 2
	if got := w.observe([]conductor.Chat{busy, failed}, at(15)); len(got) != 0 {
		t.Fatalf("moving: %v", kinds(got))
	}
	if got := kinds(w.observe([]conductor.Chat{busy, failed}, at(36))); len(got) != 1 || got[0] != "a:silent" {
		t.Fatalf("quiet for 21 min: %v", got)
	}
	// Reported episodes come back only after watchRepeatAfter.
	if got := w.observe([]conductor.Chat{busy, failed}, at(60)); len(got) != 0 {
		t.Fatalf("repeat too soon: %v", kinds(got))
	}
	if got := kinds(w.observe([]conductor.Chat{busy, failed}, at(160))); len(got) != 1 || got[0] != "a:silent" {
		t.Fatalf("after two hours silent again, the failure not: %v", got)
	}
	// A new episode (failed again after recovering) is reported at once.
	failed.State = "idle"
	w.observe([]conductor.Chat{failed}, at(161))
	failed.State = "failed"
	if got := kinds(w.observe([]conductor.Chat{failed}, at(162))); len(got) != 1 || got[0] != "b:failed" {
		t.Fatalf("new episode: %v", got)
	}
}
