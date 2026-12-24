package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"syscall"

	"github.com/martoast/papaya/internal/runner"
)

// A machine that loses power, or a runner that is killed outright, leaves a
// log whose last process never ended: no exit was written. The hub reads
// process lifecycle from the log alone, so it held such an agent for running
// and reconnected to it for ever (2026-12-21: a Mac restarted and its chats
// went offline and back twice a second, their messages stuck).
//
// settleLost writes the exit that is missing, once it is proven that nothing
// of the process is left: the thread's lock is free, so no runner of it
// lives (held here meanwhile, so none starts), and its agent's process group
// is gone or was of an earlier boot. Anything less leaves the log alone.
// Best effort: an attach goes on whatever comes of it.

const (
	reasonRestarted = "the machine restarted"
	reasonLost      = "its runner was lost"
	// lostTail is how many of the log's last lines are searched for the exit:
	// nothing is written for a process after it. An exit written twice is
	// harmless (the hub takes the first).
	lostTail = 64
	// maxLostLines bounds how many lost lines are filled in.
	maxLostLines = 20_000
	// eventLost stands for a line the hub read and the disk lost. The hub
	// passes over it, as over any event it does not know.
	eventLost = "lost"
)

// bootTime is when this machine started; zero when not known. Tests replace it.
var bootTime = hostBootTime

// settleLost returns whether the thread's process is proven over (its exit is
// in the log, or was written now). after is the last line the hub has read (0:
// not known). A power cut also loses the lines not yet on the disk, which the
// hub may have read already: written at the log's own end, the exit, and every
// line of the next process, would come before the hub's place and never be
// read (2026-12-23: six chats stuck so). The numbers it has read are filled
// first, one line each, since a log has no gaps.
func settleLost(dir string, after int64) bool {
	f, err := os.OpenFile(filepath.Join(dir, "runner.lock"), os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false // a runner lives, or one is starting
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()

	m, err := readMeta(dir)
	if err != nil || m.Proc == "" {
		return false
	}
	l, err := OpenEventLog(dir, 0)
	if err != nil {
		return false
	}
	defer l.Close()
	started, ended := false, false
	var lastAt int64
	if err := l.Replay(max(0, l.LastSeq()-lostTail), func(line runner.Line) error {
		if line.Src != runner.SrcRunner {
			lastAt = max(lastAt, line.Time) // not what was written here since
		}
		if line.Proc == m.Proc {
			started = true
		}
		if ev, ok := runnerEvent(line); ok && ev.Proc == m.Proc {
			started = true
			ended = ended || ev.Event == runner.EventExit
		}
		return nil
	}); err != nil {
		return false
	}
	missing := after - l.LastSeq()
	if ended && missing <= 0 {
		return true
	}
	if !started && !ended && missing <= 0 {
		return false
	}

	reason := reasonLost
	verdict, _ := verifyAgentGroup(procFS, m)
	boot := bootTime()
	switch {
	case verdict == verdictEarlierBoot, !boot.IsZero() && lastAt > 0 && boot.UnixMilli() > lastAt:
		// Nothing survives a restart; its pids may be other programs' now.
		reason = reasonRestarted
	case ended, verdict == verdictGone && !leaderAlive(m):
	default:
		return false
	}
	if missing > maxLostLines {
		return false // not a tail that was lost: another log's place
	}
	for ; missing > 0; missing-- {
		if _, err := l.AppendEvent(runner.Event{Event: eventLost}, false); err != nil {
			return false
		}
	}
	_, err = l.AppendEvent(runner.Event{Event: runner.EventExit, Proc: m.Proc, Reason: reason, Code: -1}, true)
	return err == nil
}

// leaderAlive reports whether the recorded agent pid may still be ours.
func leaderAlive(m Meta) bool {
	err := syscall.Kill(m.AgentPID, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false
	}
	return m.AgentStart == "" || processMatches(m.AgentPID, m.AgentStart, m.BootID)
}

// runnerEvent decodes a line the runner wrote about a process.
func runnerEvent(l runner.Line) (runner.Event, bool) {
	var ev runner.Event
	if l.Src != runner.SrcRunner || json.Unmarshal(l.Line, &ev) != nil {
		return runner.Event{}, false
	}
	return ev, true
}
