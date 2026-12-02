package sshx_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/test/harness"
)

// A verified acquisition runs its verifier on the connection being
// established, with the address it reached and the key it presented, before
// the connection is handed out; it is pooled apart from ordinary ones.
func TestAVerifiedConnectionIsCheckedBeforeUse(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	p, d := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))
	ctx := testCtx(t)

	var calls atomic.Int32
	var sawKey, sawRemote atomic.Value
	verify := func(_ context.Context, remote net.Addr, key ssh.PublicKey) error {
		calls.Add(1)
		sawRemote.Store(remote.String())
		sawKey.Store(ssh.FingerprintSHA256(key))
		return nil
	}
	c, release, err := p.AcquireVerified(ctx, "devbox-1", "tester", "node:n1", verify)
	require.NoError(t, err)
	require.NotNil(t, c)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, srv.Addr, sawRemote.Load(), "the address the connection reached")
	require.Equal(t, ssh.FingerprintSHA256(srv.Signer.PublicKey()), sawKey.Load(), "the key the server presented on it")

	// The same identity reuses the checked connection; an ordinary acquire
	// never gets it, and a verified one never gets an ordinary connection.
	_, release2, err := p.AcquireVerified(ctx, "devbox-1", "tester", "node:n1", verify)
	require.NoError(t, err)
	require.Equal(t, int32(1), calls.Load())
	_, release3, err := p.Acquire(ctx, "devbox-1", "tester")
	require.NoError(t, err)
	require.Equal(t, int32(2), d.Dials.Load(), "an ordinary connection is its own")
	require.Equal(t, 2, p.Len())
	release()
	release2()
	release3()
	require.Equal(t, 0, p.Len())
}

// A refusal closes the connection before it is returned, and is typed.
func TestARefusedEndpointIsClosedAndTyped(t *testing.T) {
	srv := harness.NewSSHServer(t, harness.AuthNone)
	p, _ := newTestPool(t, map[string]string{"devbox-1": srv.Addr}, srv.KnownHostsFile(t, "devbox-1"))
	reason := errors.New("another node answers there")
	c, release, err := p.AcquireVerified(testCtx(t), "devbox-1", "tester", "node:n1", func(context.Context, net.Addr, ssh.PublicKey) error {
		return reason
	})
	require.Nil(t, c)
	require.Nil(t, release)
	var refused *sshx.EndpointRefusedError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "devbox-1", refused.Host)
	require.Equal(t, srv.Addr, refused.Remote)
	require.ErrorIs(t, err, reason)
	require.Equal(t, 0, p.Len(), "nothing refused stays pooled")

	_, _, err = p.AcquireVerified(testCtx(t), "devbox-1", "tester", "", nil)
	require.Error(t, err, "a verified acquisition needs its verifier")
}
