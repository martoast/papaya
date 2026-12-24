package threads

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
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
	ft.log = ft.log[: read-1 : read-1]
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

// eofStops makes a Stop fail at once while no process runs, as a stopped
// runner's connection does when it ends.
type eofStops struct{ *fakeRunner }

func (r eofStops) Attach(ctx context.Context, t runner.Target, id string, after, gen int64) (runner.Conn, error) {
	c, err := r.fakeRunner.Attach(ctx, t, id, after, gen)
	if err != nil {
		return nil, err
	}
	return eofStopConn{c, r.fakeRunner, id}, nil
}

type eofStopConn struct {
	runner.Conn
	r  *fakeRunner
	id string
}

func (c eofStopConn) Stop(ctx context.Context, proc string, force bool) error {
	if c.r.running(c.id) == "" {
		return io.EOF
	}
	return c.Conn.Stop(ctx, proc, force)
}

// Next lets the failed stop be heard before the log is.
func (c eofStopConn) Next(ctx context.Context) (runner.RunnerFrame, error) {
	if c.r.running(c.id) == "" {
		time.Sleep(2 * time.Millisecond)
	}
	return c.Conn.Next(ctx)
}

// A stop forced while the machine was down does not keep the chat from
// reading that its agent ended: the run ends as stopped, and what waited runs.
func TestForcedStopWhileTheMachineWasDown(t *testing.T) {
	h := newHarness(t)
	var hold atomic.Bool
	hold.Store(true)
	echo := echoAgent()
	h.rebuild(func(c *Config) {
		c.Backoff = func(int) time.Duration { return 0 }
		c.Runners = eofStops{h.r}
	})
	th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
		var m struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(line, &m)
		if m.Type == "user" && hold.Load() {
			return nil
		}
		return echo(line)
	}))
	h.send(th.ID, "working")
	waitFor(t, "the turn written", func() bool { return len(userLines(h, th.ID)) == 1 })
	h.r.mu.Lock()
	h.r.endOnExit, h.r.failAtt = true, 1<<30 // the machine is down
	ft := h.r.threads[th.ID]
	proc := ft.proc
	ft.proc, ft.procSeq = "", 0
	h.r.mu.Unlock()
	h.r.breakConns(th.ID)
	waitFor(t, "offline", func() bool { return h.thread(th.ID).Offline })
	h.do(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID, Force: true})
	h.send(th.ID, "back to work")

	// It is up again, and its runner has written how the process ended.
	hold.Store(false)
	h.r.mu.Lock()
	ft.event(runner.Event{Event: runner.EventExit, Proc: proc, Reason: "the machine restarted", Code: -1})
	h.r.failAtt = 0
	h.r.mu.Unlock()
	h.waitIdle(th.ID, 2)
	rs := h.runs(th.ID)
	if rs[0].Status.Active() || rs[1].Status != agent.RunCompleted || h.thread(th.ID).Offline {
		t.Fatalf("runs %s, %s; offline %v", rs[0].Status, rs[1].Status, h.thread(th.ID).Offline)
	}
}

// The end of a cut-off agent took a number the hub had already read, so no
// line ever closes its run: once the log is read to its end and nothing runs
// there, the run is ended, as stopped when it was being stopped.
func TestOrphanedRunIsEnded(t *testing.T) {
	for _, forced := range []bool{false, true} {
		t.Run(fmt.Sprintf("forced %v", forced), func(t *testing.T) {
			h := newHarness(t)
			var hold atomic.Bool
			hold.Store(true)
			echo := echoAgent()
			h.rebuild(func(c *Config) { c.Backoff = func(int) time.Duration { return 0 } })
			th := h.create(scriptFunc(func(line json.RawMessage) []json.RawMessage {
				var m struct {
					Type string `json:"type"`
				}
				_ = json.Unmarshal(line, &m)
				if m.Type == "user" && hold.Load() {
					return []json.RawMessage{jsonLine(map[string]any{"type": "assistant", "message": map[string]any{"id": "x", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": "on it"}}}})}
				}
				return echo(line)
			}))
			h.send(th.ID, "working")
			waitFor(t, "written, and stored as read", func() bool {
				if len(userLines(h, th.ID)) != 1 {
					return false
				}
				h.r.mu.Lock()
				defer h.r.mu.Unlock()
				ft := h.r.threads[th.ID]
				return len(ft.log) > 3 && h.thread(th.ID).RunnerSeq >= int64(len(ft.log))-1
			})
			time.Sleep(20 * time.Millisecond)
			h.r.emit(th.ID, jsonLine(map[string]any{"type": "system", "subtype": "compact_boundary", "uuid": "c", "compact_metadata": map[string]any{"pre_tokens": 1, "trigger": "auto"}}))
			waitFor(t, "the last line stored as read", func() bool {
				h.r.mu.Lock()
				n := int64(len(h.r.threads[th.ID].log))
				h.r.mu.Unlock()
				return h.thread(th.ID).RunnerSeq == n
			})
			h.r.mu.Lock()
			h.r.endOnExit, h.r.failAtt = true, 1<<30
			ft := h.r.threads[th.ID]
			proc := ft.proc
			ft.proc, ft.procSeq = "", 0
			h.r.mu.Unlock()
			h.r.breakConns(th.ID)
			waitFor(t, "offline", func() bool { return h.thread(th.ID).Offline })
			if forced {
				h.do(alice, agent.ClientCommand{Type: agent.CmdRunInterrupt, ThreadID: th.ID, Force: true})
			}
			h.send(th.ID, "back to work")

			// The last line is lost; the exit takes its number.
			hold.Store(false)
			h.m.Close()
			h.r.mu.Lock()
			ft.log = ft.log[: len(ft.log)-1 : len(ft.log)-1]
			ft.event(runner.Event{Event: runner.EventExit, Proc: proc, Reason: "the machine restarted", Code: -1})
			h.r.failAtt = 0
			h.r.mu.Unlock()
			h.m = h.newManager()
			h.send(th.ID, "hello?")
			h.waitIdle(th.ID, 3)
			rs := h.runs(th.ID)
			want := agent.RunFailed
			if forced {
				want = agent.RunInterrupted
			}
			if rs[0].Status != want || rs[1].Status != agent.RunCompleted || rs[2].Status != agent.RunCompleted {
				t.Fatalf("runs %s, %s, %s", rs[0].Status, rs[1].Status, rs[2].Status)
			}
			if got := h.thread(th.ID); got.Offline || got.LastError != "" {
				t.Fatalf("%+v", got)
			}
		})
	}
}
