package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/martoast/papaya/internal/runner"
)

// fakeFDs is a descriptor table for markInheritedCloseOnExec.
type fakeFDs struct {
	flags  map[int]int
	ignore bool // F_SETFD "succeeds" without taking
}

func (f *fakeFDs) ops() fdOps {
	return fdOps{
		list: func() ([]int, error) {
			var fds []int
			for fd := range f.flags {
				fds = append(fds, fd)
			}
			return fds, nil
		},
		limit: func() (int, error) { return 64, nil },
		getfd: func(fd int) (int, error) {
			v, ok := f.flags[fd]
			if !ok {
				return 0, unix.EBADF
			}
			return v, nil
		},
		setfd: func(fd, v int) error {
			if !f.ignore {
				f.flags[fd] = v
			}
			return nil
		},
	}
}

func TestMarkInheritedCloseOnExec(t *testing.T) {
	t.Run("listed descriptors are marked, stdio left alone", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{0: 0, 1: 0, 2: 0, 3: 0, 7: 0, 9: unix.FD_CLOEXEC}}
		require.NoError(t, markInheritedCloseOnExec(f.ops()))
		require.Equal(t, map[int]int{0: 0, 1: 0, 2: 0, 3: unix.FD_CLOEXEC, 7: unix.FD_CLOEXEC, 9: unix.FD_CLOEXEC}, f.flags)
	})
	t.Run("close_range success needs nothing else", func(t *testing.T) {
		o := fdOps{closeRangeCloexec: func(first int) error { require.Equal(t, 3, first); return nil }}
		require.NoError(t, markInheritedCloseOnExec(o))
	})
	t.Run("close_range unavailable falls back to the listing", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{5: 0}}
		o := f.ops()
		o.closeRangeCloexec = func(int) error { return unix.ENOSYS }
		require.NoError(t, markInheritedCloseOnExec(o))
		require.Equal(t, unix.FD_CLOEXEC, f.flags[5])
	})
	t.Run("listing unavailable scans below the limit", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{40: 0}}
		o := f.ops()
		o.list = func() ([]int, error) { return nil, errors.New("no /dev/fd") }
		require.NoError(t, markInheritedCloseOnExec(o))
		require.Equal(t, unix.FD_CLOEXEC, f.flags[40])
	})
	t.Run("listing and limit unavailable refuses", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{40: 0}}
		o := f.ops()
		o.list = func() ([]int, error) { return nil, errors.New("no /dev/fd") }
		o.limit = func() (int, error) { return 0, errors.New("no rlimit") }
		require.Error(t, markInheritedCloseOnExec(o))
	})
	t.Run("a limit too high to scan refuses", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{}}
		o := f.ops()
		o.list = func() ([]int, error) { return nil, errors.New("no /dev/fd") }
		o.limit = func() (int, error) { return maxScanFDs + 1, nil }
		require.Error(t, markInheritedCloseOnExec(o))
	})
	t.Run("a failed F_SETFD refuses", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{4: 0}}
		o := f.ops()
		o.setfd = func(int, int) error { return unix.EPERM }
		require.ErrorIs(t, markInheritedCloseOnExec(o), unix.EPERM)
	})
	t.Run("an F_SETFD that does not take refuses", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{4: 0}, ignore: true}
		require.ErrorContains(t, markInheritedCloseOnExec(f.ops()), "did not take")
	})
	t.Run("a failed F_GETFD refuses", func(t *testing.T) {
		f := &fakeFDs{flags: map[int]int{4: 0}}
		o := f.ops()
		o.getfd = func(int) (int, error) { return 0, unix.EIO }
		require.ErrorIs(t, markInheritedCloseOnExec(o), unix.EIO)
	})
	t.Run("the real primitives succeed here", func(t *testing.T) {
		require.NoError(t, markInheritedCloseOnExec(sysFDOps))
	})
}

// When the daemon cannot establish that inherited descriptors are
// close-on-exec, `start` fails with a clear error and no agent is spawned.
// The test-only build tag papaya_fdfail injects the failure into the real
// binary: the listing (and its fallback) unavailable, or F_SETFD refused.
func TestStartRefusesWhenDescriptorSanitizationFails(t *testing.T) {
	binDir := t.TempDir()
	bin := filepath.Join(binDir, "papaya-runner")
	out, err := exec.Command("go", "build", "-tags", "papaya_fdfail", "-o", bin, ".").CombinedOutput()
	require.NoError(t, err, "build papaya-runner: %s", string(out))

	for _, mode := range []string{"list", "set"} {
		t.Run(mode, func(t *testing.T) {
			stateDir, err := os.MkdirTemp("/tmp", "pr-fdfail-")
			require.NoError(t, err)
			t.Cleanup(func() { _ = os.RemoveAll(stateDir) })
			require.NoError(t, os.Chmod(stateDir, 0o700))
			projDir := filepath.Join(stateDir, "proj")
			require.NoError(t, os.MkdirAll(projDir, 0o700))
			marker := filepath.Join(stateDir, "agent-ran")

			specBytes, err := json.Marshal(runner.Spec{
				Thread: "t_fdfail",
				Agent:  "fake",
				Argv:   []string{"/bin/sh", "-c", "touch " + marker + "; sleep 30"},
				Cwd:    projDir,
			})
			require.NoError(t, err)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, bin, "--state-dir", stateDir, "start", "--thread", "t_fdfail", "--spec", "-")
			cmd.Stdin = bytes.NewReader(specBytes)
			cmd.Env = append(os.Environ(), "PAPAYA_TEST_FDFAIL="+mode)
			// An inherited descriptor without close-on-exec (fd 4; fd 3 is
			// replaced by the ready pipe), so F_SETFD is needed.
			r1, w1, err := os.Pipe()
			require.NoError(t, err)
			r2, w2, err := os.Pipe()
			require.NoError(t, err)
			t.Cleanup(func() { r1.Close(); w1.Close(); r2.Close(); w2.Close() })
			cmd.ExtraFiles = []*os.File{r1, r2}
			t.Cleanup(func() {
				_ = exec.Command(bin, "--state-dir", stateDir, "stop", "--thread", "t_fdfail", "--force").Run()
			})

			startOut, err := cmd.CombinedOutput()
			require.Error(t, err, "start succeeded although descriptors could not be sanitized: %s", startOut)
			require.Contains(t, string(startOut), "close-on-exec", "the refusal does not say why")

			time.Sleep(300 * time.Millisecond) // an agent, had one started, would have run by now
			_, statErr := os.Stat(marker)
			require.True(t, os.IsNotExist(statErr), "the agent was spawned")
		})
	}
}
