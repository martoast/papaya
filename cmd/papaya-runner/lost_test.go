package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

// deadPID is the pid of a process that has ended, whose group is gone.
func deadPID(t *testing.T) int {
	t.Helper()
	c := exec.Command("true")
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := c.Run(); err != nil {
		t.Fatal(err)
	}
	return c.Process.Pid
}

// lostThread is a thread's directory as a runner that was cut off leaves it.
func lostThread(t *testing.T, agentPID int, events ...runner.Event) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "runner.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := OpenEventLog(dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range events {
		if _, err := l.AppendEvent(ev, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Append(runner.SrcAgent, "p.1", json.RawMessage(`{"type":"x"}`), true); err != nil {
		t.Fatal(err)
	}
	l.Close()
	if err := writeMeta(dir, Meta{Thread: "t", Proc: "p.1", RunnerPID: agentPID, AgentPID: agentPID}); err != nil {
		t.Fatal(err)
	}
	return dir
}

// attached is what an attach to the stopped runner says of p.1's exits.
func attached(t *testing.T, dir string) (exits []runner.Event, frames string) {
	t.Helper()
	var out bytes.Buffer
	if err := attachStopped(dir, "t", 0, &out); err != nil {
		t.Fatal(err)
	}
	for _, raw := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var f runner.RunnerFrame
		if err := json.Unmarshal([]byte(raw), &f); err != nil {
			t.Fatal(err)
		}
		if ev, ok := runnerEvent(runner.Line{Src: f.Src, Line: f.Line}); ok && ev.Event == runner.EventExit {
			exits = append(exits, ev)
		}
	}
	return exits, out.String()
}

var startEv = runner.Event{Event: runner.EventStart, Proc: "p.1"}

func TestLostProcessGetsItsExitOnce(t *testing.T) {
	dir := lostThread(t, deadPID(t), startEv)
	for i := 0; i < 3; i++ {
		exits, frames := attached(t, dir)
		if len(exits) != 1 || exits[0].Proc != "p.1" || exits[0].Reason != reasonLost {
			t.Fatalf("attach %d: %+v\n%s", i, exits, frames)
		}
		if strings.LastIndex(frames, `"exit"`) < strings.Index(frames, `"k":"synced"`) && !strings.Contains(frames[:strings.Index(frames, `"k":"synced"`)], `"event":"exit"`) {
			t.Fatal("the exit must come before synced")
		}
	}
}

// After a restart the recorded pid may be anyone's: here it is this test's.
func TestLostProcessAfterARestart(t *testing.T) {
	old := bootTime
	t.Cleanup(func() { bootTime = old })
	dir := lostThread(t, os.Getpid(), startEv)
	bootTime = func() time.Time { return time.Now().Add(-time.Hour) }
	if exits, _ := attached(t, dir); len(exits) != 0 {
		t.Fatalf("a process that may live was declared ended: %+v", exits)
	}
	bootTime = func() time.Time { return time.Now().Add(time.Minute) }
	if exits, _ := attached(t, dir); len(exits) != 1 || exits[0].Reason != reasonRestarted {
		t.Fatalf("%+v", exits)
	}
}

func TestLostProcessLeftAlone(t *testing.T) {
	exit := runner.Event{Event: runner.EventExit, Proc: "p.1", Reason: "idle"}
	if exits, _ := attached(t, lostThread(t, deadPID(t), startEv, exit)); len(exits) != 1 || exits[0].Reason != "idle" {
		t.Fatalf("an exit was written twice: %+v", exits)
	}
	// A runner holds the lock: it lives, whatever its socket says.
	dir := lostThread(t, deadPID(t), startEv)
	f, err := os.OpenFile(filepath.Join(dir, "runner.lock"), os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if exits, _ := attached(t, dir); len(exits) != 0 {
		t.Fatalf("a living runner's process was declared ended: %+v", exits)
	}
}
