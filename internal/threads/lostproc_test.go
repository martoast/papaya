package threads

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/runner"
)

// A machine that lost power: the runner has ended and its log never says so.
// The hub does not take each attach for a recovery (it waits longer and
// longer, offline all along); once the exit is in the log, the message that
// was running fails and the one waiting is answered.
func TestLostProcessBacksOffThenSettles(t *testing.T) {
	h := newHarness(t)
	var mu sync.Mutex
	worst := 0
	h.rebuild(func(c *Config) {
		c.Backoff = func(n int) time.Duration {
			mu.Lock()
			defer mu.Unlock()
			worst = max(worst, n)
			return 0
		}
	})
	hold := true
	echo := echoAgent()
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && hold {
			return nil
		}
		return echo(line)
	}))
	h.send(th.ID, "working")
	waitFor(t, "the turn written", func() bool { return len(userLines(h, th.ID)) == 1 })

	h.r.mu.Lock()
	h.r.endOnExit = true
	ft := h.r.threads[th.ID]
	proc := ft.proc
	ft.proc, ft.procSeq = "", 0
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "the waits to grow", func() bool { mu.Lock(); defer mu.Unlock(); return worst >= 5 })
	for i := 0; i < 50; i++ {
		if !h.thread(th.ID).Offline {
			t.Fatal("shown as reached though nothing runs there")
		}
		time.Sleep(time.Millisecond)
	}
	if got := h.thread(th.ID); got.ActiveRunID == "" {
		t.Fatal("setup: the run ended by itself")
	}

	h.r.mu.Lock()
	hold = false
	ft.event(runner.Event{Event: runner.EventExit, Proc: proc, Reason: "the machine restarted", Code: -1})
	h.r.mu.Unlock()
	waitFor(t, "the run settled", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	waitFor(t, "reachable again", func() bool { return !h.thread(th.ID).Offline })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted {
		t.Fatalf("the next message: %+v", r)
	}
}

// The disk lost lines the hub had read: the machine's runner is brought up to
// date before the attach, since only the current one repairs the log.
func TestLostLinesBringTheRunnerUpToDate(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(c *Config) { c.Backoff = func(int) time.Duration { return 0 } })
	hold := true
	echo := echoAgent()
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && hold {
			return nil
		}
		return echo(line)
	}))
	h.send(th.ID, "working")
	waitFor(t, "the turn written", func() bool { return len(userLines(h, th.ID)) == 1 })
	// Every line is read by the hub, then given a moment to be applied.
	waitFor(t, "all read", func() bool {
		h.r.mu.Lock()
		defer h.r.mu.Unlock()
		ft := h.r.threads[th.ID]
		return len(ft.conns) > 0 && ft.conns[len(ft.conns)-1].pos == int64(len(ft.log))
	})
	time.Sleep(20 * time.Millisecond)

	h.r.mu.Lock()
	h.r.endOnExit = true
	ft := h.r.threads[th.ID]
	proc := ft.proc
	ft.proc, ft.procSeq = "", 0
	read := len(ft.log)
	ft.log = ft.log[:read-1:read-1]
	before := h.r.ensured
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "the runner checked", func() bool { h.r.mu.Lock(); defer h.r.mu.Unlock(); return h.r.ensured > before })

	// What the current runner does then: fill, and write the exit after.
	h.r.mu.Lock()
	hold = false
	for len(ft.log) < read {
		ft.event(runner.Event{Event: "lost"})
	}
	ft.event(runner.Event{Event: runner.EventExit, Proc: proc, Reason: "the machine restarted", Code: -1})
	h.r.mu.Unlock()
	waitFor(t, "the run settled", func() bool { return h.runs(th.ID)[0].Status == agent.RunFailed })
	h.send(th.ID, "again")
	h.waitIdle(th.ID, 2)
	if r := h.runs(th.ID)[1]; r.Status != agent.RunCompleted || h.thread(th.ID).Offline {
		t.Fatalf("the next message: %+v", r)
	}
}
