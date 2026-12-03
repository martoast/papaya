package runner_test

import (
	"context"
	"errors"
	"io"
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

// scriptedMachine answers the probes the two *On methods run: the runner's
// version, uname, and id -u, with what the test sets.
type scriptedMachine struct {
	mu      sync.Mutex
	version string // "" means papaya-runner is not installed (exit 127)
	unameS  string
	unameM  string
	uid     string
	home    string // what the home folder lookup prints; "" fails it
	execs   []string
}

func (m *scriptedMachine) handle(_ string, cmd string, ch ssh.Channel, req *ssh.Request) {
	_ = req.Reply(true, nil)
	m.mu.Lock()
	m.execs = append(m.execs, cmd)
	version, s, mach, uid, home := m.version, m.unameS, m.unameM, m.uid, m.home
	m.mu.Unlock()
	switch {
	case strings.HasSuffix(strings.TrimSpace(cmd), " version"):
		if version == "" {
			sendExitStatus(ch, 127)
			return
		}
		_, _ = io.WriteString(ch, `{"version":"`+version+`","os":"linux","arch":"amd64"}`+"\n")
		sendExitStatus(ch, 0)
	case cmd == "uname -s && uname -m":
		_, _ = io.WriteString(ch, s+"\n"+mach+"\n")
		sendExitStatus(ch, 0)
	case cmd == "id -u":
		_, _ = io.WriteString(ch, uid+"\n")
		sendExitStatus(ch, 0)
	case cmd == `sh -c 'cd && pwd -P'`:
		if home == "" {
			_, _ = io.WriteString(ch.Stderr(), "sh: cd: HOME not set\n")
			sendExitStatus(ch, 2)
			return
		}
		_, _ = io.WriteString(ch, home+"\n")
		sendExitStatus(ch, 0)
	default:
		sendExitStatus(ch, 1)
	}
}

func (m *scriptedMachine) commands() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.execs...)
}

// heldConn is one connection to the scripted machine, acquired by the test
// the way the hub's checked dial hands one out.
func heldConn(t *testing.T, m *scriptedMachine) *ssh.Client {
	t.Helper()
	srv := newFaultSSHServer(t, m.handle)
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{"devbox-1": srv.addr}), sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  srv.knownHostsFile(t, "devbox-1"),
	})
	t.Cleanup(pool.CloseAll)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, release, err := pool.Acquire(ctx, "devbox-1", "dev")
	require.NoError(t, err)
	t.Cleanup(release)
	return c
}

// refusingAcquirer fails every acquisition and counts them: the *On methods
// must never use it, since they run on the connection they are given.
type refusingAcquirer struct{ n atomic.Int32 }

func (a *refusingAcquirer) Acquire(context.Context, runner.Target) (*ssh.Client, func(), error) {
	a.n.Add(1)
	return nil, nil, errors.New("refusing acquirer")
}

func (a *refusingAcquirer) AddOnDeath(sshx.DeathFunc) func() { return func() {} }

func TestResolveEffectiveIdentityOnUsesTheGivenConnection(t *testing.T) {
	m := &scriptedMachine{uid: "01000"}
	conn := heldConn(t, m)
	acq := &refusingAcquirer{}
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: acq})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// A verified identity key keeps its case; the uid is normalised.
	id, err := client.ResolveEffectiveIdentityOn(ctx, conn, runner.Target{Host: " node:nAbC ", User: "dev"})
	require.NoError(t, err)
	require.Equal(t, runner.AccountIdentity{Machine: "node:nAbC", UID: "1000"}, id)

	// Fresh every time: nothing is cached.
	m.mu.Lock()
	m.uid = "2000"
	m.mu.Unlock()
	id, err = client.ResolveEffectiveIdentityOn(ctx, conn, runner.Target{Host: "node:nAbC", User: "dev"})
	require.NoError(t, err)
	require.Equal(t, "2000", id.UID)
	require.Equal(t, []string{"id -u", "id -u"}, m.commands())
	require.Zero(t, acq.n.Load(), "no other connection may be acquired")

	// A uid that is not a number is refused.
	m.mu.Lock()
	m.uid = "dev"
	m.mu.Unlock()
	_, err = client.ResolveEffectiveIdentityOn(ctx, conn, runner.Target{Host: "node:nAbC", User: "dev"})
	require.Error(t, err)

	_, err = client.ResolveEffectiveIdentityOn(ctx, nil, runner.Target{Host: "node:nAbC", User: "dev"})
	require.Error(t, err)
}

func TestBinaryAvailableOnSaysWhyNot(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	provider := func(goos, goarch string) ([]byte, error) {
		if goos == "linux" && goarch == "amd64" {
			return []byte("binary"), nil
		}
		return nil, errors.New("no file for " + goos + "/" + goarch)
	}

	t.Run("the right version is there already", func(t *testing.T) {
		m := &scriptedMachine{version: "1.2.3"}
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}, ExpectedVersion: "1.2.3"})
		require.NoError(t, err)
		require.NoError(t, client.BinaryAvailableOn(ctx, heldConn(t, m)))
		require.Len(t, m.commands(), 1, "only the version is probed")
	})
	t.Run("missing, and the hub has one for the platform", func(t *testing.T) {
		m := &scriptedMachine{unameS: "Linux", unameM: "x86_64"}
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}, ExpectedVersion: "1.2.3", BinaryProvider: provider})
		require.NoError(t, err)
		require.NoError(t, client.BinaryAvailableOn(ctx, heldConn(t, m)))
		for _, c := range m.commands() {
			require.NotContains(t, c, "mktemp", "nothing is uploaded")
		}
	})
	t.Run("outdated, and the hub has none for the platform", func(t *testing.T) {
		m := &scriptedMachine{version: "0.9.0", unameS: "Linux", unameM: "aarch64"}
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}, ExpectedVersion: "1.2.3", BinaryProvider: provider})
		require.NoError(t, err)
		err = client.BinaryAvailableOn(ctx, heldConn(t, m))
		require.ErrorContains(t, err, "no papaya-runner for linux/arm64")
		require.ErrorContains(t, err, "no file for linux/arm64")
	})
	t.Run("an unsupported platform", func(t *testing.T) {
		m := &scriptedMachine{unameS: "Linux", unameM: "riscv64"}
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}, BinaryProvider: provider})
		require.NoError(t, err)
		require.ErrorContains(t, client.BinaryAvailableOn(ctx, heldConn(t, m)), `unsupported remote arch "riscv64"`)
	})
	t.Run("no binaries at all", func(t *testing.T) {
		m := &scriptedMachine{unameS: "Linux", unameM: "x86_64"}
		client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: &refusingAcquirer{}})
		require.NoError(t, err)
		require.ErrorContains(t, client.BinaryAvailableOn(ctx, heldConn(t, m)), "no runner binaries")
	})
}

func TestHomeDirOnUsesTheGivenConnection(t *testing.T) {
	m := &scriptedMachine{home: "/home/dev"}
	conn := heldConn(t, m)
	acq := &refusingAcquirer{}
	client, err := runner.NewSSHClient(runner.SSHClientConfig{Acquirer: acq})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	home, err := client.HomeDirOn(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, "/home/dev", home)
	require.Equal(t, []string{`sh -c 'cd && pwd -P'`}, m.commands())
	require.Zero(t, acq.n.Load(), "no other connection may be acquired")

	m.mu.Lock()
	m.home = ""
	m.mu.Unlock()
	_, err = client.HomeDirOn(ctx, conn)
	require.ErrorContains(t, err, "HOME not set")

	_, err = client.HomeDirOn(ctx, nil)
	require.Error(t, err)
}
