package sshx_test

import (
	"bufio"
	"io"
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

func TestOpenExecCloseAndConnectionDeath(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))

	deaths := make(chan *ssh.Client, 2)
	p.AddOnDeath(func(_, _ string, c *ssh.Client, _ error) { deaths <- c })

	c, release, err := p.Acquire(testCtx(t), "devbox-1", "tester")
	require.NoError(t, err)
	defer release()

	// Close terminates a blocked command promptly.
	ex1, err := sshx.OpenExec(c, `sleep 60`)
	require.NoError(t, err)
	require.NoError(t, ex1.Close())
	done1 := make(chan error, 1)
	go func() { done1 <- ex1.Wait() }()
	select {
	case <-done1:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after Close")
	}

	// Connection death unblocks an active exec and notifies Pool listeners with the matching client.
	ex2, err := sshx.OpenExec(c, `sleep 60`)
	require.NoError(t, err)
	defer ex2.Close()

	done2 := make(chan error, 1)
	go func() { done2 <- ex2.Wait() }()

	srv.DropAllConns()

	select {
	case err := <-done2:
		require.Error(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("Wait did not return after connection drop")
	}

	select {
	case dead := <-deaths:
		require.Same(t, ex2.Client(), dead)
	case <-time.After(10 * time.Second):
		t.Fatal("AddOnDeath did not fire")
	}
}
