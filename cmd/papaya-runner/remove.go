package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

// errRemoveRefused: `papaya-runner remove` found a reason not to remove the
// thread's state (its runner runs, its agent's group has not drained, or a
// directory on the way is not one it would have made).
var errRemoveRefused = errors.New("remove refused")

// removeSettle is how long remove waits for a runner that confirmed its stop
// to finish exiting, and for an exiting process to leave the process table,
// before it refuses.
const removeSettle = 3 * time.Second

// removedKind is the frame kind `papaya-runner remove` answers with once
// the thread's state directory is gone.
const removedKind = "removed"

// cmdRemove removes one thread's state directory (its socket, metadata, lock
// and log), and only when its own check finds nothing of the thread running:
//
//   - the state root, its threads folder and the thread's directory must be
//     real directories (no symlink) owned by this account with mode 0700, as
//     `start` makes them, so the removal cannot be steered out of the root;
//   - the per-thread lock (runner.lock, which a live runner holds for its
//     whole life) is taken, so no runner runs for the thread and none can
//     start in it while the removal runs;
//   - the agent's process group recorded in meta.json must have drained
//     (the same verification as `stop`), and neither the recorded agent nor
//     the recorded runner may still run.
//
// Answers: exit 0 with {"k":"removed","thread":ID} once the directory is
// confirmed gone; otherwise an error: runner.ErrNotFound (positively absent),
// runner.ErrUninspectable (could not look), or errRemoveRefused with why.
func cmdRemove(stateDir string, args []string, stdout io.Writer) error {
	flags := flag.NewFlagSet("remove", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := flags.String("thread", "", "thread id")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if err := removeThreadState(stateDir, *threadID); err != nil {
		return err
	}
	return writeFrame(stdout, runner.RunnerFrame{Kind: removedKind, Thread: *threadID})
}

func removeThreadState(stateDir, threadID string) error {
	dir, err := threadPath(stateDir, threadID)
	if err != nil {
		return err
	}
	if err := inspectThreadDir(dir); err != nil {
		return err
	}
	home, _ := os.UserHomeDir()
	for _, d := range []string{stateDir, filepath.Join(stateDir, "threads"), dir} {
		if err := checkPrivateDir(d, home); err != nil {
			return fmt.Errorf("%w: %v", errRemoveRefused, err)
		}
	}

	lockPath := filepath.Join(dir, "runner.lock")
	lock, err := os.OpenFile(lockPath, os.O_RDWR|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		// No runner ever took the lock here. Nothing is created unless
		// the removal is going ahead: a refusal leaves every file as it was.
		if err := drained(dir); err != nil {
			return err
		}
		lock, err = os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	}
	if err != nil {
		return fmt.Errorf("%w: open runner.lock: %v", errRemoveRefused, err)
	}
	defer lock.Close()
	// A runner that has just confirmed its stop may still be finishing its
	// exit (it releases the lock last): wait a little for it, never for a
	// runner that keeps running.
	deadline := time.Now().Add(removeSettle)
	for syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: the thread's runner is running", errRemoveRefused)
		}
		time.Sleep(25 * time.Millisecond)
	}
	defer func() { _ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN) }()

	for {
		err := drained(dir)
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	// A credential-socket directory a dead runner left outside the thread's
	// own directory goes too (cred.go).
	removeCredLeftovers(dir)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("%w: remove %s: %v", errRemoveRefused, dir, err)
	}
	if err := inspectThreadDir(dir); !errors.Is(err, runner.ErrNotFound) {
		return fmt.Errorf("%w: the thread's state is still there after its removal (%v)", errRemoveRefused, err)
	}
	return nil
}

// drained returns nil when nothing of the agent recorded in dir's meta.json
// can still run: its process group verified gone (or from an earlier boot),
// and neither the recorded agent nor runner alive. The caller holds the
// thread's runner.lock. No meta.json with the lock free means no agent was
// ever recorded as started there.
func drained(dir string) error {
	m, err := readMeta(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("%w: read meta: %v", errRemoveRefused, err)
	}
	verdict, why := verifyAgentGroup(procFS, m)
	switch verdict {
	case verdictGone, verdictEarlierBoot:
	case verdictOwned:
		return fmt.Errorf("%w: the agent's process group is still running", errRemoveRefused)
	default:
		return fmt.Errorf("%w: the agent's process group could not be verified drained: %s", errRemoveRefused, why)
	}
	if processMatches(m.AgentPID, m.AgentStart, m.BootID) {
		return fmt.Errorf("%w: the agent process is still running", errRemoveRefused)
	}
	if m.RunnerPID > 0 && processMatches(m.RunnerPID, m.RunnerStart, m.BootID) {
		return fmt.Errorf("%w: the runner process is still running", errRemoveRefused)
	}
	return nil
}
