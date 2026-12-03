//go:build linux

package chatflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
)

// Deleting a thread with its agent running, with the real runner: the agent
// process is stopped, the runner's state directory for the thread is gone
// from the machine, no process of it is left, nothing of it is left in the
// store, and the project folder is untouched.
func TestDeleteEndToEnd(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--synthetic")
	th := e.createThread()
	rec := e.subscribe(th.ID)
	run, _ := e.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run).Status)
	m, err := e.meta(th.ID)
	require.NoError(t, err)
	require.True(t, processAlive(m.AgentPID), "the agent runs before the deletion")
	marker := filepath.Join(e.project, "kept.txt")
	require.NoError(t, os.WriteFile(marker, []byte("the agent's work"), 0o600))

	out, err := e.mgr.DeleteThread(e.ctx, robin, th.ID)
	require.NoError(t, err)
	require.True(t, out.Done, "the deletion did not complete: %+v", out)

	dir := filepath.Join(e.stateDir, "threads", th.ID)
	_, err = os.Stat(dir)
	require.Truef(t, errors.Is(err, os.ErrNotExist), "the runner's state for the thread is still there: %v", err)
	e.eventually("no process of the thread left", func() (bool, string) {
		for _, pid := range []int{m.AgentPID, m.RunnerPID} {
			if pid > 0 && processAlive(pid) {
				return false, fmt.Sprintf("pid %d alive", pid)
			}
		}
		return true, ""
	})
	_, err = e.st.GetThread(e.ctx, th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	_, err = os.Stat(marker)
	require.NoError(t, err, "a file in the project folder was touched")
	_, err = e.mgr.DeleteThread(e.ctx, robin, th.ID)
	require.ErrorIs(t, err, threads.ErrNotFound)
}

// stateFiles reads every file of a thread's runner state directory, byte for
// byte (the socket by its presence).
func stateFiles(t *testing.T, dir string) map[string]string {
	t.Helper()
	files := map[string]string{}
	ents, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, d := range ents {
		p := filepath.Join(dir, d.Name())
		info, err := os.Lstat(p)
		require.NoError(t, err)
		switch {
		case info.Mode()&os.ModeSocket != 0:
			files[d.Name()] = "<socket>"
		case info.Mode().IsRegular():
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			files[d.Name()] = string(b)
		}
	}
	return files
}

// The reviewer's scenario (reviews/release-0.4b-5a7aa16.md, blocking), end
// to end with the real runner: a thread whose agent runs, with a live
// descendant in its process group; the papaya-runner executable is made
// unavailable on the machine and the hub cannot install it again. The
// deletion is accepted and stays pending with its claim, the runner's
// socket, metadata and log stay byte for byte, and the agent, its
// descendant and the runner keep running, across a hub restart too. Once the
// executable is back, the deletion stops the agent, gets the drain confirmed,
// has the runner remove its state, releases the claim, removes the records
// and reports the removal.
func TestDeleteWaitsWhileTheRunnerExecutableIsMissing(t *testing.T) {
	e := newEnv(t)
	e.adapter.setExtra("--synthetic", "--descendant")
	th := e.createThread()
	rec := e.subscribe(th.ID)
	run, _ := e.sendOK(th.ID, "Say hello.")
	require.Equal(t, agent.RunCompleted, e.waitRunEnded(rec, run).Status)
	m, err := e.meta(th.ID)
	require.NoError(t, err)
	var descendants []int
	e.eventually("the agent's descendant runs", func() (bool, string) {
		descendants = descendants[:0]
		for _, pid := range groupMembers(m.AgentPID) {
			if pid != m.AgentPID {
				descendants = append(descendants, pid)
			}
		}
		return len(descendants) > 0, fmt.Sprintf("group %d: %v", m.AgentPID, groupMembers(m.AgentPID))
	})
	alive := func(when string) {
		t.Helper()
		for _, pid := range append([]int{m.AgentPID, m.RunnerPID}, descendants...) {
			require.Truef(t, processAlive(pid), "%s: pid %d is gone", when, pid)
		}
	}
	dir := filepath.Join(e.stateDir, "threads", th.ID)
	before := stateFiles(t, dir)
	for _, f := range []string{"runner.sock", "meta.json"} {
		require.Contains(t, before, f)
	}
	logs := 0
	for name := range before {
		if strings.HasPrefix(name, "events.") {
			logs++
		}
	}
	require.NotZero(t, logs, "no runner log in %v", before)

	// The executable is gone from the machine, and this hub cannot install it.
	bin := filepath.Join(e.dir, "bin", "papaya-runner")
	away := bin + ".away"
	require.NoError(t, os.Rename(bin, away))
	e.noBinaries.Store(true)
	const waiting = "Deleting: waiting for " + machine + ": Papaya's runner is not installed there any more"

	pending := func(when string) {
		t.Helper()
		// The machine first: the runner's files and the processes.
		_, err := os.Lstat(dir)
		require.NoErrorf(t, err, "%s: the runner's state directory was erased", when)
		require.Equalf(t, before, stateFiles(t, dir), "%s: the runner's state changed", when)
		alive(when)
		got, err := e.st.GetThread(e.ctx, th.ID)
		require.NoErrorf(t, err, "%s: the thread's records are gone", when)
		require.NotZerof(t, got.DeletingAt, "%s: not being deleted", when)
		require.Equalf(t, agent.Attention{Kind: agent.AttentionDeleting, Text: waiting}, got.Attention, "%s", when)
		e.mu.Lock()
		defer e.mu.Unlock()
		require.Emptyf(t, e.releases, "%s: the claim was released", when)
		require.Emptyf(t, e.deleted, "%s: the removal was reported", when)
	}

	out, err := e.mgr.DeleteThread(e.ctx, robin, th.ID)
	require.NoError(t, err)
	pending("accepted")
	require.False(t, out.Done, "the deletion completed without the runner")
	require.Equal(t, machine, out.Machine)
	require.Equal(t, waiting, out.Status)

	// A hub restart resumes the deletion, which still waits.
	installs := e.installs.Load()
	e.restartHub(th.ID)
	e.eventually("the resumed deletion tried the machine", func() (bool, string) {
		return e.installs.Load() > installs, "no install tried since the restart"
	})
	pending("after a restart")
	out, err = e.mgr.DeleteThread(e.ctx, robin, th.ID)
	require.NoError(t, err)
	require.False(t, out.Done)
	require.Equal(t, waiting, out.Status)
	pending("asked again")

	// The executable is back: the deletion completes, after a confirmed
	// drain.
	require.NoError(t, os.Rename(away, bin))
	out, err = e.mgr.DeleteThread(e.ctx, robin, th.ID)
	require.NoError(t, err)
	require.True(t, out.Done, "the deletion did not complete: %+v", out)
	_, err = os.Lstat(dir)
	require.Truef(t, errors.Is(err, os.ErrNotExist), "the runner's state is still there: %v", err)
	for _, pid := range append([]int{m.AgentPID, m.RunnerPID}, descendants...) {
		require.Falsef(t, processAlive(pid), "pid %d outlived a confirmed drain", pid)
	}
	_, err = e.st.GetThread(e.ctx, th.ID)
	require.ErrorIs(t, err, store.ErrNotFound)
	e.mu.Lock()
	require.Equal(t, []string{th.ID}, e.releases, "the claim release")
	require.Equal(t, []string{th.ID}, e.deleted, "the removal reported to the sidebars")
	e.mu.Unlock()
	audit, err := e.st.ListAudit(e.ctx, store.AuditFilter{ThreadID: th.ID})
	require.NoError(t, err)
	var steps []string
	for _, a := range audit {
		if strings.HasPrefix(a.Action, "thread.delete") {
			steps = append(steps, a.Action+"/"+a.Outcome)
		}
	}
	// The wait is audited once per hub: before and after the restart.
	require.Equal(t, []string{"thread.delete/started", "thread.delete.runner/unresolved", "thread.delete.runner/unresolved", "thread.delete.step/stop_requested",
		"thread.delete.step/exit_confirmed", "thread.delete.step/state_removed", "thread.delete.step/claim_released", "thread.delete/ok"}, steps)
}
