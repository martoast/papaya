package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runner"
)

// newStateDir makes a private state root with its threads folder, as start
// makes them.
func newStateDir(t *testing.T) string {
	t.Helper()
	stateDir := t.TempDir()
	require.NoError(t, os.Chmod(stateDir, 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(stateDir, "threads"), 0o700))
	return stateDir
}

func runRemove(stateDir, thread string) (string, error) {
	var out bytes.Buffer
	err := runCLI([]string{"--state-dir", stateDir, "remove", "--thread", thread}, bytes.NewReader(nil), &out, &bytes.Buffer{})
	return out.String(), err
}

// snapshot reads every file under dir, for byte-for-byte comparisons.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	require.NoError(t, filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			files[p] = string(b)
		} else if info.Mode()&os.ModeSocket != 0 {
			files[p] = "<socket>"
		}
		return nil
	}))
	return files
}

// The three answers stay distinct across attach, stop and remove: a state
// directory positively absent (runner.ErrNotFound), one that cannot be
// inspected (runner.ErrUninspectable: here a path component that is a file),
// and neither is ever reported as the other.
func TestAbsentAndUninspectableStateAreDistinct(t *testing.T) {
	stateDir := newStateDir(t)
	_, err := runRemove(stateDir, "t_absent")
	require.ErrorIs(t, err, runner.ErrNotFound)
	err = runCLI([]string{"--state-dir", stateDir, "stop", "--thread", "t_absent"}, bytes.NewReader(nil), &bytes.Buffer{}, &bytes.Buffer{})
	require.ErrorIs(t, err, runner.ErrNotFound)
	var out bytes.Buffer
	err = runCLI([]string{"--state-dir", stateDir, "attach", "--thread", "t_absent", "--gen", "1"}, bytes.NewReader(nil), &out, &bytes.Buffer{})
	require.ErrorIs(t, err, runner.ErrNotFound)
	var f runner.RunnerFrame
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &f))
	require.Equal(t, "err", f.Kind)
	require.ErrorIs(t, mapErrMsg(f.Msg), runner.ErrNotFound)

	broken := t.TempDir()
	require.NoError(t, os.Chmod(broken, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(broken, "threads"), []byte("not a folder"), 0o600))
	_, err = runRemove(broken, "t_x")
	require.ErrorIs(t, err, runner.ErrUninspectable)
	require.False(t, errors.Is(err, runner.ErrNotFound))
	err = runCLI([]string{"--state-dir", broken, "stop", "--thread", "t_x"}, bytes.NewReader(nil), &bytes.Buffer{}, &bytes.Buffer{})
	require.ErrorIs(t, err, runner.ErrUninspectable)
	require.False(t, errors.Is(err, runner.ErrNotFound))
	out.Reset()
	err = runCLI([]string{"--state-dir", broken, "attach", "--thread", "t_x", "--gen", "1"}, bytes.NewReader(nil), &out, &bytes.Buffer{})
	require.ErrorIs(t, err, runner.ErrUninspectable)
	require.NoError(t, json.Unmarshal(bytes.TrimSpace(out.Bytes()), &f))
	require.ErrorIs(t, mapErrMsg(f.Msg), runner.ErrUninspectable)
	require.False(t, errors.Is(mapErrMsg(f.Msg), runner.ErrNotFound))
}

// mapErrMsg is how the hub reads an attach refusal (runner client).
func mapErrMsg(msg string) error {
	switch {
	case bytes.Contains([]byte(msg), []byte(runner.ErrUninspectable.Error())):
		return runner.ErrUninspectable
	case bytes.Contains([]byte(msg), []byte(runner.ErrNotFound.Error())):
		return runner.ErrNotFound
	}
	return errors.New(msg)
}

// remove refuses while the thread's runner runs (it holds the lock), with
// every file left as it was; once the runner's stop confirmed the drain, it
// removes the directory and says so.
func TestRemoveRefusesALiveRunnerThenRemovesAfterTheDrain(t *testing.T) {
	stateDir := newStateDir(t)
	dir := filepath.Join(stateDir, "threads", "t_live")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	ready := make(chan Meta, 1)
	done := make(chan error, 1)
	go func() {
		done <- runDaemon(daemonConfig{
			threadDir: dir, ancestorStopDir: stateDir,
			spec:    runner.Spec{Thread: "t_live", Agent: "fake", Argv: []string{"/bin/sh", "-c", "sleep 60 & wait"}, Cwd: dir},
			intWait: 200 * time.Millisecond, termWait: 200 * time.Millisecond,
			readyNotify: func(m Meta) { ready <- m },
		})
	}()
	m := <-ready
	before := snapshot(t, dir)

	_, err := runRemove(stateDir, "t_live")
	require.ErrorIs(t, err, errRemoveRefused)
	require.Equal(t, before, snapshot(t, dir), "a refused remove changed the thread's files")
	require.True(t, processMatches(m.AgentPID, m.AgentStart, m.BootID), "the agent was touched")

	require.NoError(t, runCLI([]string{"--state-dir", stateDir, "stop", "--thread", "t_live", "--force"}, bytes.NewReader(nil), &bytes.Buffer{}, &bytes.Buffer{}))
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the runner did not end")
	}
	// This runner ran inside the test process, which lives on: its record
	// would keep "the runner process is still running" true for ever. A
	// real runner's process ends with it.
	m, err = readMeta(dir)
	require.NoError(t, err)
	m.RunnerPID, m.RunnerStart = 0, ""
	require.NoError(t, writeMeta(dir, m))
	out, err := runRemove(stateDir, "t_live")
	require.NoError(t, err)
	var f runner.RunnerFrame
	require.NoError(t, json.Unmarshal(bytes.TrimSpace([]byte(out)), &f))
	require.Equal(t, runner.RunnerFrame{Kind: removedKind, Thread: "t_live"}, f)
	_, err = os.Lstat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = runRemove(stateDir, "t_live")
	require.ErrorIs(t, err, runner.ErrNotFound)
}

// With the lock free (the runner gone) but a descendant of the agent still
// alive in its group, remove refuses; once the group drained it removes.
func TestRemoveRefusesALiveGroupWithoutARunner(t *testing.T) {
	stateDir := newStateDir(t)
	dir := filepath.Join(stateDir, "threads", "t_group")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	cmd := exec.Command("/bin/sh", "-c", "sleep 60")
	cmd.Env = append(os.Environ(), runTokenEnv+"=tok-group")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	require.NoError(t, cmd.Start())
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); _ = cmd.Wait() })
	pid := cmd.Process.Pid
	require.Eventually(t, func() bool { return procStartTime(pid) != "" }, 5*time.Second, 10*time.Millisecond)
	require.NoError(t, writeMeta(dir, Meta{Thread: "t_group", Proc: "p.1", AgentPID: pid, AgentStart: procStartTime(pid),
		BootID: currentBootID(), RunToken: "tok-group"}))
	before := snapshot(t, dir)

	_, err := runRemove(stateDir, "t_group")
	require.ErrorIs(t, err, errRemoveRefused)
	require.Equal(t, before, snapshot(t, dir))

	require.NoError(t, syscall.Kill(-pid, syscall.SIGKILL))
	_ = cmd.Wait()
	require.Eventually(t, func() bool { _, err := runRemove(stateDir, "t_group"); return err == nil }, 5*time.Second, 25*time.Millisecond)
	_, err = os.Lstat(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
}

// remove never follows a symlink out of the state root: a thread directory
// or a threads folder that is a symlink is refused and its target untouched.
func TestRemoveRefusesSymlinks(t *testing.T) {
	outside := t.TempDir()
	require.NoError(t, os.Chmod(outside, 0o700))
	precious := filepath.Join(outside, "precious.txt")
	require.NoError(t, os.WriteFile(precious, []byte("keep"), 0o600))

	stateDir := newStateDir(t)
	require.NoError(t, os.Symlink(outside, filepath.Join(stateDir, "threads", "t_link")))
	_, err := runRemove(stateDir, "t_link")
	require.ErrorIs(t, err, errRemoveRefused)
	_, err = os.Stat(precious)
	require.NoError(t, err)

	linked := t.TempDir()
	require.NoError(t, os.Chmod(linked, 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "t_y"), 0o700))
	require.NoError(t, os.Symlink(outside, filepath.Join(linked, "threads")))
	_, err = runRemove(linked, "t_y")
	require.ErrorIs(t, err, errRemoveRefused)
	_, err = os.Stat(filepath.Join(outside, "t_y"))
	require.NoError(t, err, "a directory outside the root was removed")
	_, err = os.Stat(precious)
	require.NoError(t, err)
}
