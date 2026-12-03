package runner_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/test/harness"
)

// homeDir makes a private HOME for the machine's commands (the real-exec SSH
// server runs them as this process, with its environment).
func homeDir(t *testing.T) string {
	t.Helper()
	h, err := os.MkdirTemp("/tmp", "pr-home-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(h) })
	require.NoError(t, os.Chmod(h, 0o700))
	return h
}

func mode(t *testing.T, p string) os.FileMode {
	t.Helper()
	info, err := os.Stat(p)
	require.NoError(t, err)
	return info.Mode().Perm()
}

// The default install location is a folder of Papaya's own under
// ~/.local/share, made 0700 at each level the install creates, whatever the
// account's ~/.local/bin looks like; existing ancestors are accepted when
// they are the account's and not writable by others, and refused, with the
// exact path, when one is; an existing non-file at the binary's path is
// refused. The readiness probe gives the same verdicts without changing
// anything, and finds the agent through the runner once it is installed, or
// without it before.
func TestInstallLocationAndReadiness(t *testing.T) {
	runnerBytes := buildBinary(t, "../../cmd/papaya-runner")
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	pool := newTestPool(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	t.Setenv("PATH", "/usr/bin:/bin")
	target := runner.Target{Host: "devbox-1", User: "tester"}
	newClient := func() *runner.SSHClient {
		c, err := runner.NewSSHClient(runner.SSHClientConfig{
			Pool: pool, ExpectedVersion: "0.1.0",
			BinaryProvider: func(string, string) ([]byte, error) { return runnerBytes, nil },
		})
		require.NoError(t, err)
		return c
	}
	conn := func() *ssh.Client {
		c, release, err := pool.Acquire(ctx, "devbox-1", "tester")
		require.NoError(t, err)
		t.Cleanup(release)
		return c
	}
	const agentName = "papaya-test-agent"
	installAgent := func(home string) {
		d := filepath.Join(home, ".claude", "local")
		require.NoError(t, os.MkdirAll(d, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(d, agentName), []byte("#!/bin/sh\nexit 0\n"), 0o755))
	}

	t.Run("a fresh home with a shared bin folder", func(t *testing.T) {
		home := homeDir(t)
		t.Setenv("HOME", home)
		shared := filepath.Join(home, ".local", "bin")
		require.NoError(t, os.MkdirAll(shared, 0o755))
		require.NoError(t, os.Chmod(shared, 0o775))
		c := newClient()

		// Not installed yet: the probe finds the agent without the runner.
		require.ErrorContains(t, c.ReadyOn(ctx, conn(), agentName), runner.AgentNotFound(agentName))
		installAgent(home)
		require.NoError(t, c.ReadyOn(ctx, conn(), agentName))
		_, err := os.Stat(filepath.Join(home, ".local", "share"))
		require.True(t, os.IsNotExist(err), "the probe changed the machine")

		_, err = c.EnsureBinary(ctx, target)
		require.NoError(t, err)
		bin := filepath.Join(home, ".local", "share", "papaya", "bin", "papaya-runner")
		require.Equal(t, os.FileMode(0o700), mode(t, bin))
		for _, d := range []string{".local/share", ".local/share/papaya", ".local/share/papaya/bin"} {
			require.Equalf(t, os.FileMode(0o700), mode(t, filepath.Join(home, d)), "%s", d)
		}
		require.Equal(t, os.FileMode(0o775), mode(t, shared), "the account's bin folder is left alone")

		// Installed: the runner answers (the same rule as its start).
		require.NoError(t, c.ReadyOn(ctx, conn(), agentName))
		require.NoError(t, os.Remove(filepath.Join(home, ".claude", "local", agentName)))
		err = c.ReadyOn(ctx, conn(), agentName)
		require.ErrorContains(t, err, runner.AgentNotFound(agentName))
	})

	t.Run("an ancestor writable by others", func(t *testing.T) {
		home := homeDir(t)
		t.Setenv("HOME", home)
		share := filepath.Join(home, ".local", "share")
		require.NoError(t, os.MkdirAll(share, 0o700))
		require.NoError(t, os.Chmod(share, 0o775))
		installAgent(home)
		c := newClient()
		_, err := c.EnsureBinary(ctx, target)
		require.ErrorContains(t, err, "unsafe destination: ancestor "+share+" writable")
		_, err = os.Stat(filepath.Join(share, "papaya"))
		require.True(t, os.IsNotExist(err), "nothing was created")
		err = c.ReadyOn(ctx, conn(), agentName)
		require.ErrorContains(t, err, "papaya-runner cannot be installed there")
		require.ErrorContains(t, err, "ancestor "+share+" writable")
	})

	t.Run("an existing non-file at the binary's path", func(t *testing.T) {
		home := homeDir(t)
		t.Setenv("HOME", home)
		bin := filepath.Join(home, ".local", "share", "papaya", "bin", "papaya-runner")
		require.NoError(t, os.MkdirAll(bin, 0o700))
		installAgent(home)
		c := newClient()
		_, err := c.EnsureBinary(ctx, target)
		require.ErrorContains(t, err, "unsafe destination: "+bin+" is not a regular file")
		require.ErrorContains(t, c.ReadyOn(ctx, conn(), agentName), bin+" is not a regular file")
	})
}
