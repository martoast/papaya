package sshx_test

import (
	"bufio"
	"bytes"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

func TestOpenExecSeparateStdoutStderr(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `printf 'hello-out\n'; printf 'hello-err\n' >&2`)
	require.NoError(t, err)
	defer ex.Close()

	var outBytes, errBytes []byte
	var outErr, errErr error
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		outBytes, outErr = io.ReadAll(ex.Stdout())
	}()
	go func() {
		defer wg.Done()
		errBytes, errErr = io.ReadAll(ex.Stderr())
	}()
	wg.Wait()

	require.NoError(t, outErr)
	require.NoError(t, errErr)
	require.NoError(t, ex.Wait())
	require.Equal(t, "hello-out\n", string(outBytes))
	require.Equal(t, "hello-err\n", string(errBytes))
}

func TestOpenExecBidirectionalStream(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `while IFS= read -r line; do printf 'echo:%s\n' "$line"; done`)
	require.NoError(t, err)
	defer ex.Close()

	r := bufio.NewReader(ex.Stdout())

	_, err = ex.Write([]byte("one\n"))
	require.NoError(t, err)
	line, err := r.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "echo:one\n", line)

	_, err = ex.Write([]byte("two\n"))
	require.NoError(t, err)
	line, err = r.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "echo:two\n", line)

	require.NoError(t, ex.CloseStdin())
	require.NoError(t, ex.Wait())
}

func TestOpenExecNonZeroExit(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `exit 7`)
	require.NoError(t, err)
	defer ex.Close()

	err = ex.Wait()
	require.Error(t, err)
	var exitErr *ssh.ExitError
	require.ErrorAs(t, err, &exitErr)
	require.Equal(t, 7, exitErr.ExitStatus())
}

// TestOpenExecStalledWriteCloseDoesNotBlockOrBreakClient proves that a stalled
// stdin write (remote never reads, filling the SSH channel window) does not
// block Close(), both return promptly, and another channel on the same pooled
// client still works afterwards.
func TestOpenExecStalledWriteCloseDoesNotBlockOrBreakClient(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, d := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `sleep 60`)
	require.NoError(t, err)

	require.Eventually(t, func() bool { return srv.RealExecActive() == 1 }, 5*time.Second, 10*time.Millisecond)

	// Write a large payload (8 MB, exceeding SSH's 2 MB channel window) to a
	// remote command that never reads stdin, forcing Write to block.
	big := bytes.Repeat([]byte("x"), 8<<20)
	writeStarted := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		close(writeStarted)
		_, werr := ex.Write(big)
		writeDone <- werr
	}()
	<-writeStarted
	time.Sleep(50 * time.Millisecond)

	closeDone := make(chan error, 1)
	go func() { closeDone <- ex.Close() }()

	select {
	case <-closeDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Close blocked on stalled Write")
	}
	select {
	case werr := <-writeDone:
		require.Error(t, werr, "stalled Write must return an error after Close")
	case <-time.After(5 * time.Second):
		t.Fatal("stalled Write did not unblock after Close")
	}

	select {
	case <-srv.RealExecExited():
	case <-time.After(5 * time.Second):
		t.Fatal("remote child process did not exit after Close")
	}
	require.Equal(t, int32(0), srv.RealExecActive())

	// Another channel on the exact same pooled client must still work.
	ex2, err := sshx.OpenExec(c, `printf 'still-healthy\n'`)
	require.NoError(t, err)
	defer ex2.Close()
	out, err := io.ReadAll(ex2.Stdout())
	require.NoError(t, err)
	require.NoError(t, ex2.Wait())
	require.Equal(t, "still-healthy\n", string(out))
	require.Equal(t, int32(1), d.Dials.Load(), "must still be using the single pooled connection")
}

// TestOpenExecCloseKillsRemoteProcess independently verifies channel close
// tears down the fixture's local child process.
func TestOpenExecCloseKillsRemoteProcess(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `sleep 60`)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return srv.RealExecActive() == 1 }, 5*time.Second, 10*time.Millisecond)

	require.NoError(t, ex.Close())

	waitDone := make(chan error, 1)
	go func() { waitDone <- ex.Wait() }()
	select {
	case <-waitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after Close")
	}

	select {
	case <-srv.RealExecExited():
	case <-time.After(5 * time.Second):
		t.Fatal("remote child process did not exit after channel Close")
	}
	require.Equal(t, int32(0), srv.RealExecActive())
}

// TestOpenExecTransportLossKillsRemoteProcess independently verifies transport
// loss unblocks Wait, fires Pool death listeners, and tears down the remote child.
func TestOpenExecTransportLossKillsRemoteProcess(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	deaths := make(chan *ssh.Client, 2)
	p.AddOnDeath(func(_, _ string, c *ssh.Client, _ error) { deaths <- c })

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	ex, err := sshx.OpenExec(c, `sleep 60`)
	require.NoError(t, err)
	defer ex.Close()
	require.Eventually(t, func() bool { return srv.RealExecActive() == 1 }, 5*time.Second, 10*time.Millisecond)

	waitDone := make(chan error, 1)
	go func() { waitDone <- ex.Wait() }()

	srv.DropAllConns()

	select {
	case err := <-waitDone:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after transport loss")
	}
	select {
	case dead := <-deaths:
		require.Same(t, ex.Client(), dead)
	case <-time.After(10 * time.Second):
		t.Fatal("AddOnDeath did not fire")
	}
	select {
	case <-srv.RealExecExited():
	case <-time.After(5 * time.Second):
		t.Fatal("remote child process did not exit after transport loss")
	}
	require.Equal(t, int32(0), srv.RealExecActive())
}

// lockedBuffer is a thread-safe sink for PTY output in mixed PTY+exec tests.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestMixedPTYAndExecSharedConnection proves a terminal PTY and a chat exec
// channel share one pooled SSH connection, closing only exec leaves the PTY
// working, and dropping the shared connection closes the PTY and notifies both
// OnDeath (terminals) and AddOnDeath (chat).
func TestMixedPTYAndExecSharedConnection(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, d := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	termDeath := make(chan *ssh.Client, 1)
	chatDeath := make(chan *ssh.Client, 1)
	p.OnDeath = func(_, _ string, c *ssh.Client, _ error) { termDeath <- c }
	p.AddOnDeath(func(_, _ string, c *ssh.Client, _ error) { chatDeath <- c })

	c1, rel1, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer rel1()

	c2, rel2, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer rel2()
	require.Same(t, c1, c2)
	require.Equal(t, int32(1), d.Dials.Load(), "PTY and exec must share one SSH connection")

	var ptySink lockedBuffer
	pty, err := sshx.OpenPTY(c1, 80, 24, &ptySink, "")
	require.NoError(t, err)
	defer pty.Close()

	ex, err := sshx.OpenExec(c2, `sleep 60`)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return srv.RealExecActive() == 1 }, 5*time.Second, 10*time.Millisecond)

	// Closing only the exec channel must leave the PTY operational.
	require.NoError(t, ex.Close())
	select {
	case <-srv.RealExecExited():
	case <-time.After(5 * time.Second):
		t.Fatal("exec child did not exit")
	}

	_, err = pty.Write([]byte("echo pty-still-works\n"))
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return strings.Contains(ptySink.String(), "pty-still-works")
	}, 5*time.Second, 20*time.Millisecond, "PTY must keep working after closing exec")

	// Dropping the shared connection closes the PTY and notifies both listeners.
	ptyDone := make(chan error, 1)
	go func() { ptyDone <- pty.Wait() }()

	srv.DropAllConns()

	select {
	case <-ptyDone:
	case <-time.After(10 * time.Second):
		t.Fatal("PTY did not close after shared connection dropped")
	}
	select {
	case dead := <-termDeath:
		require.Same(t, c1, dead)
	case <-time.After(10 * time.Second):
		t.Fatal("OnDeath did not fire for terminals")
	}
	select {
	case dead := <-chatDeath:
		require.Same(t, c2, dead)
	case <-time.After(10 * time.Second):
		t.Fatal("AddOnDeath did not fire for chat")
	}
}
