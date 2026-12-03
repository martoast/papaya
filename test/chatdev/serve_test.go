//go:build linux

// Package chatdev serves the real hub, with chat and attachments on, to a
// browser on this machine, for walking the page against real routes, bytes
// and agent turns. Test-only: it reuses test/chatflow's wiring (chatwire over
// a real sshx pool to test/harness's SSH server with real exec, the real
// papaya-runner, test/fakeagent standing in for claude in synthetic mode) and
// is never linked into a product binary. It is a test, not a main, because
// test/harness needs a *testing.T.
//
// It does nothing unless PAPAYA_CHATDEV_ADDR is set, so `go test ./...` skips
// it. Run it with:
//
//	PAPAYA_CHATDEV_ADDR=127.0.0.1:8094 \
//	PAPAYA_CHATDEV_WEB=/path/to/web/dist \
//	go test ./test/chatdev -run TestServe -timeout 0 -v
//
// Optional: PAPAYA_CHATDEV_RUNNER and PAPAYA_CHATDEV_FAKEAGENT, prebuilt
// papaya-runner and fakeagent binaries (else they are built here with go).
// Every request comes from one simulated tailnet device, a person device of
// the one pilot person, enrolled at start; "Confirm it is you" in the page
// mints its session. It listens on the loopback address given, nothing else.
// Ctrl-C (or the timeout) stops it and removes its state.
package chatdev

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/chatwire"
	"github.com/martoast/papaya/internal/config"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/test/harness"
)

const (
	login   = "robin@example.com" // the pilot's one person (as test/chatflow)
	machine = "workstation"       // the machine the agents run on
	node    = "nPhone"            // the browser's simulated device
)

// tailnet: every request is the person's device; the machine is itself.
type tailnet struct{ hostKey string }

func (tailnet) WhoIs(_ context.Context, remoteAddr string) (*apitype.WhoIsResponse, error) {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return nil, fmt.Errorf("chatdev: no node at %s", host)
	}
	return &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: tailcfg.StableNodeID(node), Name: "phone.tail0000.ts.net."},
		UserProfile: &tailcfg.UserProfile{LoginName: login},
	}, nil
}

func (tailnet) IdentifyHost(_ context.Context, host string) (tsnode.HostIdentity, error) {
	if host != machine {
		return tsnode.HostIdentity{}, fmt.Errorf("chatdev: unknown host %q", host)
	}
	return tsnode.HostIdentity{Tailnet: true, NodeID: "nWorkstation"}, nil
}

func (n tailnet) IdentifyEndpoint(_ context.Context, remoteAddr, hostKey string) (tsnode.HostIdentity, error) {
	if hostKey != n.hostKey {
		return tsnode.HostIdentity{}, fmt.Errorf("chatdev: no node presents %s at %s", hostKey, remoteAddr)
	}
	return tsnode.HostIdentity{Tailnet: true, NodeID: "nWorkstation"}, nil
}

// fakeClaude is the real Claude adapter starting the fake agent (synthetic:
// it answers every turn, and names each image it received with its bytes'
// size and sha256).
type fakeClaude struct {
	claude.Adapter
	bin string
}

func (a fakeClaude) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	spec, err := a.Adapter.LaunchSpec(t, opt)
	if err != nil {
		return spec, err
	}
	if len(spec.Argv) == 0 || spec.Argv[0] != "claude" {
		return spec, fmt.Errorf("chatdev: the adapter's command line does not start claude: %q", spec.Argv)
	}
	spec.Argv = append(append([]string{a.bin}, spec.Argv[1:]...), "--synthetic")
	return spec, nil
}

// binary is a prebuilt one from env, or built from pkg into dir.
func binary(t *testing.T, env, pkg, dir string) string {
	if p := os.Getenv(env); p != "" {
		return p
	}
	out := filepath.Join(dir, filepath.Base(pkg))
	b, err := exec.Command("go", "build", "-o", out, pkg).CombinedOutput()
	require.NoErrorf(t, err, "go build %s: %s", pkg, b)
	return out
}

func TestServe(t *testing.T) {
	addr := os.Getenv("PAPAYA_CHATDEV_ADDR")
	if addr == "" {
		t.Skip("set PAPAYA_CHATDEV_ADDR (a loopback address) to serve the chat dev hub")
	}
	host, _, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	require.Truef(t, net.ParseIP(host) != nil && net.ParseIP(host).IsLoopback(), "chatdev listens on a loopback address only, not %q", addr)
	web := os.Getenv("PAPAYA_CHATDEV_WEB")
	require.NotEmpty(t, web, "set PAPAYA_CHATDEV_WEB to a built web/dist")
	_, err = os.Stat(filepath.Join(web, "index.html"))
	require.NoError(t, err, "PAPAYA_CHATDEV_WEB has no index.html")

	// Under the home folder, not /tmp: papaya-runner starts only an executable
	// whose every folder is the account's (test/chatflow's rule).
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(home, ".chatdev-")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	require.NoError(t, os.Chmod(dir, 0o700))
	state, runnerDir, project, binDir := filepath.Join(dir, "hub"), filepath.Join(dir, "state"), filepath.Join(dir, "work"), filepath.Join(dir, "runners")
	for _, d := range []string{state, runnerDir, project, binDir, filepath.Join(dir, "bin")} {
		require.NoError(t, os.MkdirAll(d, 0o700))
	}
	runnerBin := binary(t, "PAPAYA_CHATDEV_RUNNER", "github.com/martoast/papaya/cmd/papaya-runner", filepath.Join(dir, "bin"))
	fake := binary(t, "PAPAYA_CHATDEV_FAKEAGENT", "github.com/martoast/papaya/test/fakeagent", filepath.Join(dir, "bin"))
	rb, err := os.ReadFile(runnerBin)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(binDir, "papaya-runner-linux-"+runtime.GOARCH), rb, 0o700))

	srv := harness.NewSSHServer(t, harness.AuthNone)
	srv.EnableRealExec()
	pool := sshx.NewPool(harness.NewCountingDialer(map[string]string{machine: srv.Addr}), sshx.Config{UseTailscaleSSH: true, KnownHostsPath: srv.KnownHostsFile(t, machine)})
	t.Cleanup(pool.CloseAll)
	tn := tailnet{hostKey: ssh.FingerprintSHA256(srv.Signer.PublicKey())}

	settings, err := setup.Open(filepath.Join(state, "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Complete = true
		s.Machines = []setup.Machine{{Name: machine, User: "dev"}}
	}))
	auth := tsnode.NewAuth(tn, map[string]bool{login: true}, nil)
	auth.SetMembers(settings.MemberOf)
	term := hub.New(pool, hub.Options{MaxSessions: 8})
	api := httpapi.New(term, auth, nil, os.DirFS(web), httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev", MaxSessions: 8})
	api.EnableSetup(httpapi.SetupDeps{Store: settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	chat, err := chatwire.Open(chatwire.Options{
		StateDir:        state,
		Pilot:           config.ChatPilotSinglePerson,
		RunnerBinDir:    binDir,
		Targets:         pool,
		Identify:        tn,
		Adapter:         fakeClaude{bin: fake},
		RemoteBinPath:   filepath.Join(dir, "bin", "papaya-runner"),
		RemoteStateDir:  runnerDir,
		Backoff:         func(int) time.Duration { return 200 * time.Millisecond },
		AttachmentsOn:   true,
		AgentExecutable: fake,
	})
	require.NoError(t, err)
	require.NoError(t, chat.Start(ctx, api))
	require.NoError(t, settings.SetBootstrapOwner(login))

	ln, err := net.Listen("tcp", addr)
	require.NoError(t, err)
	server := &http.Server{Handler: api.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(ln) }()

	// The browser's device, enrolled as the operator would (chat-enrol-code).
	code, err := setup.IssueProof(settings.ProofPath(), login, setup.ProofTTL, time.Now())
	require.NoError(t, err)
	body, _ := json.Marshal(map[string]string{"label": "chatdev browser", "proof": code})
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+addr+"/api/chat/devices/"+node, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Origin", "http://"+addr)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	_ = resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "enrol the browser's device")

	t.Logf("chatdev: serving http://%s (machine %q, project %s); Ctrl-C stops it", addr, machine, project)
	fmt.Printf("chatdev ready http://%s project=%s\n", addr, project)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop
	shut, done := context.WithTimeout(context.Background(), 5*time.Second)
	defer done()
	_ = server.Shutdown(shut)
	require.NoError(t, chat.Close())
	term.CloseAll("chatdev stopping")
	// No runner or agent outlives it.
	_ = exec.Command("pkill", "-f", strings.TrimSpace(filepath.Join(dir, "bin"))).Run()
}
