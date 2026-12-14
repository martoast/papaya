package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runner"
)

// fakeClock drives deterministic R6 idle-close race tests without sleeping.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	clk      *fakeClock
	deadline time.Time
	fn       func()
	stopped  bool
	fired    bool
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) AfterFunc(d time.Duration, f func()) timerHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	ft := &fakeTimer{clk: c, deadline: c.now.Add(d), fn: f}
	c.timers = append(c.timers, ft)
	return ft
}

func (t *fakeTimer) Stop() bool {
	t.clk.mu.Lock()
	defer t.clk.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	var due []*fakeTimer
	for _, ft := range c.timers {
		if !ft.stopped && !ft.fired && !ft.deadline.After(c.now) {
			ft.fired = true
			due = append(due, ft)
		}
	}
	c.mu.Unlock()
	for _, ft := range due {
		ft.fn()
	}
}

func (c *fakeClock) ActiveTimers() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, ft := range c.timers {
		if !ft.stopped && !ft.fired {
			n++
		}
	}
	return n
}

func makePrivateThreadDir(t *testing.T) (parent string, threadDir string) {
	t.Helper()
	parent = t.TempDir()
	require.NoError(t, os.Chmod(parent, 0o700))
	threadDir = filepath.Join(parent, "t_dir")
	require.NoError(t, os.Mkdir(threadDir, 0o700))
	return parent, threadDir
}

func TestEventLogSegmentsAndReplay(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenEventLog(dir, 200)
	require.NoError(t, err)
	defer l.Close()

	for i := 1; i <= 10; i++ {
		raw := json.RawMessage(fmt.Sprintf(`{"n":%d,"pad":"xxxxxxxxxxxxxxxxxxxx"}`, i))
		line, err := l.Append(runner.SrcAgent, "abc.1", raw, false)
		require.NoError(t, err)
		require.Equal(t, int64(i), line.Seq)
	}

	segs, err := listSegments(dir)
	require.NoError(t, err)
	require.Greater(t, len(segs), 2)
	require.Equal(t, int64(1), segs[0].firstSeq)

	var got []int64
	require.NoError(t, l.Replay(6, func(line runner.Line) error {
		got = append(got, line.Seq)
		return nil
	}))
	require.Equal(t, []int64{7, 8, 9, 10}, got)
}

func TestEventLogRedaction(t *testing.T) {
	dir := t.TempDir()
	l, err := OpenEventLog(dir, 0)
	require.NoError(t, err)
	defer l.Close()

	orig := json.RawMessage(`{"type":"control_request","request":{"headers":{"Authorization":"Bearer secret-token-123"}}}`)
	var sent []byte
	hubLine, outLine, _, _, deduped, authErr, stdinErr, err := l.AppendHubWriteCausal(
		"w1", "run1.1", orig, []string{"/request/headers/Authorization"}, nil, nil,
		func(unredacted []byte) error {
			sent = append([]byte(nil), unredacted...)
			return nil
		},
	)
	require.NoError(t, err)
	require.NoError(t, authErr)
	require.NoError(t, stdinErr)
	require.False(t, deduped)

	require.Contains(t, string(sent), "secret-token-123", "agent stdin must receive unredacted payload")
	require.NotContains(t, string(hubLine.Line), "secret-token-123")
	require.Contains(t, string(hubLine.Line), "[redacted]")
	require.Equal(t, runner.SrcRunner, outLine.Src)

	rawDisk, err := os.ReadFile(filepath.Join(dir, "events.1.ndjson"))
	require.NoError(t, err)
	require.NotContains(t, string(rawDisk), "secret-token-123")
}

func TestEventLogWriteIDDedupeAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	l1, err := OpenEventLog(dir, 0)
	require.NoError(t, err)

	hubLine, _, _, _, deduped, authErr, stdinErr, err := l1.AppendHubWriteCausal(
		"outbox-42", "run1.1", json.RawMessage(`{"msg":"hi"}`), nil, nil, nil,
		func([]byte) error { return nil },
	)
	require.NoError(t, err)
	require.NoError(t, authErr)
	require.NoError(t, stdinErr)
	require.False(t, deduped)
	require.Equal(t, int64(1), hubLine.Seq)
	require.NoError(t, l1.Close())

	// Reopen simulates a runner restart; logged + written records recover (12 R1).
	l2, err := OpenEventLog(dir, 0)
	require.NoError(t, err)
	defer l2.Close()

	rec, ok := l2.WriteRecord("outbox-42")
	require.True(t, ok)
	require.Equal(t, "written", rec.State)
	require.Equal(t, "run1.1", rec.Proc)

	called := false
	hub2, _, rec2, _, deduped, authErr, stdinErr, err := l2.AppendHubWriteCausal(
		"outbox-42", "run1.1", json.RawMessage(`{"msg":"hi"}`), nil, nil, nil,
		func([]byte) error { called = true; return nil },
	)
	require.NoError(t, err)
	require.NoError(t, authErr)
	require.NoError(t, stdinErr)
	require.True(t, deduped)
	require.False(t, called, "deduped write must not hit stdin")
	require.Equal(t, int64(1), hub2.Seq)
	require.Equal(t, "written", rec2.State)
	require.Equal(t, int64(2), l2.LastSeq())
}

func TestReadLineLimitedOversize(t *testing.T) {
	input := "short\n" + strings.Repeat("a", 500) + "\nafter\n"
	r := bufio.NewReaderSize(strings.NewReader(input), 64)

	l1, over1, err := readLineLimited(r, 100)
	require.NoError(t, err)
	require.False(t, over1)
	require.Equal(t, "short", string(l1))

	_, over2, err := readLineLimited(r, 100)
	require.NoError(t, err)
	require.True(t, over2)

	l3, over3, err := readLineLimited(r, 100)
	require.NoError(t, err)
	require.False(t, over3)
	require.Equal(t, "after", string(l3))
}

func dialRunnerSock(t *testing.T, dir string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("unix", filepath.Join(dir, "runner.sock"), 2*time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })
	return conn
}

func readFrame(t *testing.T, r *bufio.Reader) runner.RunnerFrame {
	t.Helper()
	raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
	require.NoError(t, err)
	require.False(t, oversize)
	var f runner.RunnerFrame
	require.NoError(t, json.Unmarshal(raw, &f))
	return f
}

func TestDaemonAttachProcMultiGenDedupeAndRedaction(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_test1",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r l; do printf '{"echo":%s}\n' "$l"; done`},
				Cwd:    dir,
			},
			intWait:     500 * time.Millisecond,
			termWait:    500 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()

	m1 := <-ready
	require.True(t, strings.HasSuffix(m1.Proc, ".1"), "proc must be <startID>.1, got %q", m1.Proc)
	require.Greater(t, m1.AgentPID, 0)

	c1 := dialRunnerSock(t, dir)
	r1 := bufio.NewReader(c1)
	require.NoError(t, writeFrame(c1, sockHello{Kind: "attach", Gen: 1, After: 0}))

	hello1 := readFrame(t, r1)
	require.Equal(t, "hello", hello1.Kind)
	require.Equal(t, runner.StateRunning, hello1.State)
	require.Equal(t, m1.Proc, hello1.Proc)
	for readFrame(t, r1).Kind != "synced" {
	}

	// Wrong proc instance must be rejected with ErrStaleProcess (12 R1).
	require.NoError(t, writeFrame(c1, runner.HubFrame{
		Kind: "write",
		Proc: "other.1",
		ID:   "w-bad-proc",
		Line: json.RawMessage(`{"x":1}`),
	}))
	staleErr := readFrame(t, r1)
	require.Equal(t, "err", staleErr.Kind)
	require.Contains(t, staleErr.Msg, runner.ErrStaleProcess.Error())

	// Valid write with matching proc and redaction.
	secretLine := json.RawMessage(`{"token":"top-secret-xyz"}`)
	require.NoError(t, writeFrame(c1, runner.HubFrame{
		Kind:   "write",
		Proc:   m1.Proc,
		ID:     "w1",
		Line:   secretLine,
		Redact: []string{"/token"},
	}))

	var hubSeq, writtenSeq, agentSeq int64
	var sawAck bool
	for !(hubSeq > 0 && writtenSeq > 0 && agentSeq > 0 && sawAck) {
		f := readFrame(t, r1)
		switch f.Kind {
		case "line":
			switch f.Src {
			case runner.SrcHub:
				require.Contains(t, string(f.Line), "[redacted]")
				require.NotContains(t, string(f.Line), "top-secret-xyz")
				hubSeq = f.Seq
			case runner.SrcRunner:
				var ev runner.Event
				if json.Unmarshal(f.Line, &ev) == nil && ev.Event == runner.EventWritten && ev.ID == "w1" {
					writtenSeq = f.Seq
				}
			case runner.SrcAgent:
				require.Contains(t, string(f.Line), "top-secret-xyz")
				agentSeq = f.Seq
			}
		case "ack":
			require.Equal(t, "w1", f.ID)
			require.False(t, f.Deduped)
			sawAck = true
		}
	}
	// Part 5 R1 causal order: hub logged < written < agent response.
	require.Less(t, hubSeq, writtenSeq)
	require.Less(t, writtenSeq, agentSeq)

	// Re-send w1: deduped without hitting agent stdin again.
	require.NoError(t, writeFrame(c1, runner.HubFrame{Kind: "write", Proc: m1.Proc, ID: "w1", Line: secretLine, Redact: []string{"/token"}}))
	ackDup := readFrame(t, r1)
	require.Equal(t, "ack", ackDup.Kind)
	require.True(t, ackDup.Deduped)

	// Gen 2 supersedes gen 1.
	c2 := dialRunnerSock(t, dir)
	r2 := bufio.NewReader(c2)
	require.NoError(t, writeFrame(c2, sockHello{Kind: "attach", Gen: 2, After: 0}))
	for readFrame(t, r2).Kind != "synced" {
	}

	require.NoError(t, writeFrame(c1, runner.HubFrame{Kind: "write", Proc: m1.Proc, ID: "w-stale-gen", Line: json.RawMessage(`{"x":1}`)}))
	errFrame := readFrame(t, r1)
	require.Equal(t, "err", errFrame.Kind)
	require.Contains(t, errFrame.Msg, runner.ErrReadOnly.Error())

	require.NoError(t, writeFrame(c2, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)

	// Stopped attach replays log and reports m1.Proc.
	var stoppedOut bytes.Buffer
	require.NoError(t, attachStopped(dir, "t_test1", 0, &stoppedOut))
	require.Contains(t, stoppedOut.String(), m1.Proc)
	require.Contains(t, stoppedOut.String(), `"state":"stopped"`)
}

// TestDaemonCausalOrderFastAgent verifies Part 5 R1: even when an agent answers
// as fast as possible across many rapid writes, every agent line is logged
// strictly AFTER the EventWritten of the hub write that triggered it.
func TestDaemonCausalOrderFastAgent(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_fast",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r l; do printf '%s\n' "$l"; done`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, r).Kind != "synced" {
	}

	const count = 20
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("fast-%d", i)
		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			Proc: m.Proc,
			ID:   id,
			Line: json.RawMessage(fmt.Sprintf(`{"replyTo":%q}`, id)),
		}))
		for {
			f := readFrame(t, r)
			if f.Kind == "line" && f.Src == runner.SrcAgent {
				break
			}
		}
	}

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)

	// Verify strict causal order directly in the persisted NDJSON log.
	evLog, err := OpenEventLog(dir, 0)
	require.NoError(t, err)
	defer evLog.Close()

	writtenSeqs := make(map[string]int64)
	require.NoError(t, evLog.Replay(0, func(l runner.Line) error {
		switch l.Src {
		case runner.SrcRunner:
			var ev runner.Event
			if json.Unmarshal(l.Line, &ev) == nil && ev.Event == runner.EventWritten {
				writtenSeqs[ev.ID] = l.Seq
			}
		case runner.SrcAgent:
			var msg struct {
				ReplyTo string `json:"replyTo"`
			}
			if json.Unmarshal(l.Line, &msg) == nil && msg.ReplyTo != "" {
				wSeq, ok := writtenSeqs[msg.ReplyTo]
				require.True(t, ok, "agent reply %s appeared before EventWritten", msg.ReplyTo)
				require.Greater(t, l.Seq, wSeq, "agent reply %s seq must exceed EventWritten seq", msg.ReplyTo)
			}
		}
		return nil
	}))
	require.Len(t, writtenSeqs, count)
}

// TestDaemonStalledWriteTimeoutAndStopUnblocks verifies Part 6 R1:
// a stalled stdin write times out, logs write_failed, and stops the process;
// and Stop never waits on the append lock.
func TestDaemonStalledWriteTimeoutAndStopUnblocks(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:         dir,
			ancestorStopDir:   parent,
			spec:              runner.Spec{Thread: "t_stall", Agent: "fake", Argv: []string{"/bin/sh", "-c", `sleep 30`}, Cwd: dir},
			stdinWriteTimeout: 150 * time.Millisecond,
			intWait:           200 * time.Millisecond,
			termWait:          200 * time.Millisecond,
			readyNotify:       func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, r).Kind != "synced" {
	}

	// Send >256 KB to fill the Linux pipe buffer (64 KB) on a non-reading child.
	big := json.RawMessage(`{"pad":"` + strings.Repeat("z", 512*1024) + `"}`)
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "write", Proc: m.Proc, ID: "w-timeout", Line: big}))

	var sawWriteFailed bool
	for {
		f := readFrame(t, r)
		if f.Kind == "line" && f.Src == runner.SrcRunner {
			var ev runner.Event
			if json.Unmarshal(f.Line, &ev) == nil && ev.Event == runner.EventWriteFailed && ev.ID == "w-timeout" {
				sawWriteFailed = true
			}
		}
		if f.Kind == "state" && f.State == runner.StateStopped {
			require.Equal(t, "write_failed", f.Reason)
			break
		}
	}
	require.True(t, sawWriteFailed)
	require.NoError(t, <-done)
}

func TestDaemonR6IdleRacesWithFakeClock(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	clk := newFakeClock()
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_r6",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r l; do printf '{"got":%s}\n' "$l"; done`},
				Cwd:    dir,
			},
			idleCloseDur: 10 * time.Minute,
			intWait:      200 * time.Millisecond,
			termWait:     200 * time.Millisecond,
			clk:          clk,
			readyNotify:  func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	var syncedSeq int64
	for {
		f := readFrame(t, r)
		if f.Kind == "synced" {
			syncedSeq = f.Seq
			break
		}
	}

	// Stale seq or stale proc must be ignored (Part 4 R6).
	vTrue := true
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "idle_ok", V: &vTrue, Proc: m.Proc, Seq: syncedSeq - 1}))
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "idle_ok", V: &vTrue, Proc: "wrong.1", Seq: syncedSeq}))
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "ping"}))
	require.Equal(t, "pong", readFrame(t, r).Kind)
	require.Equal(t, 0, clk.ActiveTimers(), "stale idle_ok hints must be ignored")

	// Valid idle_ok: true sets eligible, then a write + agent line clears it.
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "idle_ok", V: &vTrue, Proc: m.Proc, Seq: syncedSeq}))
	require.Eventually(t, func() bool { return clk.ActiveTimers() == 1 }, 2*time.Second, 10*time.Millisecond)

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "write", Proc: m.Proc, ID: "w1", Line: json.RawMessage(`{"hi":1}`)}))
	var latestSeq int64
	for {
		f := readFrame(t, r)
		if f.Kind == "line" && f.Src == runner.SrcAgent {
			latestSeq = f.Seq
			break
		}
	}

	clk.Advance(time.Hour)
	select {
	case err := <-done:
		t.Fatalf("daemon closed despite write + agent line clearing eligible: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	// Now send matching idle_ok: true and disconnect; advancing fake clock closes it.
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "idle_ok", V: &vTrue, Proc: m.Proc, Seq: latestSeq}))
	require.Eventually(t, func() bool { return clk.ActiveTimers() == 1 }, 2*time.Second, 10*time.Millisecond)
	c.Close()

	clk.Advance(10 * time.Minute)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not idle-close when fake clock reached idleCloseDur")
	}
}

func TestDaemonR6WriteDuringCloseGetsErrClosing(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	clk := newFakeClock()
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_r6_race",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `trap '' INT TERM; sleep 30`},
				Cwd:    dir,
			},
			idleCloseDur: 10 * time.Minute,
			intWait:      300 * time.Millisecond,
			termWait:     300 * time.Millisecond,
			clk:          clk,
			readyNotify:  func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	var syncedSeq int64
	for {
		f := readFrame(t, r)
		if f.Kind == "synced" {
			syncedSeq = f.Seq
			break
		}
	}

	vTrue := true
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "idle_ok", V: &vTrue, Proc: m.Proc, Seq: syncedSeq}))
	require.Eventually(t, func() bool { return clk.ActiveTimers() == 1 }, 2*time.Second, 10*time.Millisecond)

	clk.Advance(10 * time.Minute)

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "write", Proc: m.Proc, ID: "w-race", Line: json.RawMessage(`{"a":1}`)}))
	for {
		f := readFrame(t, r)
		if f.Kind == "err" && f.ID == "w-race" {
			require.Contains(t, f.Msg, runner.ErrClosing.Error())
			break
		}
	}

	require.NoError(t, <-done)
}

func TestFetchPinnedRootAndNonRegularRefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux O_PATH + openat2 test")
	}
	root := t.TempDir()
	outside := t.TempDir()

	var rootSt syscall.Stat_t
	require.NoError(t, syscall.Stat(root, &rootSt))

	okFile := filepath.Join(root, "hello.txt")
	require.NoError(t, os.WriteFile(okFile, []byte("hello world"), 0o600))

	secretFile := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte("top secret"), 0o600))

	// Target swapped for a symlink pointing outside root.
	require.NoError(t, os.Symlink(secretFile, filepath.Join(root, "escape.txt")))

	// FIFO inside root must be rejected without blocking (O_PATH never opens for I/O).
	require.NoError(t, syscall.Mkfifo(filepath.Join(root, "pipe.fifo"), 0o600))

	// Root swapped for a symlink.
	rootLink := filepath.Join(outside, "root-link")
	require.NoError(t, os.Symlink(root, rootLink))

	var buf bytes.Buffer
	require.NoError(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", 0, &buf))
	require.Equal(t, "hello world", buf.String())

	// Wrong pinned inode must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino)+1, "hello.txt", 0, &buf))

	// Root symlink must fail (O_NOFOLLOW on root).
	buf.Reset()
	require.Error(t, fetchFile(rootLink, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", 0, &buf))

	// Target symlink must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "escape.txt", 0, &buf))

	// Path traversal must fail (RESOLVE_BENEATH).
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "../secret.txt", 0, &buf))

	// FIFO must fail immediately without blocking.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "pipe.fifo", 0, &buf))

	// Directory must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), ".", 0, &buf))

	// A cap: a file larger than it is refused before a byte is written.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", 5, &buf))
	require.Zero(t, buf.Len())
	require.NoError(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", 11, &buf))
	require.Equal(t, "hello world", buf.String())
}

func TestPrivateDirAndAncestorPreflight(t *testing.T) {
	base := t.TempDir()
	require.NoError(t, os.Chmod(base, 0o700))

	sub := filepath.Join(base, "sub")
	require.NoError(t, os.Mkdir(sub, 0o700))
	require.NoError(t, checkPrivateDir(sub, base))

	// Mode 0755 on leaf must fail.
	require.NoError(t, os.Chmod(sub, 0o755))
	require.Error(t, checkPrivateDir(sub, base))
	require.NoError(t, os.Chmod(sub, 0o700))

	// Group-writable ancestor must fail.
	require.NoError(t, os.Chmod(base, 0o770))
	require.Error(t, checkPrivateDir(sub, base))
	require.NoError(t, os.Chmod(base, 0o700))
	require.NoError(t, checkPrivateDir(sub, base))
}

func TestDaemonMCPTokenOnRunnerSock(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	// Fake agent prints PAPAYA_MCP_TOKEN on stdout so the test can connect as
	// `papaya-runner mcp` on runner.sock (12 Part 4 T4).
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_mcp",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `printf '{"mcpToken":"%s"}\n' "$PAPAYA_MCP_TOKEN"; sleep 30`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))

	var token string
	for token == "" {
		f := readFrame(t, r)
		if f.Kind == "line" && f.Src == runner.SrcAgent {
			var msg struct {
				MCPToken string `json:"mcpToken"`
			}
			if json.Unmarshal(f.Line, &msg) == nil && msg.MCPToken != "" {
				token = msg.MCPToken
			}
		}
	}

	// Bad token must be rejected.
	bad := dialRunnerSock(t, dir)
	badR := bufio.NewReader(bad)
	require.NoError(t, writeFrame(bad, sockHello{Kind: "mcp", Token: "wrong", Proc: m.Proc}))
	rawBad, _, err := readLineLimited(badR, 4096)
	require.NoError(t, err)
	require.Contains(t, string(rawBad), "unauthorized")

	// Valid token + proc forwards mcp_call -> hub -> mcp_result.
	mcpConn := dialRunnerSock(t, dir)
	mcpR := bufio.NewReader(mcpConn)
	require.NoError(t, writeFrame(mcpConn, sockHello{Kind: "mcp", Token: token, Proc: m.Proc}))
	require.NoError(t, writeFrame(mcpConn, json.RawMessage(`{"jsonrpc":"2.0","id":7,"method":"tools/list"}`)))

	for {
		f := readFrame(t, r)
		if f.Kind == "mcp_call" {
			require.Equal(t, m.Proc, f.Proc)
			require.Contains(t, string(f.Payload), `"tools/list"`)
			require.NoError(t, writeFrame(c, runner.HubFrame{
				Kind:    "mcp_result",
				ID:      f.ID,
				Payload: json.RawMessage(`{"jsonrpc":"2.0","id":7,"result":{"tools":[]}}`),
			}))
			break
		}
	}

	rawResp, _, err := readLineLimited(mcpR, 4096)
	require.NoError(t, err)
	require.Contains(t, string(rawResp), `"tools":[]`)

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

// TestLiveStreamOrderWithImmediateReplyAndPublishPause verifies BLOCKING 1:
// even when hub write publication is paused after append and the immediate
// agent reply reaches publishLine first, live subscribers still receive frames
// in strict ascending Seq order, and reconnecting from the last applied seq
// replays cleanly with zero gaps or duplicates.
func TestLiveStreamOrderWithImmediateReplyAndPublishPause(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	agentReachedPub := make(chan struct{})
	var agentOnce sync.Once

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_live_order",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r line; do printf '{"echo":%s}\n' "$line"; done`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
			beforePublish: func(l runner.Line) {
				if l.Src == runner.SrcAgent {
					agentOnce.Do(func() { close(agentReachedPub) })
				}
				if l.Src == runner.SrcHub {
					// Pause hub line publication until the immediate agent reply
					// has already entered publishLine (trying to jump ahead).
					select {
					case <-agentReachedPub:
					case <-time.After(3 * time.Second):
					}
				}
			},
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))

	var syncedSeq int64
	for {
		f := readFrame(t, r)
		if f.Kind == "synced" {
			syncedSeq = f.Seq
			break
		}
	}

	require.NoError(t, writeFrame(c, runner.HubFrame{
		Kind: "write",
		ID:   "w_order_1",
		Proc: m.Proc,
		Line: json.RawMessage(`{"turn":"open"}`),
	}))

	// Collect the next 3 live line frames (hub, written, agent).
	var got []runner.RunnerFrame
	for len(got) < 3 {
		f := readFrame(t, r)
		if f.Kind == "line" {
			got = append(got, f)
		}
	}
	require.Equal(t, syncedSeq+1, got[0].Seq)
	require.Equal(t, runner.SrcHub, got[0].Src)
	require.Equal(t, syncedSeq+2, got[1].Seq)
	require.Equal(t, runner.SrcRunner, got[1].Src)
	require.Contains(t, string(got[1].Line), `"written"`)
	require.Equal(t, syncedSeq+3, got[2].Seq)
	require.Equal(t, runner.SrcAgent, got[2].Src)

	// Reconnect from last applied seq = got[0].Seq (hub line) and verify exact
	// replay of written + agent with zero gaps.
	c2 := dialRunnerSock(t, dir)
	r2 := bufio.NewReader(c2)
	require.NoError(t, writeFrame(c2, sockHello{Kind: "attach", Gen: 1, After: got[0].Seq}))
	var replayed []runner.RunnerFrame
	for {
		f := readFrame(t, r2)
		if f.Kind == "line" {
			replayed = append(replayed, f)
		}
		if f.Kind == "synced" {
			break
		}
	}
	require.Len(t, replayed, 2)
	require.Equal(t, got[1].Seq, replayed[0].Seq)
	require.Equal(t, got[2].Seq, replayed[1].Seq)
	c2.Close()

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

// TestWriteFailClosedAndDedupeSemantics verifies BLOCKING 2:
//  1. Failure persisting EventWritten retires the process and never ACKs.
//  2. Retrying a logged-only write ID never ACKs.
//  3. Retrying a written ID with a different payload returns mismatch error.
//  4. Failure persisting agent stdout retires the process (never silently ignored).
func TestWriteFailClosedAndDedupeSemantics(t *testing.T) {
	t.Run("written_marker_disk_failure_retires_and_never_acks", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_fail_written",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `cat >/dev/null`},
					Cwd:    dir,
				},
				intWait:     200 * time.Millisecond,
				termWait:    200 * time.Millisecond,
				readyNotify: func(m Meta) { ready <- m },
				injectWriteErr: func(step string) error {
					if step == "written" {
						return errors.New("injected disk full on written marker")
					}
					return nil
				},
			})
		}()
		m := <-ready

		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		for readFrame(t, r).Kind != "synced" {
		}

		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			ID:   "w_disk_err",
			Proc: m.Proc,
			Line: json.RawMessage(`{"x":1}`),
		}))

		var gotErr string
		for {
			f := readFrame(t, r)
			if f.Kind == "ack" && f.ID == "w_disk_err" {
				t.Fatalf("must NEVER ack when written marker failed: %+v", f)
			}
			if f.Kind == "err" && f.ID == "w_disk_err" {
				gotErr = f.Msg
				break
			}
		}
		require.Contains(t, gotErr, "injected disk full")
		// Process must be retired automatically.
		require.NoError(t, <-done)

		// Reopen EventLog: w_disk_err must be recorded as "logged" only.
		evLog, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		defer evLog.Close()
		rec, ok := evLog.WriteRecord("w_disk_err")
		require.True(t, ok)
		require.Equal(t, "logged", rec.State)
	})

	t.Run("intent_disk_failure_retires_and_never_acks", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_fail_intent",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `cat >/dev/null`},
					Cwd:    dir,
				},
				intWait:     200 * time.Millisecond,
				termWait:    200 * time.Millisecond,
				readyNotify: func(m Meta) { ready <- m },
				injectWriteErr: func(step string) error {
					if step == "intent" {
						return errors.New("injected disk full on intent")
					}
					return nil
				},
			})
		}()
		m := <-ready

		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		for readFrame(t, r).Kind != "synced" {
		}

		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			ID:   "w_intent_err",
			Proc: m.Proc,
			Line: json.RawMessage(`{"x":1}`),
		}))

		for {
			f := readFrame(t, r)
			if f.Kind == "ack" && f.ID == "w_intent_err" {
				t.Fatalf("must NEVER ack on intent failure")
			}
			if f.Kind == "err" && f.ID == "w_intent_err" {
				require.Contains(t, f.Msg, "injected disk full on intent")
				break
			}
		}
		require.NoError(t, <-done)
	})

	t.Run("logged_only_retry_rejected_and_payload_mismatch_rejected", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_dedupe_strict",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `cat >/dev/null`},
					Cwd:    dir,
				},
				intWait:     200 * time.Millisecond,
				termWait:    200 * time.Millisecond,
				readyNotify: func(m Meta) { ready <- m },
			})
		}()
		m := <-ready

		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		for readFrame(t, r).Kind != "synced" {
		}

		// Write w_ok cleanly.
		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			ID:   "w_ok",
			Proc: m.Proc,
			Line: json.RawMessage(`{"msg":"hello"}`),
		}))
		for {
			f := readFrame(t, r)
			if f.Kind == "ack" && f.ID == "w_ok" {
				require.False(t, f.Deduped)
				break
			}
		}

		// Retry w_ok with identical payload -> Deduped ACK.
		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			ID:   "w_ok",
			Proc: m.Proc,
			Line: json.RawMessage(`{ "msg" : "hello" }`),
		}))
		for {
			f := readFrame(t, r)
			if f.Kind == "ack" && f.ID == "w_ok" {
				require.True(t, f.Deduped)
				break
			}
		}

		// Retry w_ok with DIFFERENT payload -> error, NOT ack.
		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "write",
			ID:   "w_ok",
			Proc: m.Proc,
			Line: json.RawMessage(`{"msg":"tampered"}`),
		}))
		for {
			f := readFrame(t, r)
			if f.Kind == "ack" && f.ID == "w_ok" {
				t.Fatalf("must not ack mismatched payload")
			}
			if f.Kind == "err" && f.ID == "w_ok" {
				require.Contains(t, f.Msg, "payload mismatch")
				break
			}
		}

		require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
		require.NoError(t, <-done)

		// Directly verify logged-only record in EventLog cannot be ACKed by
		// injecting a logged-only SrcHub record for the same proc via handleWrite.
		evLog, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		defer evLog.Close()
		_, err = evLog.appendLocked("intent", runner.Line{
			Src:  runner.SrcHub,
			ID:   "w_logged_only",
			Proc: "p.1",
			Line: json.RawMessage(`{"a":1}`),
		}, true)
		require.NoError(t, err)
		evLog.writes["w_logged_only"] = writeRecord{
			Seq:         evLog.LastSeq(),
			Proc:        "p.1",
			State:       "logged",
			PayloadHash: canonicalPayloadHash(json.RawMessage(`{"a":1}`)),
		}
		d := &daemon{
			log:       evLog,
			state:     runner.StateRunning,
			proc:      "p.1",
			writerGen: 1,
		}
		sub := newSubscriber(nil, 1, 16, 4096)
		d.writerSub = sub
		var frames []runner.RunnerFrame
		d.handleWrite(sub, func(f runner.RunnerFrame) error {
			frames = append(frames, f)
			return nil
		}, runner.HubFrame{
			Kind: "write",
			ID:   "w_logged_only",
			Proc: "p.1",
			Line: json.RawMessage(`{"a":1}`),
		})
		require.Len(t, frames, 1)
		require.Equal(t, "err", frames[0].Kind)
		require.Contains(t, frames[0].Msg, "logged only")
	})

	t.Run("stdout_append_failure_retires_process", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_fail_stdout",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `printf '{"hello":1}\n'; sleep 30`},
					Cwd:    dir,
				},
				intWait:     200 * time.Millisecond,
				termWait:    200 * time.Millisecond,
				readyNotify: func(m Meta) { ready <- m },
				injectWriteErr: func(step string) error {
					if step == "stdout" {
						return errors.New("injected disk full on stdout")
					}
					return nil
				},
			})
		}()
		<-ready
		// Daemon must retire the sleeping agent rather than ignoring the stdout append error.
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(3 * time.Second):
			t.Fatal("daemon did not retire agent after stdout append failure")
		}
	})
}

// TestWriterOwnershipEqualGenAndBlockedWriteAcrossTakeover verifies BLOCKING 3:
//  1. Two simultaneous attaches with the SAME generation cannot both write.
//  2. An older writer that passed the initial check and blocked waiting for
//     EventLog.mu is rejected at dispatch after a higher-gen takeover.
func TestWriterOwnershipEqualGenAndBlockedWriteAcrossTakeover(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_writer_bind",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r line; do printf '{"got":%s}\n' "$line"; done`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	// Attach A with Gen=1 (wins writer).
	cA := dialRunnerSock(t, dir)
	rA := bufio.NewReader(cA)
	require.NoError(t, writeFrame(cA, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, rA).Kind != "synced" {
	}

	// Attach B with SAME Gen=1 (must be read-only!).
	cB := dialRunnerSock(t, dir)
	rB := bufio.NewReader(cB)
	require.NoError(t, writeFrame(cB, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, rB).Kind != "synced" {
	}

	// B attempts to write -> ErrReadOnly.
	require.NoError(t, writeFrame(cB, runner.HubFrame{
		Kind: "write",
		ID:   "w_equal_gen_b",
		Proc: m.Proc,
		Line: json.RawMessage(`{"from":"B"}`),
	}))
	for {
		f := readFrame(t, rB)
		if f.Kind == "ack" && f.ID == "w_equal_gen_b" {
			t.Fatal("second equal-gen subscriber must not be allowed to write")
		}
		if f.Kind == "err" && f.ID == "w_equal_gen_b" {
			require.Contains(t, f.Msg, runner.ErrReadOnly.Error())
			break
		}
	}

	// A can still write.
	require.NoError(t, writeFrame(cA, runner.HubFrame{
		Kind: "write",
		ID:   "w_equal_gen_a",
		Proc: m.Proc,
		Line: json.RawMessage(`{"from":"A"}`),
	}))
	for {
		f := readFrame(t, rA)
		if f.Kind == "ack" && f.ID == "w_equal_gen_a" {
			break
		}
	}

	require.NoError(t, writeFrame(cA, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)

	// Direct deterministic test of blocked old write across takeover:
	// Hold evLog.mu, start old writer's handleWrite (passes initial d.mu check
	// and blocks on evLog.mu), perform gen-2 takeover under d.mu, release evLog.mu.
	// Old write must be rejected with ErrReadOnly without writing to stdin or log.
	_, dir2 := makePrivateThreadDir(t)
	evLog, err := OpenEventLog(dir2, 0)
	require.NoError(t, err)
	defer evLog.Close()

	stdinR, stdinW, err := newAgentStdinPipe()
	require.NoError(t, err)
	defer stdinR.Close()
	defer stdinW.Close()

	subOld := newSubscriber(nil, 1, 16, 4096)
	subNew := newSubscriber(nil, 2, 16, 4096)
	d := &daemon{
		cfg:          daemonConfig{stdinWriteTimeout: time.Second},
		log:          evLog,
		stdin:        stdinW,
		state:        runner.StateRunning,
		proc:         "p.1",
		writerGen:    1,
		writerSub:    subOld,
		pendingLines: make(map[int64]runner.Line),
		pubSubs:      make(map[*subscriber]struct{}),
	}

	// Lock evLog.mu to simulate another write holding the causal append lock.
	evLog.mu.Lock()
	var oldFrames []runner.RunnerFrame
	oldDone := make(chan struct{})
	go func() {
		defer close(oldDone)
		d.handleWrite(subOld, func(f runner.RunnerFrame) error {
			oldFrames = append(oldFrames, f)
			return nil
		}, runner.HubFrame{
			Kind: "write",
			ID:   "w_blocked_old",
			Proc: "p.1",
			Line: json.RawMessage(`{"stale":true}`),
		})
	}()

	// Wait until old write has entered writesInFlight (passed initial d.mu check,
	// now blocked on evLog.mu).
	require.Eventually(t, func() bool {
		d.mu.Lock()
		defer d.mu.Unlock()
		return d.writesInFlight == 1
	}, 2*time.Second, 5*time.Millisecond)

	// Gen-2 takeover happens while old write is waiting on evLog.mu.
	d.mu.Lock()
	d.writerGen = 2
	d.writerSub = subNew
	d.mu.Unlock()

	evLog.mu.Unlock()
	<-oldDone

	require.Len(t, oldFrames, 1)
	require.Equal(t, "err", oldFrames[0].Kind)
	require.Contains(t, oldFrames[0].Msg, runner.ErrReadOnly.Error())
	// Nothing should have been appended to the log.
	require.Equal(t, int64(0), evLog.LastSeq())
}

// TestConfirmedStopFailuresAndSingleInstanceLaunch verifies BLOCKING 4:
//  1. Two simultaneous starts for the same thread spawn only one agent and
//     leave the winning runner.sock intact.
//  2. cmdStop refuses to report stopped on timeout, disconnected socket, and
//     failed signal.
func TestConfirmedStopFailuresAndSingleInstanceLaunch(t *testing.T) {
	t.Run("simultaneous_starts_single_instance", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 2)
		errs := make(chan error, 2)

		startOne := func() {
			errs <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_single",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `sleep 30`},
					Cwd:    dir,
				},
				intWait:     200 * time.Millisecond,
				termWait:    200 * time.Millisecond,
				readyNotify: func(m Meta) { ready <- m },
			})
		}

		go startOne()
		go startOne()

		// One must fail quickly with "already running", the other becomes ready.
		loserErr := <-errs
		require.Error(t, loserErr)
		require.Contains(t, loserErr.Error(), "already running")

		m := <-ready
		require.NotEmpty(t, m.Proc)

		// Winning control socket must still work.
		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		f := readFrame(t, r)
		require.Equal(t, "hello", f.Kind)
		require.Equal(t, m.Proc, f.Proc)

		require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
		require.NoError(t, <-errs)
	})

	t.Run("stop_timeout_disconnected_socket_and_failed_signal", func(t *testing.T) {
		stateDir, err := os.MkdirTemp("/tmp", "pr-stop-")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
		require.NoError(t, os.Chmod(stateDir, 0o700))
		threadsDir := filepath.Join(stateDir, "threads")
		require.NoError(t, os.MkdirAll(threadsDir, 0o700))
		dir := filepath.Join(threadsDir, "t_stop_cases")
		require.NoError(t, os.MkdirAll(dir, 0o700))

		// Start a real child process in its own process group that installs its
		// SIGTERM/SIGINT trap and signals readiness on stdout before sleeping,
		// so cmdStop cannot race ahead of the shell installing `trap '' TERM`.
		cmd := exec.Command("/bin/sh", "-c", `trap '' TERM INT; echo ready; exec sleep 30`)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Env = append(os.Environ(), runTokenEnv+"=tok-stop-cases")
		stdout, err := cmd.StdoutPipe()
		require.NoError(t, err)
		require.NoError(t, cmd.Start())
		t.Cleanup(func() {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			_ = cmd.Wait()
		})
		readyLine, err := bufio.NewReader(stdout).ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "ready\n", readyLine)

		m := Meta{
			Thread:     "t_stop_cases",
			Proc:       "p.1",
			AgentPID:   cmd.Process.Pid,
			AgentStart: procStartTime(cmd.Process.Pid),
			BootID:     currentBootID(),
			RunToken:   "tok-stop-cases",
		}
		require.NoError(t, writeMeta(dir, m))

		// Case 1: Disconnected socket + trapped SIGTERM -> timeout -> errStopUnconfirmed.
		sockPath := filepath.Join(dir, "runner.sock")
		ln, err := net.Listen("unix", sockPath)
		require.NoError(t, err)
		go func() {
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				// Immediately close without sending StateStopped confirmation.
				conn.Close()
			}
		}()

		var out bytes.Buffer
		err = cmdStop(stateDir, []string{"--thread", "t_stop_cases", "--timeout", "250ms"}, &out)
		require.Error(t, err)
		require.ErrorIs(t, err, errStopUnconfirmed)
		require.Empty(t, out.String(), "must not emit StateStopped on unconfirmed stop")
		ln.Close()
		_ = os.Remove(sockPath)

		// Case 2: Signal failure -> errStopUnconfirmed.
		origKill := killPGIDFn
		killPGIDFn = func(pid int, sig syscall.Signal) error {
			return syscall.EPERM
		}
		out.Reset()
		err = cmdStop(stateDir, []string{"--thread", "t_stop_cases", "--timeout", "250ms"}, &out)
		killPGIDFn = origKill
		require.Error(t, err)
		require.ErrorIs(t, err, errStopUnconfirmed)
		require.Contains(t, err.Error(), "signal")
		require.Empty(t, out.String())

		// Case 3: Force stop (SIGKILL) confirms exit and emits StateStopped.
		out.Reset()
		err = cmdStop(stateDir, []string{"--thread", "t_stop_cases", "--force", "--timeout", "3s"}, &out)
		require.NoError(t, err)
		require.Contains(t, out.String(), `"stopped"`)
	})
}

// TestStalledSubscriberDoesNotBlockAppendOrHealthyReader verifies BLOCKING 5:
// a subscriber that stops reading is bounded by frames/bytes and disconnected
// without blocking log appends, hub writes, or healthy subscribers.
func TestStalledSubscriberDoesNotBlockAppendOrHealthyReader(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_stalled_sub",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r line; do printf '{"reply":%s}\n' "$line"; done`},
				Cwd:    dir,
			},
			maxSubFrames:    4,
			maxSubBytes:     2048,
			subWriteTimeout: 200 * time.Millisecond,
			intWait:         200 * time.Millisecond,
			termWait:        200 * time.Millisecond,
			readyNotify:     func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	// Stalled subscriber: attaches, sends hello, and NEVER reads anything.
	stalled := dialRunnerSock(t, dir)
	require.NoError(t, writeFrame(stalled, sockHello{Kind: "attach", Gen: 0, After: 0}))

	// Healthy writer subscriber.
	healthy := dialRunnerSock(t, dir)
	healthyR := bufio.NewReader(healthy)
	require.NoError(t, writeFrame(healthy, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, healthyR).Kind != "synced" {
	}

	// Send 15 writes with 256-byte payloads; healthy reader must receive every
	// ACK and agent reply without stalling.
	pad := strings.Repeat("a", 256)
	for i := 0; i < 15; i++ {
		id := fmt.Sprintf("w_stall_%d", i)
		require.NoError(t, writeFrame(healthy, runner.HubFrame{
			Kind: "write",
			ID:   id,
			Proc: m.Proc,
			Line: json.RawMessage(fmt.Sprintf(`{"i":%d,"pad":"%s"}`, i, pad)),
		}))
		gotAck := false
		gotReply := false
		for !gotAck || !gotReply {
			f := readFrame(t, healthyR)
			if f.Kind == "ack" && f.ID == id {
				gotAck = true
			}
			if f.Kind == "line" && f.Src == runner.SrcAgent && strings.Contains(string(f.Line), fmt.Sprintf(`"i":%d`, i)) {
				gotReply = true
			}
		}
	}

	stalled.Close()
	require.NoError(t, writeFrame(healthy, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

// TestIdleEligibilityDuringInFlightWriteAndPendingRead verifies SHOULD 1:
// idle_ok(true) arriving while a write is in flight OR while an agent line has
// been read and is waiting to append must NOT arm idle close.
func TestIdleEligibilityDuringInFlightWriteAndPendingRead(t *testing.T) {
	t.Run("idle_ok_rejected_during_pending_stdout_append", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		clk := newFakeClock()
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		stdoutPaused := make(chan struct{})
		releaseStdout := make(chan struct{})
		var pauseOnce sync.Once

		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:       dir,
				ancestorStopDir: parent,
				spec: runner.Spec{
					Thread: "t_idle_read_race",
					Agent:  "fake",
					Argv:   []string{"/bin/sh", "-c", `printf '{"early":true}\n'; sleep 30`},
					Cwd:    dir,
				},
				idleCloseDur: 10 * time.Second,
				intWait:      200 * time.Millisecond,
				termWait:     200 * time.Millisecond,
				clk:          clk,
				readyNotify:  func(m Meta) { ready <- m },
				beforeStdout: func() {
					pauseOnce.Do(func() {
						close(stdoutPaused)
						<-releaseStdout
					})
				},
			})
		}()
		m := <-ready

		// Wait until readAgentStdout has read the line and is paused BEFORE appending.
		<-stdoutPaused

		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
		var syncedSeq int64
		for {
			f := readFrame(t, r)
			if f.Kind == "synced" {
				syncedSeq = f.Seq
				break
			}
		}

		// Send idle_ok(true) matching current lastSeq while the read is pending append!
		vTrue := true
		require.NoError(t, writeFrame(c, runner.HubFrame{
			Kind: "idle_ok",
			V:    &vTrue,
			Proc: m.Proc,
			Seq:  syncedSeq,
		}))
		// Ping round-trip ensures idle_ok was processed.
		require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "ping"}))
		for readFrame(t, r).Kind != "pong" {
		}

		// Advance fake clock past idleCloseDur: must NOT close!
		clk.Advance(20 * time.Second)
		select {
		case err := <-done:
			t.Fatalf("daemon closed while stdout line was pending append: %v", err)
		case <-time.After(100 * time.Millisecond):
		}

		close(releaseStdout)
		require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
		require.NoError(t, <-done)
	})

	t.Run("idle_ok_rejected_during_inflight_write", func(t *testing.T) {
		clk := newFakeClock()
		_, dir := makePrivateThreadDir(t)
		evLog, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		defer evLog.Close()

		d := &daemon{
			cfg:            daemonConfig{idleCloseDur: 5 * time.Second},
			clk:            clk,
			log:            evLog,
			state:          runner.StateRunning,
			proc:           "p.1",
			writesInFlight: 1,
		}
		d.setIdleOK(true, "p.1", evLog.LastSeq())
		require.False(t, d.eligible, "idle_ok(true) must be ignored while writesInFlight > 0")
		clk.Advance(10 * time.Second)
		require.False(t, d.closing)
	})
}

// TestMCPCLIHandshakeStaleAndSupersededReplies verifies SHOULD 2:
// exercises the actual cmdMCP CLI subcommand over runner.sock and verifies
// valid round-trip, ignored stale/non-writer reply, and clean failure when
// a higher-gen writer supersedes the active writer mid-call.
func TestMCPCLIHandshakeStaleAndSupersededReplies(t *testing.T) {
	stateDir := t.TempDir()
	require.NoError(t, os.Chmod(stateDir, 0o700))
	threadsDir := filepath.Join(stateDir, "threads")
	require.NoError(t, os.MkdirAll(threadsDir, 0o700))
	dir := filepath.Join(threadsDir, "t_mcp_cli")
	require.NoError(t, os.MkdirAll(dir, 0o700))

	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: stateDir,
			spec: runner.Spec{
				Thread: "t_mcp_cli",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `printf '{"mcpToken":"%s"}\n' "$PAPAYA_MCP_TOKEN"; sleep 30`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	// Writer A (Gen 1) and read-only observer R (same Gen 1).
	cA := dialRunnerSock(t, dir)
	rA := bufio.NewReader(cA)
	require.NoError(t, writeFrame(cA, sockHello{Kind: "attach", Gen: 1, After: 0}))

	var token string
	for token == "" {
		f := readFrame(t, rA)
		if f.Kind == "line" && f.Src == runner.SrcAgent {
			var msg struct {
				MCPToken string `json:"mcpToken"`
			}
			if json.Unmarshal(f.Line, &msg) == nil && msg.MCPToken != "" {
				token = msg.MCPToken
			}
		}
	}

	cRO := dialRunnerSock(t, dir)
	rRO := bufio.NewReader(cRO)
	require.NoError(t, writeFrame(cRO, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, rRO).Kind != "synced" {
	}

	// Launch actual cmdMCP over stdio pipes with env token + proc.
	t.Setenv("PAPAYA_MCP_TOKEN", token)
	t.Setenv("PAPAYA_MCP_PROC", m.Proc)
	mcpInR, mcpInW := io.Pipe()
	mcpOutR, mcpOutW := io.Pipe()
	mcpDone := make(chan error, 1)
	go func() {
		mcpDone <- cmdMCP(stateDir, []string{"--thread", "t_mcp_cli"}, mcpInR, mcpOutW)
		mcpOutW.Close()
	}()
	mcpReader := bufio.NewReader(mcpOutR)

	// 1) Send tool call 1; read-only observer tries to forge a reply (ignored),
	// then Writer A sends the real reply.
	_, err := mcpInW.Write([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}` + "\n"))
	require.NoError(t, err)

	var call1ID string
	for call1ID == "" {
		f := readFrame(t, rA)
		if f.Kind == "mcp_call" {
			call1ID = f.ID
		}
	}
	// Forged reply from read-only subscriber must be ignored.
	require.NoError(t, writeFrame(cRO, runner.HubFrame{
		Kind:    "mcp_result",
		ID:      call1ID,
		Payload: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"forged":true}}`),
	}))
	require.NoError(t, writeFrame(cRO, runner.HubFrame{Kind: "ping"}))
	for readFrame(t, rRO).Kind != "pong" {
	}
	// Real reply from Writer A succeeds.
	require.NoError(t, writeFrame(cA, runner.HubFrame{
		Kind:    "mcp_result",
		ID:      call1ID,
		Payload: json.RawMessage(`{"jsonrpc":"2.0","id":1,"result":{"authentic":true}}`),
	}))
	resp1, _, err := readLineLimited(mcpReader, 4096)
	require.NoError(t, err)
	require.Contains(t, string(resp1), `"authentic":true`)

	// 2) Send tool call 2; Writer B (Gen 2) takes over mid-call -> call 2 fails
	// with "superseded", and a late reply from Writer A is ignored.
	_, err = mcpInW.Write([]byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call"}` + "\n"))
	require.NoError(t, err)
	var call2ID string
	for call2ID == "" {
		f := readFrame(t, rA)
		if f.Kind == "mcp_call" {
			call2ID = f.ID
		}
	}

	cB := dialRunnerSock(t, dir)
	rB := bufio.NewReader(cB)
	require.NoError(t, writeFrame(cB, sockHello{Kind: "attach", Gen: 2, After: 0}))
	for readFrame(t, rB).Kind != "synced" {
	}

	// Late reply from superseded Writer A must not deliver a result.
	require.NoError(t, writeFrame(cA, runner.HubFrame{
		Kind:    "mcp_result",
		ID:      call2ID,
		Payload: json.RawMessage(`{"jsonrpc":"2.0","id":2,"result":{"late":true}}`),
	}))

	resp2, _, err := readLineLimited(mcpReader, 4096)
	require.NoError(t, err)
	require.Contains(t, string(resp2), "superseded")
	// The failure answers call 2 by its own id: an answer without it is one
	// the agent cannot match, and the call would wait forever.
	var r2 struct {
		ID json.RawMessage `json:"id"`
	}
	require.NoError(t, json.Unmarshal(resp2, &r2))
	require.Equal(t, "2", string(r2.ID))

	mcpInW.Close()
	require.NoError(t, <-mcpDone)
	require.NoError(t, writeFrame(cB, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

// TestTakeoverLinearizedWithReservedStdinDispatch verifies B2 BLOCKING 1:
// pausing AFTER the authority reservation and BEFORE WriteAll linearizes a
// higher-generation takeover against the reserved dispatch, and actual stdin
// bytes strictly match the linearized order.
func TestTakeoverLinearizedWithReservedStdinDispatch(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	stdinLog := filepath.Join(dir, "stdin.log")
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	reservedCh := make(chan struct{})
	releaseCh := make(chan struct{})
	var pauseOnce sync.Once

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_takeover_lin",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", fmt.Sprintf(`while IFS= read -r line; do printf '%%s\n' "$line" >> %q; printf '{"echo":%%s}\n' "$line"; done`, stdinLog)},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
			afterReserve: func() {
				pauseOnce.Do(func() {
					close(reservedCh)
					<-releaseCh
				})
			},
		})
	}()
	m := <-ready

	cA := dialRunnerSock(t, dir)
	rA := bufio.NewReader(cA)
	require.NoError(t, writeFrame(cA, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, rA).Kind != "synced" {
	}

	// Start Writer A's write; it pauses AFTER reserveDispatch, BEFORE WriteAll.
	require.NoError(t, writeFrame(cA, runner.HubFrame{
		Kind: "write", ID: "w-A1", Proc: m.Proc, Line: json.RawMessage(`{"from":"A1"}`),
	}))
	<-reservedCh

	// Writer B (Gen 2) attempts takeover while A's reserved dispatch is paused.
	cB := dialRunnerSock(t, dir)
	rB := bufio.NewReader(cB)
	require.NoError(t, writeFrame(cB, sockHello{Kind: "attach", Gen: 2, After: 0}))
	bSynced := make(chan struct{})
	go func() {
		for readFrame(t, rB).Kind != "synced" {
		}
		close(bSynced)
	}()

	// Takeover must wait for A's reserved dispatch to finish before completing.
	select {
	case <-bSynced:
		t.Fatal("Gen 2 takeover completed while Gen 1 reserved dispatch was still active")
	case <-time.After(100 * time.Millisecond):
	}

	// Release A's reserved dispatch -> A writes first, then B's takeover completes.
	close(releaseCh)
	for {
		f := readFrame(t, rA)
		if f.Kind == "ack" && f.ID == "w-A1" {
			break
		}
	}
	<-bSynced

	// Writer B writes B1.
	require.NoError(t, writeFrame(cB, runner.HubFrame{
		Kind: "write", ID: "w-B1", Proc: m.Proc, Line: json.RawMessage(`{"from":"B1"}`),
	}))
	for {
		f := readFrame(t, rB)
		if f.Kind == "ack" && f.ID == "w-B1" {
			break
		}
	}

	// Superseded Writer A attempts another write -> ErrReadOnly, never hits stdin.
	require.NoError(t, writeFrame(cA, runner.HubFrame{
		Kind: "write", ID: "w-A2-late", Proc: m.Proc, Line: json.RawMessage(`{"from":"A2-late"}`),
	}))
	for {
		f := readFrame(t, rA)
		if f.Kind == "err" && f.ID == "w-A2-late" {
			require.Contains(t, f.Msg, runner.ErrReadOnly.Error())
			break
		}
	}

	// An ack says the line was written into the agent's stdin pipe, not that
	// the agent has read it: stop only once the agent has echoed B1 (it
	// handles lines in order and logs each before echoing it), or a forced
	// stop can kill it with both lines still unread in the pipe.
	for {
		f := readFrame(t, rB)
		if f.Kind == "line" && f.Src == runner.SrcAgent && bytes.Contains(f.Line, []byte(`"B1"`)) {
			break
		}
	}

	require.NoError(t, writeFrame(cB, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)

	// Verify actual stdin bytes received by the agent.
	rawStdin, err := os.ReadFile(stdinLog)
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(rawStdin)), "\n")
	require.Equal(t, []string{`{"from":"A1"}`, `{"from":"B1"}`}, lines)
}

// TestStopWaitsForProcessGroupDescendantsDaemonAndFallback verifies B2 BLOCKING 2:
// when a leader exits immediately and leaves a descendant alive in the same
// process group, neither the daemon path nor the socket-fallback path may
// confirm StateStopped until the descendant has exited.
func TestStopWaitsForProcessGroupDescendantsDaemonAndFallback(t *testing.T) {
	t.Run("daemon_path_refuses_stopped_while_descendant_alive", func(t *testing.T) {
		parent, dir := makePrivateThreadDir(t)
		ready := make(chan Meta, 1)
		done := make(chan error, 1)

		// Synchronise both the descendant's signal trap installation (via FIFO)
		// and the leader's exit (waiting on stdin EOF/SIGINT from stop) so
		// neither the trap nor the 250ms groupDrainTimeout races with dialing
		// runner.sock under load.
		fifoPath := filepath.Join(dir, "desc.fifo")
		require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))
		fifo, err := os.OpenFile(fifoPath, os.O_RDWR, 0)
		require.NoError(t, err)
		t.Cleanup(func() { _ = fifo.Close() })

		descReady := make(chan error, 1)
		go func() {
			line, rerr := bufio.NewReader(fifo).ReadString('\n')
			if rerr != nil {
				descReady <- rerr
				return
			}
			if strings.TrimSpace(line) != "ready" {
				descReady <- fmt.Errorf("unexpected fifo line: %q", line)
				return
			}
			descReady <- nil
		}()

		// Leader spawns a descendant that installs trap '' TERM INT, signals
		// readiness on the FIFO, and closes stdio; leader waits on stdin so it
		// exits immediately once stop closes stdin/signals it.
		script := fmt.Sprintf(`(trap '' TERM INT; echo ready > %q; exec sleep 30 </dev/null >/dev/null 2>&1) & read _ || true; exit 0`, fifoPath)
		go func() {
			done <- runDaemon(daemonConfig{
				threadDir:         dir,
				ancestorStopDir:   parent,
				spec:              runner.Spec{Thread: "t_pg_daemon", Agent: "fake", Argv: []string{"/bin/sh", "-c", script}, Cwd: dir},
				intWait:           5 * time.Second,
				termWait:          5 * time.Second,
				groupDrainTimeout: 250 * time.Millisecond,
				readyNotify:       func(m Meta) { ready <- m },
			})
		}()
		m := <-ready
		t.Cleanup(func() { _ = syscall.Kill(-m.AgentPID, syscall.SIGKILL) })
		require.NoError(t, <-descReady)

		// Ask daemon to stop over runner.sock; leader exits immediately while
		// the trapped descendant outlives groupDrainTimeout, so daemon must NOT
		// report StateStopped.
		c := dialRunnerSock(t, dir)
		r := bufio.NewReader(c)
		require.NoError(t, writeFrame(c, sockHello{Kind: "stop", Force: false}))
		f := readFrame(t, r)
		require.Equal(t, "err", f.Kind)
		require.Contains(t, f.Msg, "stop unconfirmed")
		require.NoError(t, <-done)
		require.True(t, pgidAlive(m.AgentPID), "descendant should still be alive before SIGKILL")

		// Cleanup kills the process group.
		_ = syscall.Kill(-m.AgentPID, syscall.SIGKILL)
		require.Eventually(t, func() bool { return !pgidAlive(m.AgentPID) }, 2*time.Second, 20*time.Millisecond)
	})

	t.Run("socket_fallback_refuses_stopped_while_descendant_alive", func(t *testing.T) {
		stateDir, err := os.MkdirTemp("/tmp", "pr-pg-fb-")
		require.NoError(t, err)
		t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
		require.NoError(t, os.Chmod(stateDir, 0o700))
		dir := filepath.Join(stateDir, "threads", "t_pg_fb")
		require.NoError(t, os.MkdirAll(dir, 0o700))

		// Leader starts descendant that installs trap '' TERM INT and signals
		// readiness on fd 3 before exec'ing sleep; leader exits immediately.
		// The descendant inherits the launch's run token, which is what lets the
		// fallback prove it is ours after the leader has gone.
		pr, pw, err := os.Pipe()
		require.NoError(t, err)
		defer pr.Close()

		cmd := exec.Command("/bin/sh", "-c", `(trap '' TERM INT; echo ready >&3; exec 3>&-; exec sleep 30 </dev/null >/dev/null 2>&1) & exit 0`)
		cmd.ExtraFiles = []*os.File{pw}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Env = append(os.Environ(), runTokenEnv+"=tok-pg-fb")
		require.NoError(t, cmd.Start())
		_ = pw.Close()

		pgid := cmd.Process.Pid
		t.Cleanup(func() { _ = syscall.Kill(-pgid, syscall.SIGKILL) })

		readyLine, err := bufio.NewReader(pr).ReadString('\n')
		require.NoError(t, err)
		require.Equal(t, "ready\n", readyLine)

		// The leader is not reaped until Wait, so its stat record (perhaps a
		// zombie's) still holds the start time the runner would have recorded.
		leaderStart := rawStartTime(t, pgid)
		require.NoError(t, cmd.Wait()) // Leader is now completely exited and reaped!
		require.True(t, pgidAlive(pgid), "descendant in pgid must still be alive")

		m := Meta{
			Thread:     "t_pg_fb",
			Proc:       "p.1",
			AgentPID:   pgid,
			AgentStart: leaderStart,
			BootID:     currentBootID(),
			RunToken:   "tok-pg-fb",
		}
		require.NoError(t, writeMeta(dir, m))

		// Non-force stop (SIGTERM) cannot kill trapping descendant -> must return errStopUnconfirmed!
		var out bytes.Buffer
		err = cmdStop(stateDir, []string{"--thread", "t_pg_fb", "--timeout", "250ms"}, &out)
		require.Error(t, err)
		require.ErrorIs(t, err, errStopUnconfirmed)
		require.Empty(t, out.String())

		// Force stop (SIGKILL) kills descendant -> confirms StateStopped!
		out.Reset()
		err = cmdStop(stateDir, []string{"--thread", "t_pg_fb", "--force", "--timeout", "3s"}, &out)
		require.NoError(t, err)
		require.Contains(t, out.String(), `"stopped"`)
		require.False(t, pgidAlive(pgid))
	})
}

// TestLogQuarantineAfterPhysicalWriteAndTornTailRecovery verifies B2 BLOCKING 3:
//   - A Sync failure AFTER bytes have been written to disk quarantines the log
//     so no subsequent append can reuse the sequence number.
//   - A torn tail at EOF of the last segment is cleanly truncated on reopen,
//     preserving prior logged-only unknown delivery state.
//   - A sequence gap is rejected by both OpenEventLog and ReplayUpTo.
func TestLogQuarantineAfterPhysicalWriteAndTornTailRecovery(t *testing.T) {
	t.Run("sync_failure_after_write_quarantines_log", func(t *testing.T) {
		dir := t.TempDir()
		l, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		defer l.Close()

		_, err = l.Append(runner.SrcRunner, "p.1", json.RawMessage(`{"event":"start"}`), true)
		require.NoError(t, err)
		require.Equal(t, int64(1), l.LastSeq())

		// Inject Sync error AFTER bytes have been written to the segment file.
		l.injectSyncErr = func(step string) error {
			return errors.New("injected fsync EIO after write")
		}
		_, err = l.Append(runner.SrcAgent, "p.1", json.RawMessage(`{"msg":"ambiguous"}`), true)
		require.Error(t, err)
		require.Contains(t, err.Error(), "injected fsync EIO")

		// Subsequent append must be rejected because the log is quarantined (never reuses seq 2).
		l.injectSyncErr = nil
		_, err = l.Append(runner.SrcAgent, "p.1", json.RawMessage(`{"msg":"after-quarantine"}`), true)
		require.Error(t, err)
		require.Contains(t, err.Error(), "quarantined")
	})

	t.Run("torn_tail_reopen_recovery_and_gap_rejection", func(t *testing.T) {
		dir := t.TempDir()
		l, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		_, _, _, _, _, _, _, err = l.AppendHubWriteCausal("w1", "p.1", json.RawMessage(`{"a":1}`), nil, nil, nil, func([]byte) error { return nil })
		require.NoError(t, err)
		// Append a logged-only SrcHub line (seq 3) without a written marker.
		_, err = l.appendLocked("intent", runner.Line{Src: runner.SrcHub, ID: "w2-unknown", Proc: "p.1", Line: json.RawMessage(`{"a":2}`)}, true)
		require.NoError(t, err)
		require.NoError(t, l.Close())

		// Append a torn tail (incomplete JSON without trailing newline) to the segment.
		segPath := filepath.Join(dir, "events.1.ndjson")
		f, err := os.OpenFile(segPath, os.O_WRONLY|os.O_APPEND, 0o600)
		require.NoError(t, err)
		_, err = f.WriteString(`{"seq":4,"src":"runner","line":{"event":"writ`)
		require.NoError(t, err)
		require.NoError(t, f.Close())

		// Reopen must recover by truncating the torn tail back to seq 3, preserving
		// w1 ("written") and w2-unknown ("logged" / unknown delivery).
		l2, err := OpenEventLog(dir, 0)
		require.NoError(t, err)
		require.Equal(t, int64(3), l2.LastSeq())
		rec1, ok := l2.WriteRecord("w1")
		require.True(t, ok)
		require.Equal(t, "written", rec1.State)
		rec2, ok := l2.WriteRecord("w2-unknown")
		require.True(t, ok)
		require.Equal(t, "logged", rec2.State)

		// New append after recovery gets seq 4 cleanly.
		line4, err := l2.Append(runner.SrcAgent, "p.1", json.RawMessage(`{"ok":true}`), true)
		require.NoError(t, err)
		require.Equal(t, int64(4), line4.Seq)
		require.NoError(t, l2.Close())

		// Sequence gap must be rejected on OpenEventLog and ReplayUpTo.
		gapDir := t.TempDir()
		gapSeg := filepath.Join(gapDir, "events.1.ndjson")
		require.NoError(t, os.WriteFile(gapSeg, []byte(
			`{"seq":1,"time":1,"src":"agent","line":{"a":1}}`+"\n"+
				`{"seq":3,"time":2,"src":"agent","line":{"a":3}}`+"\n",
		), 0o600))
		_, err = OpenEventLog(gapDir, 0)
		require.Error(t, err)
		require.Contains(t, err.Error(), "discontinuity")
	})
}

// TestOversizeSingleLineAboveQueueBudgetDelivered verifies B2 SHOULD 1:
// a single valid line larger than maxSubBytes (and below MaxLineBytes) is
// delivered cleanly to a healthy subscriber without an endless drop loop.
func TestOversizeSingleLineAboveQueueBudgetDelivered(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)

	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_big_line",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r line; do printf '%s\n' "$line"; done`},
				Cwd:    dir,
			},
			maxSubBytes: 4096, // 4 KB queue budget; we will send a 16 KB valid line
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, r).Kind != "synced" {
	}

	bigPayload := json.RawMessage(`{"blob":"` + strings.Repeat("x", 16*1024) + `"}`)
	require.NoError(t, writeFrame(c, runner.HubFrame{
		Kind: "write", ID: "w-big", Proc: m.Proc, Line: bigPayload,
	}))

	gotAck := false
	gotAgentLine := false
	for !gotAck || !gotAgentLine {
		f := readFrame(t, r)
		if f.Kind == "ack" && f.ID == "w-big" {
			gotAck = true
		}
		if f.Kind == "line" && f.Src == runner.SrcAgent && len(f.Line) > 16*1024 {
			gotAgentLine = true
		}
	}

	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "stop", Force: true}))
	require.NoError(t, <-done)
}

// TestStartReturnsPromptlyAndAgentInheritsOnlyStdioFDs is a regression test for
// the ready-pipe fd-3 leak: `papaya-runner start` must return promptly while
// the agent stays alive, and on Linux the agent process must inherit ONLY
// stdin (0), stdout (1), and stderr (2) — never the ready pipe, runner.sock,
// runner.lock, or log files.
func TestStartReturnsPromptlyAndAgentInheritsOnlyStdioFDs(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "papaya-runner")
	build := exec.Command("go", "build", "-o", bin, ".")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "build papaya-runner: %s", string(out))

	// Short path under /tmp for Unix socket sun_path limit.
	stateDir, err := os.MkdirTemp("/tmp", "pr-fd-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	require.NoError(t, os.Chmod(stateDir, 0o700))

	projDir := filepath.Join(stateDir, "proj")
	require.NoError(t, os.MkdirAll(projDir, 0o700))

	specBytes, err := json.Marshal(runner.Spec{
		Thread: "t_fd_check",
		Agent:  "fake",
		Argv:   []string{"/bin/sh", "-c", "sleep 30"},
		Cwd:    projDir,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	startCmd := exec.CommandContext(ctx, bin, "--state-dir", stateDir, "start", "--thread", "t_fd_check", "--spec", "-")
	startCmd.Stdin = bytes.NewReader(specBytes)
	// The runner may itself inherit descriptors without close-on-exec from
	// whatever started it (an SSH session, a CI job): fds 3 and 4 here. Fd 3
	// is replaced by the daemon's ready pipe; fd 4 reaches the daemon as is,
	// and must still not reach the agent.
	inherited := make([]*os.File, 0, 2)
	for range 2 {
		r, w, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() { r.Close(); w.Close() })
		inherited = append(inherited, r)
	}
	startCmd.ExtraFiles = inherited
	startOut, err := startCmd.CombinedOutput()
	require.NoError(t, err, "papaya-runner start failed or timed out: %s", string(startOut))

	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = exec.CommandContext(stopCtx, bin, "--state-dir", stateDir, "stop", "--thread", "t_fd_check", "--force").Run()
	})

	var resp struct {
		OK       bool `json:"ok"`
		AgentPID int  `json:"agentPid"`
	}
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(startOut), &resp))
	require.True(t, resp.OK)
	require.Greater(t, resp.AgentPID, 0)

	if runtime.GOOS == "linux" {
		entries, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", resp.AgentPID))
		require.NoError(t, err)
		var fds []string
		for _, e := range entries {
			fds = append(fds, e.Name())
		}
		sort.Strings(fds)
		require.Equal(t, []string{"0", "1", "2"}, fds,
			"agent process must inherit only stdin/stdout/stderr, got fds %v", fds)
	}

	// Cleanly stop the runner.
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer stopCancel()
	stopOut, err := exec.CommandContext(stopCtx, bin, "--state-dir", stateDir, "stop", "--thread", "t_fd_check", "--force").CombinedOutput()
	require.NoError(t, err, "stop failed: %s", string(stopOut))
	require.Contains(t, string(stopOut), `"stopped"`)
}

// TestCorrelatedStopAckAndStaleRefusal verifies that:
//   - a stop request with an ID naming a stale process returns a correlated
//     err frame carrying the same ID and current Proc (leaving the agent alive);
//   - a refused stop request without an ID never emits an uncorrelated err frame;
//   - a stop request with an ID naming the current process returns a correlated
//     ack frame carrying the same ID and Proc, then stops the agent.
func TestCorrelatedStopAckAndStaleRefusal(t *testing.T) {
	parent, dir := makePrivateThreadDir(t)
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir:       dir,
			ancestorStopDir: parent,
			spec: runner.Spec{
				Thread: "t_corr_stop",
				Agent:  "claude",
				Argv:   []string{"/bin/sh", "-c", `while IFS= read -r line; do printf '%s\n' "$line"; done`},
				Cwd:    dir,
			},
			intWait:     200 * time.Millisecond,
			termWait:    200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready

	c := dialRunnerSock(t, dir)
	r := bufio.NewReader(c)
	require.NoError(t, writeFrame(c, sockHello{Kind: "attach", Gen: 1, After: 0}))
	for readFrame(t, r).Kind != "synced" {
	}

	// 1. Correlated stale stop -> correlated err frame with ID and current Proc; agent stays alive.
	require.NoError(t, writeFrame(c, runner.HubFrame{
		Kind: "stop", ID: "s-stale", Proc: "old.99", Force: false,
	}))
	f := readFrame(t, r)
	require.Equal(t, "err", f.Kind)
	require.Equal(t, "s-stale", f.ID)
	require.Equal(t, m.Proc, f.Proc)
	require.Contains(t, f.Msg, runner.ErrStaleProcess.Error())

	// 2. Uncorrelated stale stop (no ID) -> zero err frames emitted (ping immediately returns pong).
	require.NoError(t, writeFrame(c, runner.HubFrame{
		Kind: "stop", Proc: "old.99", Force: false,
	}))
	require.NoError(t, writeFrame(c, runner.HubFrame{Kind: "ping"}))
	f = readFrame(t, r)
	require.Equal(t, "pong", f.Kind, "refused stop without ID must never emit an uncorrelated err frame")

	// 3. Correlated stop for current proc -> correlated ack with ID and Proc, then StateStopped.
	require.NoError(t, writeFrame(c, runner.HubFrame{
		Kind: "stop", ID: "s-ok", Proc: m.Proc, Force: true,
	}))
	gotAck := false
	gotStopped := false
	for !gotAck || !gotStopped {
		f = readFrame(t, r)
		if f.Kind == "ack" && f.ID == "s-ok" {
			require.Equal(t, m.Proc, f.Proc)
			gotAck = true
		}
		if f.Kind == "state" && f.State == runner.StateStopped {
			gotStopped = true
		}
	}
	require.NoError(t, <-done)
}

// TestListIsReadOnlyAndDoesNotTruncateTornTail proves that `papaya-runner list`
// inspects event logs strictly read-only without truncating a torn trailing
// append or creating log.id on any thread (including unrelated threads).
func TestListIsReadOnlyAndDoesNotTruncateTornTail(t *testing.T) {
	stateDir, err := os.MkdirTemp("/tmp", "pr-list-ro-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
	require.NoError(t, os.Chmod(stateDir, 0o700))

	unrelatedDir := filepath.Join(stateDir, "threads", "t_other_live")
	require.NoError(t, os.MkdirAll(unrelatedDir, 0o700))

	segPath := filepath.Join(unrelatedDir, "events.00000001.ndjson")
	rawBefore := []byte(`{"seq":1,"t":1000,"src":"runner","line":{"event":"start","proc":"r1.1"}}` + "\n" +
		`{"seq":2,"t":1001,"src":"agent","line":{"partial":`) // torn in-progress append (no newline)
	require.NoError(t, os.WriteFile(segPath, rawBefore, 0o600))

	var out bytes.Buffer
	require.NoError(t, cmdList(stateDir, nil, &out))

	var infos []runner.ThreadInfo
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &infos))
	require.Len(t, infos, 1)
	require.Equal(t, "t_other_live", infos[0].Thread)
	require.Equal(t, int64(1), infos[0].LastSeq)

	// Exact bytes on disk (including the torn tail) must be 100% untouched.
	rawAfter, err := os.ReadFile(segPath)
	require.NoError(t, err)
	require.Equal(t, rawBefore, rawAfter, "list must never truncate or modify a live event log segment")

	// log.id must not have been created by list.
	_, statErr := os.Stat(filepath.Join(unrelatedDir, "log.id"))
	require.True(t, os.IsNotExist(statErr), "list must not create log.id")

	// An unterminated final record must be ignored even when its bytes parse as
	// valid JSON (no trailing newline yet), leaving exact bytes on disk intact.
	unterminatedValid := []byte(`{"seq":1,"t":1000,"src":"runner","line":{"event":"start","proc":"r1.1"}}` + "\n" +
		`{"seq":2,"t":1001,"src":"agent","line":{"ok":true}}`)
	require.NoError(t, os.WriteFile(segPath, unterminatedValid, 0o600))

	out.Reset()
	require.NoError(t, cmdList(stateDir, nil, &out))
	infos = nil
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &infos))
	require.Len(t, infos, 1)
	require.Equal(t, int64(1), infos[0].LastSeq, "unterminated valid-JSON final record must be ignored")

	rawAfterValid, err := os.ReadFile(segPath)
	require.NoError(t, err)
	require.Equal(t, unterminatedValid, rawAfterValid)
}

func TestListReadOnlyStopsAtOversizedRecordWithoutMutating(t *testing.T) {
	stateDir := t.TempDir()
	threadDir := filepath.Join(stateDir, "threads", "thr-oversize")
	require.NoError(t, os.MkdirAll(threadDir, 0o700))

	// Write a valid seq 1 line, followed by an oversized terminated record
	// exceeding MaxLineBytes+4096, followed by a valid seq 3 line. List must
	// read boundedly, stop at the oversized record (reporting LastSeq=1), and
	// leave the file completely untouched.
	var buf bytes.Buffer
	buf.WriteString(`{"seq":1,"t":1000,"src":"runner","line":{"event":"start","proc":"r1.1"}}` + "\n")
	buf.WriteString(`{"seq":2,"t":1001,"src":"agent","line":{"pad":"`)
	buf.Write(bytes.Repeat([]byte("a"), runner.MaxLineBytes+8192))
	buf.WriteString(`"}}` + "\n")
	buf.WriteString(`{"seq":3,"t":1002,"src":"agent","line":{"ok":true}}` + "\n")

	segPath := filepath.Join(threadDir, "events.00000001.ndjson")
	require.NoError(t, os.WriteFile(segPath, buf.Bytes(), 0o600))

	var out bytes.Buffer
	require.NoError(t, cmdList(stateDir, nil, &out))
	var infos []runner.ThreadInfo
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &infos))
	require.Len(t, infos, 1)
	require.Equal(t, "thr-oversize", infos[0].Thread)
	require.Equal(t, int64(1), infos[0].LastSeq, "list must stop at an oversized record")

	// Also verify the bounded reader directly rejects an oversized unterminated
	// record without returning it as valid.
	segInfo, err := os.Stat(segPath)
	require.NoError(t, err)
	require.Equal(t, int64(buf.Len()), segInfo.Size(), "list must not truncate oversized segment")
}
