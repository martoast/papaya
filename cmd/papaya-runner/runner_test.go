package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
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
	hubLine, outLine, _, deduped, stdinErr, err := l.AppendHubWriteCausal(
		"w1", "run1.1", orig, []string{"/request/headers/Authorization"},
		func(unredacted []byte) error {
			sent = append([]byte(nil), unredacted...)
			return nil
		},
	)
	require.NoError(t, err)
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

	hubLine, _, _, deduped, stdinErr, err := l1.AppendHubWriteCausal(
		"outbox-42", "run1.1", json.RawMessage(`{"msg":"hi"}`), nil,
		func([]byte) error { return nil },
	)
	require.NoError(t, err)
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
	hub2, _, rec2, deduped, stdinErr, err := l2.AppendHubWriteCausal(
		"outbox-42", "run1.1", json.RawMessage(`{"msg":"hi"}`), nil,
		func([]byte) error { called = true; return nil },
	)
	require.NoError(t, err)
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
	require.NoError(t, writeFrame(c1, runner.HubFrame{Kind: "write", Proc: m1.Proc, ID: "w1", Line: secretLine}))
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
	require.NoError(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", &buf))
	require.Equal(t, "hello world", buf.String())

	// Wrong pinned inode must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino)+1, "hello.txt", &buf))

	// Root symlink must fail (O_NOFOLLOW on root).
	buf.Reset()
	require.Error(t, fetchFile(rootLink, uint64(rootSt.Dev), uint64(rootSt.Ino), "hello.txt", &buf))

	// Target symlink must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "escape.txt", &buf))

	// Path traversal must fail (RESOLVE_BENEATH).
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "../secret.txt", &buf))

	// FIFO must fail immediately without blocking.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), "pipe.fifo", &buf))

	// Directory must fail.
	buf.Reset()
	require.Error(t, fetchFile(root, uint64(rootSt.Dev), uint64(rootSt.Ino), ".", &buf))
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
