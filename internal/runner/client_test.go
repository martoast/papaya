package runner_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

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

// faultSSHServer is a minimal real x/crypto/ssh server for protocol-level fault
// injection (withheld exec replies, stalled channel windows, custom runner
// frames, and per-exec command counting).
type faultSSHServer struct {
	addr     string
	signer   ssh.Signer
	ln       net.Listener
	handler  func(user, cmd string, ch ssh.Channel, req *ssh.Request)
	mu       sync.Mutex
	conns    []net.Conn
	stopOnce sync.Once
}

func newFaultSSHServer(t *testing.T, handler func(user, cmd string, ch ssh.Channel, req *ssh.Request)) *faultSSHServer {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	signer, err := ssh.NewSignerFromKey(priv)
	require.NoError(t, err)

	cfg := &ssh.ServerConfig{NoClientAuth: true}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	s := &faultSSHServer{
		addr:    ln.Addr().String(),
		signer:  signer,
		ln:      ln,
		handler: handler,
	}
	t.Cleanup(s.Close)

	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			s.mu.Lock()
			s.conns = append(s.conns, nc)
			s.mu.Unlock()
			go s.serveConn(nc, cfg)
		}
	}()
	return s
}

func (s *faultSSHServer) serveConn(nc net.Conn, cfg *ssh.ServerConfig) {
	sc, chans, reqs, err := ssh.NewServerConn(nc, cfg)
	if err != nil {
		_ = nc.Close()
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		go func(ch ssh.Channel, chReqs <-chan *ssh.Request, user string) {
			for req := range chReqs {
				if req.Type == "exec" {
					var payload struct{ Command string }
					if err := ssh.Unmarshal(req.Payload, &payload); err != nil {
						_ = req.Reply(false, nil)
						continue
					}
					go s.handler(user, payload.Command, ch, req)
				} else {
					_ = req.Reply(false, nil)
				}
			}
		}(ch, chReqs, sc.User())
	}
}

func (s *faultSSHServer) DropAllConns() {
	s.mu.Lock()
	conns := append([]net.Conn(nil), s.conns...)
	s.conns = nil
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (s *faultSSHServer) Close() {
	s.stopOnce.Do(func() {
		_ = s.ln.Close()
		s.DropAllConns()
	})
}

func (s *faultSSHServer) knownHostsFile(t *testing.T, hosts ...string) string {
	t.Helper()
	pub := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(s.signer.PublicKey())))
	var lines []string
	for _, h := range hosts {
		lines = append(lines, fmt.Sprintf("%s %s", h, pub))
	}
	p := filepath.Join(t.TempDir(), "known_hosts")
	require.NoError(t, os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
	return p
}

func sendExitStatus(ch ssh.Channel, code uint32) {
	_, _ = ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{Status: code}))
	_ = ch.Close()
}

func TestSSHClientEnsureBinaryAtomicUploadAndSafety(t *testing.T) {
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
	oldScript := []byte("#!/bin/sh\necho '{\"version\":\"0.0.1\",\"os\":\"linux\",\"arch\":\"amd64\"}'\n")
	require.NoError(t, os.WriteFile(remoteBin, oldScript, 0o700))
	ver, err = client.EnsureBinary(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "0.1.0", ver)
	require.Equal(t, int32(2), providerCalls.Load())

	// Interrupted upload (mid-stream SSH failure) preserves the previous executable.
	require.NoError(t, os.WriteFile(remoteBin, oldScript, 0o700))
	interruptSrv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		switch {
		case strings.Contains(cmd, " version"):
			_, _ = io.WriteString(ch, `{"version":"0.0.1","os":"linux","arch":"amd64"}`+"\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, "uname -s"):
			_, _ = io.WriteString(ch, runtime.GOOS+"\n"+runtime.GOARCH+"\n")
			sendExitStatus(ch, 0)
		default:
			// Simulate mid-stream failure while streaming bytes into the remote temp file.
			c := exec.Command("/bin/sh", "-c", cmd)
			stdinPipe, _ := c.StdinPipe()
			_ = c.Start()
			buf := make([]byte, 128)
			n, _ := io.ReadAtLeast(ch, buf, 1)
			_, _ = stdinPipe.Write(buf[:n])
			// Kill the remote upload shell mid-stream before mv -f can run.
			_ = c.Process.Signal(os.Interrupt)
			_ = stdinPipe.Close()
			_ = c.Wait()
			sendExitStatus(ch, 1)
		}
	})
	intPool := sshx.NewPool(
		harness.NewCountingDialer(map[string]string{"devbox-1": interruptSrv.addr}),
		sshx.Config{UseTailscaleSSH: true, KnownHostsPath: interruptSrv.knownHostsFile(t, "devbox-1")},
	)
	t.Cleanup(intPool.CloseAll)
	intClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            intPool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   remoteBin,
		BinaryProvider: func(goos, goarch string) ([]byte, error) {
			return runnerBytes, nil
		},
	})
	require.NoError(t, err)
	_, err = intClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	gotBin, err := os.ReadFile(remoteBin)
	require.NoError(t, err)
	require.Equal(t, oldScript, gotBin, "previous executable must be preserved on mid-stream interrupted upload")

	// Unsafe destination (group/world-writable parent directory) is refused before writing.
	unsafeDir := filepath.Join(workDir, "unsafe-bin")
	require.NoError(t, os.MkdirAll(unsafeDir, 0o777))
	require.NoError(t, os.Chmod(unsafeDir, 0o777))
	unsafeClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   filepath.Join(unsafeDir, "papaya-runner"),
		BinaryProvider: func(goos, goarch string) ([]byte, error) {
			return runnerBytes, nil
		},
	})
	require.NoError(t, err)
	_, err = unsafeClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe destination")
	_, statErr := os.Stat(filepath.Join(unsafeDir, "papaya-runner"))
	require.True(t, os.IsNotExist(statErr), "unsafe destination must not be written")

	// Unsafe destination (symlink parent directory) is refused before writing.
	symParent := filepath.Join(workDir, "sym-bin")
	require.NoError(t, os.Symlink(filepath.Dir(remoteBin), symParent))
	symClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   filepath.Join(symParent, "papaya-runner-sym"),
		BinaryProvider: func(goos, goarch string) ([]byte, error) {
			return runnerBytes, nil
		},
	})
	require.NoError(t, err)
	_, err = symClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe destination")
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

	// Start launches runner + fakeagent and validates the structured ready record.
	require.NoError(t, client.Start(ctx, target, spec))

	// Contract 873988b: Start on an already-running thread probes readiness and returns nil.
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

	// Process-qualified Conn.Stop with a stale proc emits ErrStaleProcess and
	// leaves the running process alive.
	require.NoError(t, conn.Stop(ctx, "wrong.99", false))
	var sawStaleStop bool
	for !sawStaleStop {
		f, err := conn.Next(ctx)
		require.NoError(t, err)
		if f.Kind == "err" && strings.Contains(f.Msg, runner.ErrStaleProcess.Error()) {
			sawStaleStop = true
		}
	}
	infos, err = client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, runner.StateRunning, infos[0].State)

	// Close detaches without stopping the agent.
	require.NoError(t, conn.Close())
	infos, err = client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, runner.StateRunning, infos[0].State)

	// Re-attach and verify process-qualified attached Stop confirms StateStopped on the stream.
	conn2, err := client.Attach(ctx, target, "t_e2e_1", 0, 2)
	require.NoError(t, err)
	require.NoError(t, conn2.Stop(ctx, conn2.Hello().Proc, true))
	var sawStopped bool
	for !sawStopped {
		f, err := conn2.Next(ctx)
		require.NoError(t, err)
		if f.Kind == "state" && f.State == runner.StateStopped {
			sawStopped = true
		}
	}
	require.NoError(t, conn2.Close())

	// Stop CLI also confirms StateStopped.
	require.NoError(t, client.Stop(ctx, target, "t_e2e_1", true))
	infos, err = client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, runner.StateStopped, infos[0].State)

	// RemoveState deletes the thread directory -> Attach returns ErrNotFound.
	require.NoError(t, client.RemoveState(ctx, target, "t_e2e_1"))
	_, err = client.Attach(ctx, target, "t_e2e_1", 0, 3)
	require.ErrorIs(t, err, runner.ErrNotFound)
}

// TestSSHClientStartReadinessAndPreExecDeadline covers Blocking #3:
// - exit 0 with no structured ready record must fail
// - contention ("already running") before readiness probes until ready or deadline
// - SSH server withholding the exec reply is bounded by StartTimeout
func TestSSHClientStartReadinessAndPreExecDeadline(t *testing.T) {
	var mode atomic.Int32 // 0=no-ready-record, 1=contention-becomes-ready, 2=contention-never-ready, 3=withhold-exec-reply
	var listCalls atomic.Int32
	execRelease := make(chan struct{})
	t.Cleanup(func() { close(execRelease) })

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		m := mode.Load()
		if m == 3 && strings.Contains(cmd, " start ") {
			// Withhold the exec reply until test cleanup.
			<-execRelease
			_ = req.Reply(false, nil)
			_ = ch.Close()
			return
		}
		_ = req.Reply(true, nil)
		_, _ = io.Copy(io.Discard, ch)

		if strings.Contains(cmd, " start ") {
			switch m {
			case 0:
				// Exit 0 with no ready record.
				sendExitStatus(ch, 0)
			case 1, 2:
				_, _ = io.WriteString(ch.Stderr(), "runner already running for thread\n")
				sendExitStatus(ch, 1)
			}
			return
		}
		if strings.Contains(cmd, " list") {
			n := listCalls.Add(1)
			if m == 1 && n >= 2 {
				_, _ = io.WriteString(ch, `[{"thread":"t_probe","state":"running","agentPid":4242}]`+"\n")
			} else {
				_, _ = io.WriteString(ch, `[{"thread":"t_probe","state":"stopped","agentPid":0}]`+"\n")
			}
			sendExitStatus(ch, 0)
			return
		}
		sendExitStatus(ch, 0)
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/usr/local/bin/papaya-runner",
		StartTimeout:  300 * time.Millisecond,
	})
	require.NoError(t, err)

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	spec := runner.Spec{Thread: "t_probe", Agent: "claude", Argv: []string{"true"}, Cwd: "/tmp"}

	// Case 1: exit 0 with no ready record must fail.
	mode.Store(0)
	err = client.Start(ctx, target, spec)
	require.Error(t, err)
	require.Contains(t, err.Error(), "ready record")

	// Case 2: contention before readiness probes List and succeeds once running.
	mode.Store(1)
	listCalls.Store(0)
	err = client.Start(ctx, target, spec)
	require.NoError(t, err)
	require.GreaterOrEqual(t, listCalls.Load(), int32(2))

	// Case 3: contention that never reaches StateRunning fails with DeadlineExceeded.
	mode.Store(2)
	listCalls.Store(0)
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	// Case 4: server withholds exec reply -> Start still returns DeadlineExceeded promptly.
	mode.Store(3)
	start := time.Now()
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 2*time.Second)
}

// TestSSHClientEffectiveIdentityResolutionAndNormalization covers Blocking #4:
// - actual id -u exec count proves cache hit on pooled connection
// - fresh resolution (ResolveEffectiveIdentity) sees UID change at same target
// - SSH transport replacement invalidates the cache
// - two login aliases resolving to the same UID produce the same AccountIdentity
func TestSSHClientEffectiveIdentityResolutionAndNormalization(t *testing.T) {
	var idExecs atomic.Int32
	var uidVal atomic.Value
	uidVal.Store("01000") // leading zero to test numeric UID normalization

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		if strings.TrimSpace(cmd) == "id -u" {
			idExecs.Add(1)
			val := uidVal.Load().(string)
			if user == "alice-alias" {
				val = "1000"
			}
			_, _ = io.WriteString(ch, val+"\n")
			sendExitStatus(ch, 0)
			return
		}
		sendExitStatus(ch, 1)
	})

	d := harness.NewCountingDialer(map[string]string{
		"devbox-1":  srv.addr,
		"DevBox-1.": srv.addr,
	})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1", "DevBox-1."),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	targetA := runner.Target{Host: "DevBox-1.", User: "alice"}
	targetB := runner.Target{Host: "devbox-1", User: "alice-alias"}

	// Hold a pooled connection open (as an active attach/terminal does) so we
	// test cache hits on a live pooled transport vs invalidation on transport drop.
	_, holdRel, err := pool.Acquire(ctx, targetA.Host, targetA.User)
	require.NoError(t, err)
	held := true
	releaseHold := func() {
		if held {
			held = false
			holdRel()
		}
	}
	t.Cleanup(releaseHold)

	// First EffectiveIdentity executes `id -u` and normalizes "01000" -> "1000".
	id1, err := client.EffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{Machine: "devbox-1", UID: "1000"}, id1)
	require.Equal(t, int32(1), idExecs.Load())

	// Second EffectiveIdentity on the same live transport hits cache (zero new id -u execs).
	id2, err := client.EffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, id1, id2)
	require.Equal(t, int32(1), idExecs.Load(), "cache hit must not execute id -u again")

	// Two login aliases resolving to the same OS account produce the exact same AccountIdentity.
	idAlias, err := client.EffectiveIdentity(ctx, targetB)
	require.NoError(t, err)
	require.Equal(t, id1, idAlias)
	require.Equal(t, int32(2), idExecs.Load())

	// UID changes at the same target (e.g. login remapped): ResolveEffectiveIdentity
	// performs fresh resolution and sees the new UID immediately.
	uidVal.Store("2000")
	idFresh, err := client.ResolveEffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{Machine: "devbox-1", UID: "2000"}, idFresh)
	require.Equal(t, int32(3), idExecs.Load())

	// Replacing the SSH transport invalidates the cached UID on the next EffectiveIdentity.
	uidVal.Store("3000")
	srv.DropAllConns()
	releaseHold()
	// Give the pool's Wait goroutine a moment to observe EOF and evict the dead client.
	require.Eventually(t, func() bool {
		idAfterDrop, err := client.EffectiveIdentity(ctx, targetA)
		return err == nil && idAfterDrop.UID == "3000"
	}, 3*time.Second, 20*time.Millisecond)
}

// TestSSHConnWriteCancellationStalledSendAndSessionIsolation covers Blocking #1:
// - cancellation while waiting for the send slot sends zero bytes
// - cancellation during a stalled send retires only that exec channel and reports ErrWriteOutcomeUnknown
// - another session on the same pooled SSH client remains usable
func TestSSHConnWriteCancellationStalledSendAndSessionIsolation(t *testing.T) {
	var receivedMutex sync.Mutex
	var receivedBytes []byte
	bigInFlight := make(chan struct{})
	var bigOnce sync.Once
	stallRead := make(chan struct{})
	t.Cleanup(func() { close(stallRead) })

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		if strings.Contains(cmd, " attach ") {
			// Send hello frame, read just 1 byte once the big write starts so the
			// test knows sendSem is held, then stop reading so the 2 MiB SSH
			// channel window fills up and stalls the client's Write.
			_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_stall","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
			var first [1]byte
			if n, _ := ch.Read(first[:]); n > 0 {
				receivedMutex.Lock()
				receivedBytes = append(receivedBytes, first[:n]...)
				receivedMutex.Unlock()
				bigOnce.Do(func() { close(bigInFlight) })
			}
			<-stallRead
			buf, _ := io.ReadAll(ch)
			receivedMutex.Lock()
			receivedBytes = append(receivedBytes, buf...)
			receivedMutex.Unlock()
			sendExitStatus(ch, 0)
			return
		}
		if strings.Contains(cmd, " list") {
			_, _ = io.WriteString(ch, `[{"thread":"t_ok","state":"running","agentPid":1}]`+"\n")
			sendExitStatus(ch, 0)
			return
		}
		sendExitStatus(ch, 0)
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/usr/local/bin/papaya-runner",
		WriteTimeout:  5 * time.Second,
	})
	require.NoError(t, err)

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	// Hold another active session lease on the same pooled SSH client so we can
	// verify that retiring the stalled exec channel leaves the shared SSH client
	// alive and usable without redialing.
	_, otherRel, err := pool.Acquire(ctx, target.Host, target.User)
	require.NoError(t, err)
	t.Cleanup(otherRel)

	conn, err := client.Attach(ctx, target, "t_stall", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// Fill the 2 MiB SSH channel window with a large write that stalls on send.
	bigPayload := json.RawMessage(`{"d":"` + strings.Repeat("A", 3<<20) + `"}`)
	stallCtx, stallCancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer stallCancel()

	stallErrCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(stallCtx, "r1.1", "w-big", bigPayload, nil)
		stallErrCh <- werr
	}()

	// Wait until w-big has definitely acquired sendSem and started writing to SSH.
	select {
	case <-bigInFlight:
	case <-time.After(2 * time.Second):
		t.Fatal("big write did not start transmitting in time")
	}

	// A second Write waiting for the send slot cancels BEFORE handoff -> zero bytes sent,
	// returns context.DeadlineExceeded (NOT ErrWriteOutcomeUnknown).
	waiterCtx, waiterCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer waiterCancel()
	_, waiterErr := conn.Write(waiterCtx, "r1.1", "w-cancelled-before-handoff", json.RawMessage(`{"secret":"MUST_NOT_BE_SENT"}`), nil)
	require.ErrorIs(t, waiterErr, context.DeadlineExceeded)
	require.False(t, errors.Is(waiterErr, runner.ErrWriteOutcomeUnknown), "pre-handoff cancellation must not be classified as unknown")

	// The stalled big write times out, retires only its exec channel, and classifies as unknown.
	stallErr := <-stallErrCh
	require.ErrorIs(t, stallErr, runner.ErrWriteOutcomeUnknown)
	require.ErrorIs(t, stallErr, context.DeadlineExceeded)

	// Another session on the SAME pooled SSH client remains completely usable.
	dialsBefore := d.Dials.Load()
	infos, err := client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, "t_ok", infos[0].Thread)
	require.Equal(t, dialsBefore, d.Dials.Load(), "shared SSH client must stay alive without redialing")

	// Confirm the cancelled pre-handoff write's bytes were never transmitted.
	receivedMutex.Lock()
	got := string(receivedBytes)
	receivedMutex.Unlock()
	require.NotContains(t, got, "MUST_NOT_BE_SENT")
}

// TestSSHConnCloseWakesSaturatedReaderAndSettlesWaiters covers Blocking #2:
// - server saturates the 256-frame queue with no active Next call
// - a pending Write is waiting for its ack
// - Close() returns promptly (reader exited) and settles the pending waiter
func TestSSHConnCloseWakesSaturatedReaderAndSettlesWaiters(t *testing.T) {
	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_sat","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
		// Emit 320 line frames (> 256 channel buffer) so readLoop blocks on c.frames <- f.
		for i := 1; i <= 320; i++ {
			_, _ = fmt.Fprintf(ch, `{"k":"line","seq":%d,"src":"agent","line":{"n":%d}}`+"\n", i, i)
		}
		// Keep the channel open until the client closes it.
		_, _ = io.Copy(io.Discard, ch)
		sendExitStatus(ch, 0)
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/usr/local/bin/papaya-runner",
		WriteTimeout:  10 * time.Second,
	})
	require.NoError(t, err)

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	conn, err := client.Attach(ctx, target, "t_sat", 0, 1)
	require.NoError(t, err)

	// Let the server saturate the 256-frame buffer with NO active Next() call.
	time.Sleep(150 * time.Millisecond)

	// Start a Write that will never get an ack because readLoop is blocked on the full queue.
	writeErrCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(ctx, "r1.1", "w-pending", json.RawMessage(`{"type":"user"}`), nil)
		writeErrCh <- werr
	}()
	time.Sleep(50 * time.Millisecond)

	// Close must wake readLoop, wait for reader exit, release the pool lease, and settle waiters promptly.
	closeDone := make(chan error, 1)
	go func() { closeDone <- conn.Close() }()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Close() deadlocked on saturated frame queue")
	}

	select {
	case werr := <-writeErrCh:
		require.ErrorIs(t, werr, runner.ErrWriteOutcomeUnknown)
		require.ErrorIs(t, werr, io.EOF)
	case <-time.After(2 * time.Second):
		t.Fatal("pending Write waiter did not settle promptly after Close()")
	}
}

// TestSSHConnAckRoutingDuplicateLateAndMalformed covers Blocking #5:
// - duplicate in-flight write ID is rejected without clobbering the first waiter
// - cancelled write followed by a late ack does not corrupt the stream
// - malformed ack (seq <= 0) returns an error instead of success
func TestSSHConnAckRoutingDuplicateLateAndMalformed(t *testing.T) {
	releaseFirstAck := make(chan struct{})
	releaseLateAck := make(chan struct{})

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_ack","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
		sc := bufio.NewScanner(ch)
		for sc.Scan() {
			var f runner.HubFrame
			if err := json.Unmarshal(sc.Bytes(), &f); err != nil {
				continue
			}
			if f.Kind != "write" {
				continue
			}
			switch f.ID {
			case "w-dup":
				go func() {
					<-releaseFirstAck
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-dup","seq":10}`+"\n")
				}()
			case "w-late":
				go func() {
					<-releaseLateAck
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-late","seq":11}`+"\n")
				}()
			case "w-bad":
				_, _ = io.WriteString(ch, `{"k":"ack","id":"w-bad","seq":0}`+"\n")
			case "w-after":
				_, _ = io.WriteString(ch, `{"k":"ack","id":"w-after","seq":12}`+"\n")
			}
		}
		sendExitStatus(ch, 0)
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/usr/local/bin/papaya-runner",
		WriteTimeout:  5 * time.Second,
	})
	require.NoError(t, err)

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	conn, err := client.Attach(ctx, target, "t_ack", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// 1. Duplicate in-flight write ID: first stays pending, second is rejected with ErrDuplicateWriteID.
	type wres struct {
		seq int64
		err error
	}
	firstCh := make(chan wres, 1)
	go func() {
		seq, werr := conn.Write(ctx, "r1.1", "w-dup", json.RawMessage(`{"n":1}`), nil)
		firstCh <- wres{seq: seq, err: werr}
	}()
	time.Sleep(50 * time.Millisecond)

	_, dupErr := conn.Write(ctx, "r1.1", "w-dup", json.RawMessage(`{"n":2}`), nil)
	require.ErrorIs(t, dupErr, runner.ErrDuplicateWriteID)

	close(releaseFirstAck)
	first := <-firstCh
	require.NoError(t, first.err)
	require.Equal(t, int64(10), first.seq)

	// 2. Cancellation followed by a late acknowledgement: returns ErrWriteOutcomeUnknown + DeadlineExceeded,
	// and subsequent late ack does not break later writes.
	lateCtx, lateCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer lateCancel()
	_, lateErr := conn.Write(lateCtx, "r1.1", "w-late", json.RawMessage(`{"n":3}`), nil)
	require.ErrorIs(t, lateErr, runner.ErrWriteOutcomeUnknown)
	require.ErrorIs(t, lateErr, context.DeadlineExceeded)
	close(releaseLateAck)
	time.Sleep(50 * time.Millisecond)

	// 3. Malformed acknowledgement (seq == 0) must return an error, not success.
	_, badErr := conn.Write(ctx, "r1.1", "w-bad", json.RawMessage(`{"n":4}`), nil)
	require.Error(t, badErr)
	require.Contains(t, badErr.Error(), "malformed ack")

	// Stream remains healthy for subsequent writes.
	seq, err := conn.Write(ctx, "r1.1", "w-after", json.RawMessage(`{"n":5}`), nil)
	require.NoError(t, err)
	require.Equal(t, int64(12), seq)
}

// Sanity check that real `id -u` through harness.SSHServer matches os.Geteuid().
func TestSSHClientEffectiveIdentityRealExec(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	pool := newTestPool(t, srv)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := client.EffectiveIdentity(ctx, runner.Target{Host: "devbox-1", User: "tester"})
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{
		Machine: "devbox-1",
		UID:     strconv.Itoa(os.Geteuid()),
	}, id)
}
