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
// injection (withheld session-open or exec replies, stalled channel windows,
// custom runner frames, and per-exec command counting).
type faultSSHServer struct {
	addr         string
	signer       ssh.Signer
	ln           net.Listener
	handler      func(user, cmd string, ch ssh.Channel, req *ssh.Request)
	onNewSession func(newCh ssh.NewChannel) bool // if non-nil and returns true, handler owns newCh
	mu           sync.Mutex
	conns        []net.Conn
	stopOnce     sync.Once
	// maxSessions, when set, refuses further sessions on a connection as
	// sshd does past its MaxSessions; onRefused is told.
	maxSessions int
	onRefused   func()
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
	var open atomic.Int32
	for newCh := range chans {
		if newCh.ChannelType() != "session" {
			_ = newCh.Reject(ssh.UnknownChannelType, "only session")
			continue
		}
		if s.onNewSession != nil && s.onNewSession(newCh) {
			continue
		}
		if s.maxSessions > 0 && int(open.Load()) >= s.maxSessions {
			s.onRefused()
			_ = newCh.Reject(ssh.ConnectionFailed, "open failed")
			continue
		}
		ch, chReqs, err := newCh.Accept()
		if err != nil {
			continue
		}
		open.Add(1)
		go func(ch ssh.Channel, chReqs <-chan *ssh.Request, user string) {
			defer open.Add(-1)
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
			c := exec.Command("/bin/sh", "-c", cmd)
			stdinPipe, _ := c.StdinPipe()
			_ = c.Start()
			buf := make([]byte, 128)
			n, _ := io.ReadAtLeast(ch, buf, 1)
			_, _ = stdinPipe.Write(buf[:n])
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
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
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
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
	})
	require.NoError(t, err)
	_, err = unsafeClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe destination")
	_, statErr := os.Stat(filepath.Join(unsafeDir, "papaya-runner"))
	require.True(t, os.IsNotExist(statErr), "unsafe destination must not be written")

	// Unsafe ancestor directory (0777 grandparent above a 0700 parent) is refused.
	unsafeAnc := filepath.Join(workDir, "unsafe-anc")
	privChild := filepath.Join(unsafeAnc, "priv-bin")
	require.NoError(t, os.MkdirAll(privChild, 0o700))
	require.NoError(t, os.Chmod(unsafeAnc, 0o777))
	require.NoError(t, os.Chmod(privChild, 0o700))
	ancClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   filepath.Join(privChild, "papaya-runner"),
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
	})
	require.NoError(t, err)
	_, err = ancClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe destination")

	// Existing directory at the executable path is refused.
	dirAtBin := filepath.Join(workDir, "bin", "existing-dir")
	require.NoError(t, os.MkdirAll(dirAtBin, 0o700))
	dirBinClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   dirAtBin,
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
	})
	require.NoError(t, err)
	_, err = dirBinClient.EnsureBinary(ctx, target)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsafe destination")

	// Unsafe destination (symlink parent directory) is refused before writing.
	symParent := filepath.Join(workDir, "sym-bin")
	require.NoError(t, os.Symlink(filepath.Dir(remoteBin), symParent))
	symClient, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   filepath.Join(symParent, "papaya-runner-sym"),
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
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
	// The agent passes papaya-runner's trusted-executable rule only outside
	// the sticky, world-writable /tmp (trustedTemp).
	fakeAgentPath := filepath.Join(trustedTemp(t), "fakeagent.sh")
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

	// Create an unrelated thread with a torn trailing append on disk to prove
	// Start contention probing never opens or truncates unrelated thread logs.
	unrelatedDir := filepath.Join(stateDir, "threads", "t_unrelated_live")
	require.NoError(t, os.MkdirAll(unrelatedDir, 0o700))
	unrelatedLog := filepath.Join(unrelatedDir, "events.00000001.ndjson")
	tornBytes := []byte(`{"seq":1,"t":1000,"src":"runner","line":{"event":"start","proc":"r9.1"}}` + "\n" +
		`{"seq":2,"t":1001,"src":"agent","line":{"torn":`)
	require.NoError(t, os.WriteFile(unrelatedLog, tornBytes, 0o600))

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   remoteBin,
		StateDir:        stateDir,
		BinaryProvider:  func(goos, goarch string) ([]byte, error) { return runnerBytes, nil },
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

	// Contract 873988b: Start on an already-running thread probes readiness via
	// read-only attach (gen=0, no writer takeover, no List / no log repair).
	require.NoError(t, client.Start(ctx, target, spec))

	// Unrelated thread's live torn log bytes must be 100% untouched.
	gotTorn, err := os.ReadFile(unrelatedLog)
	require.NoError(t, err)
	require.Equal(t, tornBytes, gotTorn, "start contention probe must never touch or truncate unrelated thread logs")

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

	// Correlated Conn.Stop with a stale proc returns ErrStaleProcess directly
	// and leaves the running agent alive.
	err = conn.Stop(ctx, "wrong.99", false)
	require.ErrorIs(t, err, runner.ErrStaleProcess)

	// Close detaches without stopping the agent.
	require.NoError(t, conn.Close())

	// Stop CLI confirms StateStopped.
	require.NoError(t, client.Stop(ctx, target, "t_e2e_1", true))

	// RemoveState deletes the thread directory -> Attach returns ErrNotFound.
	require.NoError(t, client.RemoveState(ctx, target, "t_e2e_1"))
	_, err = client.Attach(ctx, target, "t_e2e_1", 0, 3)
	require.ErrorIs(t, err, runner.ErrNotFound)
}

// TestSSHClientStartReadinessAndLiveAttachProbe covers Sol Blocking #2 & #3:
// - exit 0 with no structured ready record must fail
// - contention ("already running") uses read-only attach (gen=0) without calling List
// - SSH server withholding the exec reply tears down the owned session promptly
func TestSSHClientStartReadinessAndLiveAttachProbe(t *testing.T) {
	var mode atomic.Int32 // 0=no-ready-record, 1=contention-becomes-ready, 2=contention-never-ready, 3=withhold-exec-reply, 4=contention-with-a-stopping-runner
	var attachProbes atomic.Int32
	var starts atomic.Int32
	var listCalls atomic.Int32
	execRelease := make(chan struct{})
	t.Cleanup(func() { close(execRelease) })

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		m := mode.Load()
		if m == 3 && strings.Contains(cmd, " start ") {
			<-execRelease
			_ = req.Reply(false, nil)
			_ = ch.Close()
			return
		}
		_ = req.Reply(true, nil)

		if strings.Contains(cmd, " list") {
			listCalls.Add(1)
			_, _ = io.WriteString(ch, "[]\n")
			sendExitStatus(ch, 0)
			return
		}
		if strings.Contains(cmd, " attach ") {
			require.Contains(t, cmd, "--gen 0", "contention probe must be read-only (--gen 0, no writer takeover)")
			n := attachProbes.Add(1)
			if m == 1 && n >= 2 {
				_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_probe","state":"running","proc":"r1.1","agentPid":4242,"logId":"l1","procSeq":1}`+"\n")
			} else {
				_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_probe","state":"stopped","proc":"","agentPid":0}`+"\n")
			}
			_, _ = io.Copy(io.Discard, ch)
			sendExitStatus(ch, 0)
			return
		}
		_, _ = io.Copy(io.Discard, ch)
		if strings.Contains(cmd, " start ") {
			n := starts.Add(1)
			switch {
			case m == 0:
				sendExitStatus(ch, 0)
			case m == 4 && n >= 2:
				// The stopping runner has released the lock.
				_, _ = io.WriteString(ch, `{"ok":true,"thread":"t_probe","proc":"r2.1","runnerPid":11,"agentPid":4343}`+"\n")
				sendExitStatus(ch, 0)
			default:
				_, _ = io.WriteString(ch.Stderr(), "runner already running for thread\n")
				sendExitStatus(ch, 1)
			}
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

	// Case 2: contention probes read-only attach (gen=0) and never calls List.
	mode.Store(1)
	attachProbes.Store(0)
	listCalls.Store(0)
	err = client.Start(ctx, target, spec)
	require.NoError(t, err)
	require.GreaterOrEqual(t, attachProbes.Load(), int32(2))
	require.Equal(t, int32(0), listCalls.Load(), "contention probe must not call List")

	// Case 3: contention that never reaches StateRunning fails with DeadlineExceeded.
	mode.Store(2)
	attachProbes.Store(0)
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, int32(0), listCalls.Load())

	// Case 3b: the lock is held by a runner whose agent has exited (it says
	// stopped while it shuts down): Start does not wait for it to become
	// ready, which it never will; it starts again once the lock is free.
	mode.Store(4)
	attachProbes.Store(0)
	starts.Store(0)
	err = client.Start(ctx, target, spec)
	require.NoError(t, err)
	require.Equal(t, int32(2), starts.Load())
	require.Equal(t, int32(1), attachProbes.Load())

	// Case 4: server withholds exec reply -> Start returns DeadlineExceeded promptly.
	mode.Store(3)
	start := time.Now()
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Less(t, time.Since(start), 2*time.Second)
}

// TestSSHClientRepeatedTimeoutsBoundedWorkAndTerminalSurvives covers Sol Blocking #3:
//   - repeated withheld exec replies tear down owned sessions with zero leaked PendingOpens
//     while a terminal-like session on the same transport keeps working
//   - repeated withheld session-open replies are bounded at MaxPendingOpens (returning
//     ErrTransportStalled instead of piling up work), the existing terminal stays alive,
//     and transport death clears the stalled state.
func TestSSHClientRepeatedTimeoutsBoundedWorkAndTerminalSurvives(t *testing.T) {
	var holdNewSessions atomic.Bool
	releaseAll := make(chan struct{})
	t.Cleanup(func() { close(releaseAll) })

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		if cmd == "terminal-echo" {
			_ = req.Reply(true, nil)
			sc := bufio.NewScanner(ch)
			for sc.Scan() {
				_, _ = io.WriteString(ch, "echo:"+sc.Text()+"\n")
			}
			sendExitStatus(ch, 0)
			return
		}
		// Withhold exec reply indefinitely until cleanup.
		<-releaseAll
		_ = req.Reply(false, nil)
		_ = ch.Close()
	})
	srv.onNewSession = func(newCh ssh.NewChannel) bool {
		if !holdNewSessions.Load() {
			return false
		}
		// Withhold the session-open reply indefinitely.
		go func() {
			<-releaseAll
			_ = newCh.Reject(ssh.Prohibited, "cleanup")
		}()
		return true
	}

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:            pool,
		RemoteBinPath:   "/usr/local/bin/papaya-runner",
		StartTimeout:    120 * time.Millisecond,
		MaxPendingOpens: 2,
	})
	require.NoError(t, err)

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	spec := runner.Spec{Thread: "t_bound", Agent: "claude", Argv: []string{"true"}, Cwd: "/tmp"}

	// Open a long-lived terminal-like session on the SAME pooled SSH transport.
	sshClient, relTerm, err := pool.Acquire(ctx, target.Host, target.User)
	require.NoError(t, err)
	t.Cleanup(relTerm)
	termExec, err := sshx.OpenExec(sshClient, "terminal-echo")
	require.NoError(t, err)
	t.Cleanup(func() { _ = termExec.Close() })
	termReader := bufio.NewReader(termExec.Stdout())

	checkTerminalAlive := func(msg string) {
		t.Helper()
		_, werr := termExec.Write([]byte(msg + "\n"))
		require.NoError(t, werr)
		line, rerr := termReader.ReadString('\n')
		require.NoError(t, rerr)
		require.Equal(t, "echo:"+msg+"\n", line)
	}
	checkTerminalAlive("before")

	// Part A: 5 repeated withheld exec-reply timeouts tear down owned sessions cleanly.
	for i := 0; i < 5; i++ {
		err = client.Start(ctx, target, spec)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	}
	require.Equal(t, 0, client.PendingOpens(), "owned sessions must be torn down with zero pending opens")
	checkTerminalAlive("after-exec-timeouts")

	// Part B: withheld session-open replies are bounded to MaxPendingOpens (2).
	holdNewSessions.Store(true)
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.Equal(t, 2, client.PendingOpens())

	// 3rd+ attempts fail fast immediately with ErrTransportStalled without piling up work.
	fastStart := time.Now()
	err = client.Start(ctx, target, spec)
	require.ErrorIs(t, err, runner.ErrTransportStalled)
	require.Less(t, time.Since(fastStart), 50*time.Millisecond)
	require.Equal(t, 2, client.PendingOpens(), "outstanding session-open attempts must stay bounded at MaxPendingOpens")

	// Existing terminal on the same transport stays alive and responsive.
	checkTerminalAlive("during-stalled-opens")

	// Transport death clears per-transport pending state for recovery.
	srv.DropAllConns()
	require.Eventually(t, func() bool {
		return client.PendingOpens() == 0
	}, 2*time.Second, 20*time.Millisecond)
}

// TestSSHConnFreshMachineAttachAndCorrelatedStop covers Henry's E2E bugs #1 & #2
// and Sol Blocking #1 & #3 (24c7502):
//   - Attach on a fresh machine (completed exit status 127) returns ErrRunnerMissing
//   - Attach on a dropped channel WITH incidental "not found" stderr stays a transport error
//   - Attach on a non-127 exit WITH incidental "not found" stderr stays an error
//   - Correlated Conn.Stop returns ErrStaleProcess on stale refusal or mismatched ack Proc,
//     avoids wire-ID collision with a caller-supplied "s_1" Write, and emits zero err frames on Next()
func TestSSHConnFreshMachineAttachAndCorrelatedStop(t *testing.T) {
	var attachMode atomic.Int32 // 0=missing-binary-127, 1=dropped-with-stderr, 2=exit1-with-stderr, 3=correlated-stop-and-collision
	releaseWriteS1 := make(chan struct{})
	sawWriteS1 := make(chan struct{})
	var sawS1Once sync.Once

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		switch attachMode.Load() {
		case 0:
			// Completed POSIX exit-status 127 ("command not found").
			_, _ = io.WriteString(ch.Stderr(), "/bin/sh: 1: /home/u/.local/bin/papaya-runner: not found\n")
			sendExitStatus(ch, 127)
		case 1:
			// Dropped channel (no exit-status) WITH incidental "not found" stderr.
			_, _ = io.WriteString(ch.Stderr(), "ssh diagnostic: helper not found\n")
			_ = ch.Close()
		case 2:
			// Non-missing exit code (1) WITH incidental "not found" stderr.
			_, _ = io.WriteString(ch.Stderr(), "config file not found\n")
			sendExitStatus(ch, 1)
		case 3:
			_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_stop","state":"running","proc":"r2.1","logId":"l1","procSeq":1}`+"\n")
			sc := bufio.NewScanner(ch)
			for sc.Scan() {
				var hf runner.HubFrame
				if err := json.Unmarshal(sc.Bytes(), &hf); err != nil {
					continue
				}
				switch hf.Kind {
				case "write":
					if hf.ID == "s_1" {
						sawS1Once.Do(func() { close(sawWriteS1) })
						go func(id string) {
							<-releaseWriteS1
							_, _ = fmt.Fprintf(ch, `{"k":"ack","id":%q,"seq":7}`+"\n", id)
						}(hf.ID)
					}
				case "stop":
					if hf.Proc == "mismatch.1" {
						_, _ = fmt.Fprintf(ch, `{"k":"ack","id":%q,"proc":"r2.1"}`+"\n", hf.ID)
						continue
					}
					if hf.Proc != "" && hf.Proc != "r2.1" {
						_, _ = fmt.Fprintf(ch, `{"k":"err","id":%q,"proc":"r2.1","msg":%q}`+"\n", hf.ID, runner.ErrStaleProcess.Error())
						continue
					}
					_, _ = fmt.Fprintf(ch, `{"k":"ack","id":%q,"proc":"r2.1"}`+"\n", hf.ID)
					_, _ = io.WriteString(ch, `{"k":"state","state":"stopped","reason":"killed"}`+"\n")
					sendExitStatus(ch, 0)
					return
				}
			}
			sendExitStatus(ch, 0)
		}
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Pool:          pool,
		RemoteBinPath: "/home/u/.local/bin/papaya-runner",
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}

	// 1. Missing remote binary (exit 127) -> ErrRunnerMissing, never
	// ErrNotFound: nothing ran, so nothing is known of the thread's state.
	attachMode.Store(0)
	_, err = client.Attach(ctx, target, "t_fresh", 0, 1)
	require.ErrorIs(t, err, runner.ErrRunnerMissing)
	require.False(t, errors.Is(err, runner.ErrNotFound), "a missing executable taken as absent state")

	// 2. Dropped channel with incidental "not found" stderr -> NOT ErrNotFound.
	attachMode.Store(1)
	_, err = client.Attach(ctx, target, "t_drop", 0, 1)
	require.Error(t, err)
	require.False(t, errors.Is(err, runner.ErrNotFound), "dropped channel with incidental stderr must not be misclassified as ErrNotFound")

	// 3. Non-127 exit with incidental "not found" stderr -> NOT ErrNotFound.
	attachMode.Store(2)
	_, err = client.Attach(ctx, target, "t_exit1", 0, 1)
	require.Error(t, err)
	require.False(t, errors.Is(err, runner.ErrNotFound), "non-127 exit with incidental stderr must not be misclassified as ErrNotFound")

	// 4. Correlated Conn.Stop + wire-ID collision with caller-supplied "s_1" Write + mismatched ack Proc.
	attachMode.Store(3)
	conn, err := client.Attach(ctx, target, "t_stop", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	writeDone := make(chan struct {
		seq int64
		err error
	}, 1)
	go func() {
		seq, werr := conn.Write(ctx, "r2.1", "s_1", json.RawMessage(`{"n":1}`), nil)
		writeDone <- struct {
			seq int64
			err error
		}{seq: seq, err: werr}
	}()
	select {
	case <-sawWriteS1:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not observe Write(s_1)")
	}

	err = conn.Stop(ctx, "r1.1", false)
	require.ErrorIs(t, err, runner.ErrStaleProcess)

	err = conn.Stop(ctx, "mismatch.1", false)
	require.ErrorIs(t, err, runner.ErrStaleProcess, "stop ack naming a different proc than requested must fail with ErrStaleProcess")

	close(releaseWriteS1)
	wres := <-writeDone
	require.NoError(t, wres.err)
	require.Equal(t, int64(7), wres.seq)

	require.NoError(t, conn.Stop(ctx, "r2.1", true))
	f, err := conn.Next(ctx)
	require.NoError(t, err)
	require.Equal(t, "state", f.Kind, "Next() must see state:stopped with zero uncorrelated err frames before it")
	require.Equal(t, runner.StateStopped, f.State)
}

type testAcquirer struct {
	pool    *sshx.Pool
	calls   atomic.Int32
	failErr atomic.Value // stores error
}

func (a *testAcquirer) Acquire(ctx context.Context, t runner.Target) (*ssh.Client, func(), error) {
	a.calls.Add(1)
	if v := a.failErr.Load(); v != nil {
		if err, ok := v.(error); ok && err != nil {
			return nil, nil, err
		}
	}
	return a.pool.Acquire(ctx, t.Host, t.User)
}

func (a *testAcquirer) AddOnDeath(fn sshx.DeathFunc) func() {
	return a.pool.AddOnDeath(fn)
}

// TestSSHClientVerifiedTransportAcquirerAllOpsAndRejection covers Sol Blocking #2 (24c7502):
//   - all runner operations (EnsureBinary, Start, Attach, List, Stop, RemoveState,
//     EffectiveIdentity, ResolveEffectiveIdentity) acquire transports exclusively
//     through TransportAcquirer (with Pool == nil)
//   - when TransportAcquirer fails identity verification, zero remote execs occur
//     (neither account lookup nor runner commands reach the remote SSH server)
func TestSSHClientVerifiedTransportAcquirerAllOpsAndRejection(t *testing.T) {
	var remoteExecs atomic.Int32
	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		remoteExecs.Add(1)
		_ = req.Reply(true, nil)
		switch {
		case strings.TrimSpace(cmd) == "id -u":
			_, _ = io.WriteString(ch, "1000\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " version"):
			_, _ = io.WriteString(ch, `{"version":"0.1.0","os":"linux","arch":"amd64"}`+"\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " start "):
			_, _ = io.Copy(io.Discard, ch)
			_, _ = io.WriteString(ch, `{"ok":true,"thread":"t_acq","proc":"r1.1","runnerPid":10,"agentPid":20}`+"\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " attach "):
			_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_acq","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
			_, _ = io.Copy(io.Discard, ch)
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " list"):
			_, _ = io.WriteString(ch, `[{"thread":"t_acq","state":"running","agentPid":20}]`+"\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " stop "):
			_, _ = io.WriteString(ch, `{"k":"state","state":"stopped"}`+"\n")
			sendExitStatus(ch, 0)
		case strings.Contains(cmd, " remove "):
			_, _ = io.WriteString(ch, `{"k":"removed","thread":"t_acq"}`+"\n")
			sendExitStatus(ch, 0)
		default:
			_, _ = io.Copy(io.Discard, ch)
			sendExitStatus(ch, 0)
		}
	})

	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)

	acq := &testAcquirer{pool: pool}
	client, err := runner.NewSSHClient(runner.SSHClientConfig{
		Acquirer:        acq,
		ExpectedVersion: "0.1.0",
		RemoteBinPath:   "/usr/local/bin/papaya-runner",
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	spec := runner.Spec{Thread: "t_acq", Agent: "claude", Argv: []string{"true"}, Cwd: "/tmp"}

	ver, err := client.EnsureBinary(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "0.1.0", ver)
	require.NoError(t, client.Start(ctx, target, spec))
	conn, err := client.Attach(ctx, target, "t_acq", 0, 1)
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	infos, err := client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.NoError(t, client.Stop(ctx, target, "t_acq", true))
	require.NoError(t, client.RemoveState(ctx, target, "t_acq"))
	id1, err := client.EffectiveIdentity(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "1000", id1.UID)
	id2, err := client.ResolveEffectiveIdentity(ctx, target)
	require.NoError(t, err)
	require.Equal(t, "1000", id2.UID)
	require.GreaterOrEqual(t, acq.calls.Load(), int32(8))

	errVerify := errors.New("identity verification failed")
	acq.failErr.Store(errVerify)
	execsBefore := remoteExecs.Load()

	_, err = client.EnsureBinary(ctx, target)
	require.ErrorIs(t, err, errVerify)
	require.ErrorIs(t, client.Start(ctx, target, spec), errVerify)
	_, err = client.Attach(ctx, target, "t_acq", 0, 2)
	require.ErrorIs(t, err, errVerify)
	_, err = client.List(ctx, target)
	require.ErrorIs(t, err, errVerify)
	require.ErrorIs(t, client.Stop(ctx, target, "t_acq", true), errVerify)
	require.ErrorIs(t, client.RemoveState(ctx, target, "t_acq"), errVerify)
	_, err = client.EffectiveIdentity(ctx, target)
	require.ErrorIs(t, err, errVerify)
	_, err = client.ResolveEffectiveIdentity(ctx, target)
	require.ErrorIs(t, err, errVerify)
	require.Equal(t, execsBefore, remoteExecs.Load(), "verification failure must reach neither account lookup nor remote exec")
}

// TestSSHClientEffectiveIdentityResolutionAndNormalization covers Blocking #4.
func TestSSHClientEffectiveIdentityResolutionAndNormalization(t *testing.T) {
	var idExecs atomic.Int32
	var uidVal atomic.Value
	uidVal.Store("01000")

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

	id1, err := client.EffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{Machine: "devbox-1", UID: "1000"}, id1)
	require.Equal(t, int32(1), idExecs.Load())

	id2, err := client.EffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, id1, id2)
	require.Equal(t, int32(1), idExecs.Load(), "cache hit must not execute id -u again")

	idAlias, err := client.EffectiveIdentity(ctx, targetB)
	require.NoError(t, err)
	require.Equal(t, id1, idAlias)
	require.Equal(t, int32(2), idExecs.Load())

	uidVal.Store("2000")
	idFresh, err := client.ResolveEffectiveIdentity(ctx, targetA)
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{Machine: "devbox-1", UID: "2000"}, idFresh)
	require.Equal(t, int32(3), idExecs.Load())

	uidVal.Store("3000")
	srv.DropAllConns()
	releaseHold()
	require.Eventually(t, func() bool {
		idAfterDrop, err := client.EffectiveIdentity(ctx, targetA)
		return err == nil && idAfterDrop.UID == "3000"
	}, 3*time.Second, 20*time.Millisecond)
}

// TestSSHConnWriteCancellationStalledSendAndSessionIsolation covers Blocking #1 (56cfee2).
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
	_, otherRel, err := pool.Acquire(ctx, target.Host, target.User)
	require.NoError(t, err)
	t.Cleanup(otherRel)

	conn, err := client.Attach(ctx, target, "t_stall", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	bigPayload := json.RawMessage(`{"d":"` + strings.Repeat("A", 3<<20) + `"}`)
	stallCtx, stallCancel := context.WithCancel(ctx)
	defer stallCancel()

	stallErrCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(stallCtx, "r1.1", "w-big", bigPayload, nil)
		stallErrCh <- werr
	}()

	select {
	case <-bigInFlight:
	case <-time.After(10 * time.Second):
		t.Fatal("big write did not start transmitting in time")
	}

	waiterCtx, waiterCancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer waiterCancel()
	_, waiterErr := conn.Write(waiterCtx, "r1.1", "w-cancelled-before-handoff", json.RawMessage(`{"secret":"MUST_NOT_BE_SENT"}`), nil)
	require.ErrorIs(t, waiterErr, context.DeadlineExceeded)
	require.False(t, errors.Is(waiterErr, runner.ErrWriteOutcomeUnknown), "pre-handoff cancellation must not be classified as unknown")

	// Cancel the stalled write only after it is confirmed in flight and the
	// queued waiter has already cancelled before handoff.
	stallCancel()
	stallErr := <-stallErrCh
	require.ErrorIs(t, stallErr, runner.ErrWriteOutcomeUnknown)
	require.ErrorIs(t, stallErr, context.Canceled)

	dialsBefore := d.Dials.Load()
	infos, err := client.List(ctx, target)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	require.Equal(t, "t_ok", infos[0].Thread)
	require.Equal(t, dialsBefore, d.Dials.Load(), "shared SSH client must stay alive without redialing")

	receivedMutex.Lock()
	got := string(receivedBytes)
	receivedMutex.Unlock()
	require.NotContains(t, got, "MUST_NOT_BE_SENT")
}

// TestSSHConnCloseWakesSaturatedReaderAndSettlesWaiters covers Blocking #2 (56cfee2).
func TestSSHConnCloseWakesSaturatedReaderAndSettlesWaiters(t *testing.T) {
	framesSent := make(chan struct{})
	writeReceived := make(chan struct{})
	var writeOnce sync.Once

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_sat","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
		for i := 1; i <= 320; i++ {
			_, _ = fmt.Fprintf(ch, `{"k":"line","seq":%d,"src":"agent","line":{"n":%d}}`+"\n", i, i)
		}
		close(framesSent)
		sc := bufio.NewScanner(ch)
		for sc.Scan() {
			if strings.Contains(sc.Text(), `"w-pending"`) {
				writeOnce.Do(func() { close(writeReceived) })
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
		WriteTimeout:  10 * time.Second,
	})
	require.NoError(t, err)

	queueFull := make(chan struct{})
	var queueFullOnce sync.Once
	runner.SetFrameQueueFullHookForTest(client, func() {
		queueFullOnce.Do(func() { close(queueFull) })
	})

	ctx := context.Background()
	target := runner.Target{Host: "devbox-1", User: "tester"}
	conn, err := client.Attach(ctx, target, "t_sat", 0, 1)
	require.NoError(t, err)

	select {
	case <-framesSent:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not finish writing saturation frames")
	}

	// Wait on the client-side queue-full barrier so we know the client's 256-slot
	// inbound frame queue is actually saturated and readLoop is blocked on enqueue
	// (not merely buffered inside SSH).
	select {
	case <-queueFull:
	case <-time.After(5 * time.Second):
		t.Fatal("client frame queue did not saturate in time")
	}

	writeErrCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(ctx, "r1.1", "w-pending", json.RawMessage(`{"type":"user"}`), nil)
		writeErrCh <- werr
	}()
	select {
	case <-writeReceived:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not receive pending write before Close()")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- conn.Close() }()

	select {
	case err := <-closeDone:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("Close() deadlocked on saturated frame queue")
	}

	select {
	case werr := <-writeErrCh:
		require.ErrorIs(t, werr, runner.ErrWriteOutcomeUnknown)
		require.ErrorIs(t, werr, io.EOF)
	case <-time.After(5 * time.Second):
		t.Fatal("pending Write waiter did not settle promptly after Close()")
	}
}

// TestSSHConnAckRoutingDuplicateSameIDQuarantineAndMalformed covers Sol Blocking #1 (693e734):
//   - duplicate in-flight write ID is rejected without clobbering the first waiter
//   - deterministic SAME-ID retry after timeout is quarantined (ErrWriteOutcomeUnknown)
//     even when the late ack from the timed-out attempt arrives
//   - malformed ack (seq <= 0) and runner logged-only / post-stdin persistence errors
//     are classified as ErrWriteOutcomeUnknown
func TestSSHConnAckRoutingDuplicateSameIDQuarantineAndMalformed(t *testing.T) {
	dupReceived := make(chan struct{})
	var dupOnce sync.Once
	lateReceived := make(chan struct{})
	var lateOnce sync.Once
	releaseFirstAck := make(chan struct{})
	releaseLateAck := make(chan struct{})
	lateAckSent := make(chan struct{})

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
				dupOnce.Do(func() { close(dupReceived) })
				go func() {
					<-releaseFirstAck
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-dup","seq":10}`+"\n")
				}()
			case "w-late":
				lateOnce.Do(func() { close(lateReceived) })
				go func() {
					<-releaseLateAck
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-late","seq":11}`+"\n")
					close(lateAckSent)
				}()
			case "w-sync":
				_, _ = io.WriteString(ch, `{"k":"ack","id":"w-sync","seq":10}`+"\n")
			case "w-bad":
				_, _ = io.WriteString(ch, `{"k":"ack","id":"w-bad","seq":0}`+"\n")
			case "w-logged-only":
				_, _ = io.WriteString(ch, `{"k":"err","id":"w-logged-only","msg":"write delivery uncertain (logged only)"}`+"\n")
			case "w-persist-fail":
				_, _ = io.WriteString(ch, `{"k":"err","id":"w-persist-fail","msg":"log written event: no space left on device"}`+"\n")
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
	select {
	case <-dupReceived:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not receive first w-dup")
	}

	_, dupErr := conn.Write(ctx, "r1.1", "w-dup", json.RawMessage(`{"n":2}`), nil)
	require.ErrorIs(t, dupErr, runner.ErrDuplicateWriteID)

	close(releaseFirstAck)
	first := <-firstCh
	require.NoError(t, first.err)
	require.Equal(t, int64(10), first.seq)

	// 2. Deterministic SAME-ID retry after cancellation: cancel w-late only after
	// the server confirms receipt, then even as the late ack arrives, retrying
	// w-late on this attachment MUST fail with ErrWriteOutcomeUnknown (quarantined).
	lateCtx, lateCancel := context.WithCancel(ctx)
	defer lateCancel()
	lateErrCh := make(chan error, 1)
	go func() {
		_, werr := conn.Write(lateCtx, "r1.1", "w-late", json.RawMessage(`{"n":3}`), nil)
		lateErrCh <- werr
	}()
	select {
	case <-lateReceived:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not receive w-late")
	}
	// A synchronous write acquires and releases the send slot, proving w-late
	// has completed handoff and is now waiting for its ack before we cancel.
	syncSeq, syncErr := conn.Write(ctx, "r1.1", "w-sync", json.RawMessage(`{"sync":true}`), nil)
	require.NoError(t, syncErr)
	require.Equal(t, int64(10), syncSeq)

	lateCancel()
	lateErr := <-lateErrCh
	require.ErrorIs(t, lateErr, runner.ErrWriteOutcomeUnknown)
	require.ErrorIs(t, lateErr, context.Canceled)

	close(releaseLateAck)
	<-lateAckSent
	_, retryErr := conn.Write(ctx, "r1.1", "w-late", json.RawMessage(`{"n":3,"different":"intent"}`), nil)
	require.ErrorIs(t, retryErr, runner.ErrWriteOutcomeUnknown, "reusing a timed-out write ID on the same attachment must be quarantined as unknown")

	// 3. Malformed acknowledgement (seq == 0) must be classified as ErrWriteOutcomeUnknown
	// AND atomically quarantined under pendMu so even a racing same-ID retry cannot register.
	_, badErr := conn.Write(ctx, "r1.1", "w-bad", json.RawMessage(`{"n":4}`), nil)
	require.ErrorIs(t, badErr, runner.ErrWriteOutcomeUnknown)
	require.Contains(t, badErr.Error(), "malformed ack")
	_, badRetryErr := conn.Write(ctx, "r1.1", "w-bad", json.RawMessage(`{"n":4,"retry":true}`), nil)
	require.ErrorIs(t, badRetryErr, runner.ErrWriteOutcomeUnknown, "malformed-ack write ID must be atomically quarantined")

	// 4. Runner explicit logged-only and post-stdin persistence failures classify as ErrWriteOutcomeUnknown.
	_, logOnlyErr := conn.Write(ctx, "r1.1", "w-logged-only", json.RawMessage(`{"n":5}`), nil)
	require.ErrorIs(t, logOnlyErr, runner.ErrWriteOutcomeUnknown)

	_, persistErr := conn.Write(ctx, "r1.1", "w-persist-fail", json.RawMessage(`{"n":6}`), nil)
	require.ErrorIs(t, persistErr, runner.ErrWriteOutcomeUnknown)

	// Stream remains healthy for subsequent distinct writes.
	seq, err := conn.Write(ctx, "r1.1", "w-after", json.RawMessage(`{"n":7}`), nil)
	require.NoError(t, err)
	require.Equal(t, int64(12), seq)
}

// TestSSHConnTimedOutStopQuarantinesWireIDFromLaterWrite covers Sol Blocking #1 (22d157f):
// a timed-out Stop withholds its correlated stale-stop reply past the deadline;
// attempting a Write with that exact wire ID before releasing the reply MUST be
// rejected as quarantined (ErrWriteOutcomeUnknown) so the late stale-stop refusal
// can never settle the Write.
func TestSSHConnTimedOutStopQuarantinesWireIDFromLaterWrite(t *testing.T) {
	stopIDCh := make(chan string, 1)
	releaseLateStopReply := make(chan struct{})
	lateStopSent := make(chan struct{})

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_stop_q","state":"running","proc":"r2.1","logId":"l1","procSeq":1}`+"\n")
		sc := bufio.NewScanner(ch)
		for sc.Scan() {
			var hf runner.HubFrame
			if err := json.Unmarshal(sc.Bytes(), &hf); err != nil {
				continue
			}
			switch hf.Kind {
			case "stop":
				stopIDCh <- hf.ID
				go func(id string) {
					<-releaseLateStopReply
					_, _ = fmt.Fprintf(ch, `{"k":"err","id":%q,"proc":"r2.1","msg":%q}`+"\n", id, runner.ErrStaleProcess.Error())
					close(lateStopSent)
				}(hf.ID)
			case "write":
				switch hf.ID {
				case "w-sync":
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-sync","seq":20}`+"\n")
				case "w-clean":
					_, _ = io.WriteString(ch, `{"k":"ack","id":"w-clean","seq":21}`+"\n")
				}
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
	conn, err := client.Attach(ctx, target, "t_stop_q", 0, 1)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	// 1. Cancel Stop only after the server confirms receipt of the Stop frame
	// while withholding the correlated stale-stop refusal.
	stopCtx, stopCancel := context.WithCancel(ctx)
	defer stopCancel()
	stopErrCh := make(chan error, 1)
	go func() {
		stopErrCh <- conn.Stop(stopCtx, "r1.1", false)
	}()

	var stopWireID string
	select {
	case stopWireID = <-stopIDCh:
	case <-time.After(5 * time.Second):
		t.Fatal("server did not receive Stop frame")
	}
	require.NotEmpty(t, stopWireID)

	// Acquire and release the send slot via a quick write so Stop is guaranteed
	// to be waiting for its reply (not still exiting sendLocked) when cancelled.
	syncSeq, syncErr := conn.Write(ctx, "r2.1", "w-sync", json.RawMessage(`{"sync":true}`), nil)
	require.NoError(t, syncErr)
	require.Equal(t, int64(20), syncSeq)

	stopCancel()
	require.ErrorIs(t, <-stopErrCh, context.Canceled)

	// 2. Attempting a Write with that exact cancelled stop wire ID BEFORE releasing
	// the late stop reply must be refused as quarantined (not ErrStaleProcess, not registered).
	_, reuseErr := conn.Write(ctx, "r2.1", stopWireID, json.RawMessage(`{"n":1}`), nil)
	require.ErrorIs(t, reuseErr, runner.ErrWriteOutcomeUnknown)
	require.False(t, errors.Is(reuseErr, runner.ErrStaleProcess), "late stop reply must never settle a write")

	// 3. Releasing the late stale-stop reply drops it quietly; subsequent distinct writes succeed.
	close(releaseLateStopReply)
	<-lateStopSent

	seq, err := conn.Write(ctx, "r2.1", "w-clean", json.RawMessage(`{"n":2}`), nil)
	require.NoError(t, err)
	require.Equal(t, int64(21), seq)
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

// The runner client keeps three answers of a failed runner command apart
// (reviews/release-0.4b-5a7aa16.md): the executable missing or not runnable
// (exit 127 or 126: ErrRunnerMissing), the thread's state uninspectable and
// positively absent (only when papaya-runner itself said so, exit 1). Any
// other failure is none of them. RemoveState runs only the runner's own
// remove subcommand, never a shell removal.
func TestRunnerCommandAnswersStayDistinct(t *testing.T) {
	type answer struct {
		stderr string
		code   uint32
	}
	var mu sync.Mutex
	next := answer{}
	var cmds []string
	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		mu.Lock()
		a := next
		cmds = append(cmds, cmd)
		mu.Unlock()
		_, _ = io.WriteString(ch.Stderr(), a.stderr)
		sendExitStatus(ch, a.code)
	})
	d := harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr})
	pool := sshx.NewPool(d, sshx.Config{UseTailscaleSSH: true, KnownHostsPath: srv.knownHostsFile(t, "devbox-1")})
	t.Cleanup(pool.CloseAll)
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool, RemoteBinPath: "/home/u/.local/bin/papaya-runner"})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	target := runner.Target{Host: "devbox-1", User: "tester"}

	for _, c := range []struct {
		name string
		a    answer
		want error
	}{
		{"missing executable", answer{"/bin/sh: 1: /home/u/.local/bin/papaya-runner: not found\n", 127}, runner.ErrRunnerMissing},
		{"not executable", answer{"/bin/sh: 1: /home/u/.local/bin/papaya-runner: Permission denied\n", 126}, runner.ErrRunnerMissing},
		{"uninspectable", answer{"papaya-runner: runner: thread state could not be inspected: lstat x: permission denied\n", 1}, runner.ErrUninspectable},
		{"absent", answer{"papaya-runner: runner: thread not found\n", 1}, runner.ErrNotFound},
		{"other", answer{"papaya-runner: remove refused: the agent's process group is still running\n", 1}, nil},
		{"absent words, other status", answer{"papaya-runner: runner: thread not found\n", 2}, nil},
	} {
		mu.Lock()
		next = c.a
		mu.Unlock()
		for op, call := range map[string]func() error{
			"stop":   func() error { return client.Stop(ctx, target, "t_one", false) },
			"remove": func() error { return client.RemoveState(ctx, target, "t_one") },
		} {
			err := call()
			require.Errorf(t, err, "%s %s", op, c.name)
			for _, e := range []error{runner.ErrRunnerMissing, runner.ErrUninspectable, runner.ErrNotFound} {
				require.Equalf(t, e == c.want, errors.Is(err, e), "%s %s: %v (is %v?)", op, c.name, err, e)
			}
		}
	}
	mu.Lock()
	defer mu.Unlock()
	for _, cmd := range cmds {
		require.NotContains(t, cmd, "rm ", "a shell removal was run")
		if strings.Contains(cmd, " remove ") {
			require.Contains(t, cmd, "papaya-runner' remove --thread 't_one'")
		}
	}
}
