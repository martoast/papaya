//go:build linux

package chatflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
