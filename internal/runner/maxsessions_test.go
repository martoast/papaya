package runner_test

import (
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

// A server that takes no further session on a connection (sshd past its
// MaxSessions) is named for that; the folder is not blamed.
func TestRefusedSessionIsNotTheFoldersFault(t *testing.T) {
	srv := newFaultSSHServer(t, func(_, _ string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		sendExitStatus(ch, 0)
	})
	srv.onNewSession = func(nc ssh.NewChannel) bool {
		_ = nc.Reject(ssh.ConnectionFailed, "open failed")
		return true
	}
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{"mac": srv.addr}), sshx.Config{UseTailscaleSSH: true, KnownHostsPath: srv.knownHostsFile(t, "mac")})
	t.Cleanup(pool.CloseAll)
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool, ExpectedVersion: "1"})
	require.NoError(t, err)
	conn, release, err := pool.Acquire(context.Background(), "mac", "alex")
	require.NoError(t, err)
	defer release()
	_, err = client.ProbeReadyOn(context.Background(), conn, "claude")
	require.ErrorIs(t, err, runner.ErrSessionRefused)
	require.Contains(t, err.Error(), "MaxSessions")
	require.NotContains(t, err.Error(), "folder")
}

// Twenty chats attached to one machine whose sshd takes ten sessions a
// connection: all of them connect, and a command still gets through.
func TestTwentyChatsOnAServerThatTakesTenSessions(t *testing.T) {
	srv := newFaultSSHServer(t, func(_, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		if strings.Contains(cmd, " attach ") {
			_, _ = io.WriteString(ch, `{"k":"hello","thread":"t","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
			_, _ = io.Copy(io.Discard, ch)
			return
		}
		_, _ = io.WriteString(ch, "501\n")
		sendExitStatus(ch, 0)
	})
	var refused atomic.Int32
	srv.maxSessions = 10
	srv.onRefused = func() { refused.Add(1) }
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{"mac": srv.addr}), sshx.Config{UseTailscaleSSH: true, KnownHostsPath: srv.knownHostsFile(t, "mac")})
	t.Cleanup(pool.CloseAll)
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool})
	require.NoError(t, err)
	target := runner.Target{Host: "mac", User: "alex"}
	for i := 0; i < 20; i++ {
		conn, err := client.Attach(context.Background(), target, "t", 0, 1)
		require.NoErrorf(t, err, "chat %d", i+1)
		t.Cleanup(func() { conn.Close() })
	}
	_, err = client.List(context.Background(), target)
	require.NotErrorIs(t, err, runner.ErrSessionRefused)
	require.Zero(t, refused.Load())
}
