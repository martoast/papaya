package threads

import (
	"strconv"
	"testing"

	"github.com/martoast/papaya/internal/agent"
)

func snapshotActor(n int) *actor {
	a := &actor{m: &Manager{}, runs: make(map[string]agent.Run)}
	a.m.cfg.Now = func() int64 { return 1 }
	for i := 1; i <= n; i++ {
		id := strconv.Itoa(i)
		a.runs[id] = agent.Run{ID: id, Status: agent.RunCompleted, CompletedAt: int64(i)}
	}
	return a
}

func TestRunSnapshot(t *testing.T) {
	a := snapshotActor(10)
	a.runs["q"] = agent.Run{ID: "q", Status: agent.RunQueued}
	first := a.newBatch()
	first.syncStatus()
	if first.t.QueuedCount != 1 || first.t.LastRunEndedAt != 10 {
		t.Fatal("load must derive summary")
	}
	a.thread = first.t
	a.runSummaryReady = true
	pending := a.newBatch()
	pending.putRun(agent.Run{ID: "q", Status: agent.RunCompleted, CompletedAt: 20})
	pending.syncStatus()
	if pending.t.QueuedCount != 0 || pending.t.LastRunEndedAt != 20 {
		t.Fatal("change must update summary")
	}
	fresh := a.newBatch()
	fresh.syncStatus()
	if fresh.runsChanged || fresh.runs["q"].Status != agent.RunQueued || fresh.t.QueuedCount != 1 || fresh.t.LastRunEndedAt != 10 {
		t.Fatal("uncommitted change escaped batch")
	}
}

func BenchmarkRunSnapshot(b *testing.B) {
	for _, n := range []int{1, 2000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			a := snapshotActor(n)
			a.runSummaryReady = true
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				a.newBatch().syncStatus()
			}
		})
	}
}
