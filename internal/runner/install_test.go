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

// trustedTemp makes a private folder under this account's home folder.
// papaya-runner starts only an executable whose every folder is the
// account's or root's and not writable by others (cmd/papaya-runner
// resolve.go), and the system temp folder (/tmp: sticky, world-writable) is
// not one, so an agent a test means to be found cannot live under it.
func trustedTemp(t *testing.T) string {
	t.Helper()
	base, err := os.UserHomeDir()
	require.NoError(t, err)
	d, err := os.MkdirTemp(base, ".papaya-runner-test-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	require.NoError(t, os.Chmod(d, 0o700))
	return d
}

// homeDir makes a private HOME for the machine's commands (the real-exec SSH
// server runs them as this process, with its environment).
func homeDir(t *testing.T) string {
	t.Helper()
	return trustedTemp(t)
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

		// Not installed yet: the probe installs the runner (as the first
		// launch would) and asks it, so its verdict is the launch's own.
		bin := filepath.Join(home, ".local", "share", "papaya", "bin", "papaya-runner")
		require.ErrorContains(t, c.ReadyOn(ctx, conn(), agentName), runner.AgentNotFound(agentName))
		require.Equal(t, os.FileMode(0o700), mode(t, bin), "the probe installed the runner")
		installAgent(home)
		require.NoError(t, c.ReadyOn(ctx, conn(), agentName))

		_, err := c.EnsureBinary(ctx, target)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o700), mode(t, bin))
		for _, d := range []string{".local/share", ".local/share/papaya", ".local/share/papaya/bin"} {
			require.Equalf(t, os.FileMode(0o700), mode(t, filepath.Join(home, d)), "%s", d)
		}
		require.Equal(t, os.FileMode(0o775), mode(t, shared), "the account's bin folder is left alone")

		// Installed: the runner answers in one fast-path SSH exec (the same rule as its start).
		beforeExecs := len(srv.Execs())
		require.NoError(t, c.ReadyOn(ctx, conn(), agentName))
		require.Equal(t, 1, len(srv.Execs())-beforeExecs, "warm ReadyOn must run installChecks + version + resolve in 1 SSH exec")
		require.NoError(t, os.Remove(filepath.Join(home, ".claude", "local", agentName)))
		beforeExecs = len(srv.Execs())
		err = c.ReadyOn(ctx, conn(), agentName)
		require.ErrorContains(t, err, runner.AgentNotFound(agentName))
		require.Equal(t, 1, len(srv.Execs())-beforeExecs, "warm ReadyOn missing-agent refusal must stay 1 SSH exec")
	})

	// First use, the runner absent: readiness and launch agree, both
	// refusing an agent the runner would not start (its folder writable by
	// the group) with the same reason, and both accepting it once the folder
	// is fixed.
	t.Run("first use: readiness and launch agree", func(t *testing.T) {
		home := homeDir(t)
		t.Setenv("HOME", home)
		installAgent(home)
		shared := filepath.Join(home, ".claude", "local")
		require.NoError(t, os.Chmod(shared, 0o775))
		bin := filepath.Join(home, ".local", "share", "papaya", "bin", "papaya-runner")
		_, err := os.Stat(bin)
		require.True(t, os.IsNotExist(err), "the runner is already installed")
		c := newClient()
		why := "the folder " + shared + " is writable by group or others"

		err = c.ReadyOn(ctx, conn(), agentName)
		require.ErrorContains(t, err, agentName+" was found on this machine but cannot be started safely")
		require.ErrorContains(t, err, why)

		spec := runner.Spec{Thread: "t_agree", Agent: "claude", Argv: []string{agentName}, Cwd: home}
		err = c.Start(ctx, target, spec)
		require.ErrorContains(t, err, why, "the launch refuses for the same reason")
		t.Cleanup(func() {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = c.Stop(sctx, target, spec.Thread, true)
		})

		require.NoError(t, os.Chmod(shared, 0o755))
		require.NoError(t, c.ReadyOn(ctx, conn(), agentName))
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

	t.Run("outdated or conflicting runner version does not invoke resolve during ProbeReadyOn", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			out  string
		}{
			{name: "outdated", out: `{"arch":"amd64","os":"linux","version":"0.0.1"}`},
			{name: "conflicting duplicate key", out: `{"arch":"amd64","os":"linux","version":"0.1.0","version":"0.0.1"}`},
			{name: "malformed prefix", out: `noise {"version":"0.1.0"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				home := homeDir(t)
				t.Setenv("HOME", home)
				binDir := filepath.Join(home, ".local", "share", "papaya", "bin")
				require.NoError(t, os.MkdirAll(binDir, 0o700))
				marker := filepath.Join(home, "resolve-called")
				fakeRunner := "#!/bin/sh\nif [ \"$1\" = \"version\" ]; then printf '%s\\n' '" + tc.out + "'; exit 0; fi\ntouch " + marker + "\nexit 1\n"
				require.NoError(t, os.WriteFile(filepath.Join(binDir, "papaya-runner"), []byte(fakeRunner), 0o700))
				installAgent(home)
				c := newClient()
				ready, err := c.ProbeReadyOn(ctx, conn(), agentName)
				require.NoError(t, err)
				require.False(t, ready, "non-matching runner must report not ready")
				_, statErr := os.Stat(marker)
				require.True(t, os.IsNotExist(statErr), "ProbeReadyOn must not invoke resolve for %s version output", tc.name)
				// ReadyOn upgrades the binary and resolves fresh.
				require.NoError(t, c.ReadyOn(ctx, conn(), agentName))
			})
		}
	})
}
