package runner_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

func newTestPool(t *testing.T, srv *harness.SSHServer) *sshx.Pool {
	t.Helper()
	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.Addr})
	p := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.KnownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(p.CloseAll)
	return p
}

func buildBinary(t *testing.T, pkg string) []byte {
	t.Helper()
	outPath := filepath.Join(t.TempDir(), "bin")
	cmd := exec.Command("go", "build", "-o", outPath, pkg)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "go build %s failed: %s", pkg, string(out))
	b, err := os.ReadFile(outPath)
	require.NoError(t, err)
	return b
}

func TestSSHClientEnsureBinaryAtomicUploadAndVersionCheck(t *testing.T) {
	runnerBytes := buildBinary(t, "../../cmd/papaya-runner")

	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	pool := newTestPool(t, srv)

	workDir, err := os.MkdirTemp("/tmp", "pr-bin-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	require.NoError(t, os.Chmod(workDir, 0o700))

	remoteBin := filepath.Join(workDir, "bin", "papaya-runner")

	var providerCalls atomic.Int32
	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   remoteBin,
		BinaryProvider: func(goos, goarch string) ([]byte, error) {
			providerCalls.Add(1)
			require.Equal(t, runtime.GOOS, goos)
			require.Equal(t, runtime.GOARCH, goarch)
			return runnerBytes, nil
		},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}

	// First call: missing binary -> detects platform, uploads atomically, verifies version.
	ver, err := client.EnsureBinary(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "0.1.0", ver)
	require.Equal(t, int32(1), providerCalls.Load())

	info, err := os.Stat(remoteBin)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	entries, err := os.ReadDir(filepath.Dir(remoteBin))
	require.NoError(t, err)
	require.Len(t, entries, 1, "atomic upload must leave no temp files behind")

	// Second call: already at expected version -> no re-upload.
	ver, err = client.EnsureBinary(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "0.1.0", ver)
	require.Equal(t, int32(1), providerCalls.Load())

	// Outdated binary -> EnsureBinary replaces it atomically.
	require.NoError(t, os.WriteFile(remoteBin, []byte("#!/bin/sh\necho '{\"version\":\"0.0.1\",\"os\":\"linux\",\"arch\":\"amd64\"}'\n"), 0o700))
	ver, err = client.EnsureBinary(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "0.1.0", ver)
	require.Equal(t, int32(2), providerCalls.Load())
}

func TestSSHClientStartAttachWriteListStopRemoveState(t *testing.T) {
	runnerBytes := buildBinary(t, "../../cmd/papaya-runner")

	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	pool := newTestPool(t, srv)

	workDir, err := os.MkdirTemp("/tmp", "pr-e2e-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	require.NoError(t, os.Chmod(workDir, 0o700))

	remoteBin := filepath.Join(workDir, "papaya-runner")
	fakeAgentPath := filepath.Join(workDir, "fakeagent.sh")
	stateDir := filepath.Join(workDir, "state")
	projectDir := filepath.Join(workDir, "proj")
	require.NoError(t, os.MkdirAll(stateDir, 0o700))
	require.NoError(t, os.MkdirAll(projectDir, 0o700))
	// Self-contained stream-json fake agent script so this candidate branch
	// stays isolated on origin/chat with zero unmerged package dependencies.
	fakeAgentScript := `#!/bin/sh
while IFS= read -r line; do
  printf '{"type":"control_response","response":{"subtype":"success","request_id":"req-1","echo":%s}}\n' "$line"
done
`
	require.NoError(t, os.WriteFile(fakeAgentPath, []byte(fakeAgentScript), 0o700))

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   remoteBin,
		StateDir:        stateDir,
		BinaryProvider: func(goos, goarch string) ([]byte, error) {
			return runnerBytes, nil
		},
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}

	_, err = client.EnsureBinary(ctx, target)
	require.NoError(t, err)

	spec := runner.Spec{
		Thread: "t_e2e_1",
		Agent:  "claude",
		Argv:   []string{fakeAgentPath},
		Cwd:    projectDir,
	}

	// Register cleanup BEFORE calling Start so no runner/agent leaks on any failure.
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = client.Stop(stopCtx, target, spec.Thread, true)
	})

	// Start launches runner + fakeagent.
	require.NoError(t, client.Start(ctx, target, spec))

	// Contract 873988b: Start on an already-running thread changes nothing and returns nil.
	require.NoError(t, client.Start(ctx, target, spec))

	// List reports the running thread.
	infos, err := client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, "t_e2e_1", infos[0].Thread)
	require.Equal(t, runner.StateRunning, infos[0].State)
	require.Greater(t, infos[0].AgentPID, 0)

	// Attach and verify hello fields (Proc, LogID, ProcSeq).
	conn, err := client.Attach(ctx, target, "t_e2e_1", 0, 1)
	require.NoError(t, err)
	hello := conn.Hello()
	require.Equal(t, runner.StateRunning, hello.State)
	require.NotEmpty(t, hello.Proc)
	require.NotEmpty(t, hello.LogID)
	require.Greater(t, hello.ProcSeq, int64(0))

	// Drain until synced.
	for {
		f, err := conn.Next(ctx)
		require.NoError(t, err)
		if f.Kind == "synced" {
			break
		}
	}

	// Stale proc write returns ErrStaleProcess.
	_, err = conn.Write(ctx, "wrong.99", "w-stale", json.RawMessage(`{"type":"user"}`), nil)
	require.ErrorIs(t, err, runner.ErrStaleProcess)

	// Valid initialize control_request -> ACK + control_response from fakeagent.
	seq, err := conn.Write(ctx, hello.Proc, "w-init",
		json.RawMessage(`{"type":"control_request","request_id":"req-1","request":{"subtype":"initialize"}}`),
		nil,
	)
	require.NoError(t, err)
	require.Greater(t, seq, int64(0))

	var sawResp bool
	for !sawResp {
		f, err := conn.Next(ctx)
		require.NoError(t, err)
		if f.Kind == "line" && f.Src == runner.SrcAgent && strings.Contains(string(f.Line), `"request_id":"req-1"`) {
			sawResp = true
		}
	}

	// SetIdleOK(false) works without error.
	require.NoError(t, conn.SetIdleOK(ctx, false, hello.Proc, seq))

	// Conn.Stop with a stale proc returns an ErrStaleProcess frame without stopping the agent.
	require.NoError(t, conn.Stop(ctx, "wrong.99", false))
	var sawStaleStop bool
	for !sawStaleStop {
		f, err := conn.Next(ctx)
		require.NoError(t, err)
		if f.Kind == "err" && strings.Contains(f.Msg, runner.ErrStaleProcess.Error()) {
			sawStaleStop = true
		}
	}

	// Close detaches without stopping the agent.
	require.NoError(t, conn.Close())
	infos, err = client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, runner.StateRunning, infos[0].State)

	// Stop confirms StateStopped.
	require.NoError(t, client.Stop(ctx, target, "t_e2e_1", true))
	infos, err = client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, runner.StateStopped, infos[0].State)

	// RemoveState deletes the thread directory -> Attach returns ErrNotFound.
	require.NoError(t, client.RemoveState(ctx, target, "t_e2e_1"))
	_, err = client.Attach(ctx, target, "t_e2e_1", 0, 2)
	require.ErrorIs(t, err, runner.ErrNotFound)
}

func TestSSHClientStartBoundedDeadlineAndEffectiveIdentityCache(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.Addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.KnownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	workDir, err := os.MkdirTemp("/tmp", "pr-misc-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(workDir) })
	require.NoError(t, os.Chmod(workDir, 0o700))

	// A stalled runner binary that never sends its ready record.
	stalledBin := filepath.Join(workDir, "stalled-runner")
	require.NoError(t, os.WriteFile(stalledBin, []byte("#!/bin/sh\nsleep 30\n"), 0o700))

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: stalledBin,
		StartTimeout:  250 * time.Millisecond,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}

	// Start must fail promptly at StartTimeout instead of stalling the hub.
	start := time.Now()
	err = client.Start(ctx, target, runner.Spec{Thread: "t_stall", Agent: "claude", Argv: []string{"true"}, Cwd: workDir})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 3*time.Second)

	// EffectiveIdentity resolves `id -u` once and caches it per (Host, User).
	dialsBefore := d.Dials.Load()
	uid1, err := client.EffectiveIdentity(ctx, target)
	require.NoError(t, err)
	require.Equal(t, strconv.Itoa(os.Geteuid()), uid1)
	dialsAfterFirst := d.Dials.Load()
	require.Greater(t, dialsAfterFirst, dialsBefore)

	uid2, err := client.EffectiveIdentity(ctx, target)
	require.NoError(t, err)
	require.Equal(t, uid1, uid2)
	require.Equal(t, dialsAfterFirst, d.Dials.Load(), "second EffectiveIdentity call must hit cache without SSH")
}
