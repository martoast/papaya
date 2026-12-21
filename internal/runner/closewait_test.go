package runner_test

import (
	"context"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

// freezingProxy forwards TCP to addr until frozen; then nothing more goes
// either way and nothing is closed: a connection that died without a reset.
type freezingProxy struct {
	ln     net.Listener
	frozen atomic.Bool
}

func newFreezingProxy(t *testing.T, addr string) *freezingProxy {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &freezingProxy{ln: ln}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			up, err := net.Dial("tcp", addr)
			if err != nil {
				c.Close()
				continue
			}
			t.Cleanup(func() { c.Close(); up.Close() })
			go p.pipe(up, c)
			go p.pipe(c, up)
		}
	}()
	return p
}

func (p *freezingProxy) pipe(dst, src net.Conn) {
	buf := make([]byte, 32<<10)
	for {
		n, err := src.Read(buf)
		if p.frozen.Load() {
			return // drop it, and stop reading: the peer hears nothing more
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			if err != io.EOF {
				return
			}
			return
		}
	}
}

// A runner whose connection went silent (no reset) must not hold Close: the
// thread's actor waits on it, and every command of the chat with it.
func TestSSHConnCloseReturnsWhenTheConnectionWentSilent(t *testing.T) {
	old := runner.CloseWait
	runner.CloseWait = 300 * time.Millisecond
	t.Cleanup(func() { runner.CloseWait = old })

	srv := newFaultSSHServer(t, func(user, cmd string, ch ssh.Channel, req *ssh.Request) {
		_ = req.Reply(true, nil)
		_, _ = io.WriteString(ch, `{"k":"hello","thread":"t_frozen","state":"running","proc":"r1.1","logId":"l1","procSeq":1}`+"\n")
		select {} // never answers again
	})
	proxy := newFreezingProxy(t, srv.addr)
	d := harness.NewCountingDialer(map[string]string{"devbox-1": proxy.ln.Addr().String()})
	pool := sshx.NewPool(d, sshx.Config{UseTailscaleSSH: true, KnownHostsPath: srv.knownHostsFile(t, "devbox-1")})
	t.Cleanup(pool.CloseAll)
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Pool: pool, RemoteBinPath: "/usr/local/bin/papaya-runner", WriteTimeout: 2 * time.Second})
	require.NoError(t, err)

	conn, err := client.Attach(context.Background(), runner.Target{Host: "devbox-1", User: "tester"}, "t_frozen", 0, 1)
	require.NoError(t, err)
	proxy.frozen.Store(true)

	done := make(chan error, 1)
	go func() { done <- conn.Close() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Close() hung on a connection that went silent")
	}
}
