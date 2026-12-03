package test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"tailscale.com/client/tailscale/apitype"
	"tailscale.com/tailcfg"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/threads/memstore"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/test/harness"
)

// waitShellExec waits until srv.Execs()[startIdx:] contains a shell-launch
// exec (carrying papaya_dir=) and returns it. This ignores unrelated snapshot
// execs (tmux capture-pane) that a WebSocket attach may issue concurrently.
func waitShellExec(t *testing.T, srv *harness.SSHServer, startIdx int) string {
	t.Helper()
	var found string
	require.Eventually(t, func() bool {
		execs := srv.Execs()
		for i := startIdx; i < len(execs); i++ {
			if strings.Contains(execs[i], "papaya_dir=") {
				found = execs[i]
				return true
			}
		}
		return false
	}, 5*time.Second, 20*time.Millisecond)
	return found
}

// runCapturedSSHCommand executes the exact command string captured by the fake
// SSH server inside a real POSIX sh, with stubbed tmux and SHELL so we can
// verify working directory, tmux arguments, fallback notices, and non-injection.
func runCapturedSSHCommand(t *testing.T, cmd, home string, withTmux bool) (string, error) {
	t.Helper()

	binDir := t.TempDir()
	fakeShell := filepath.Join(binDir, "fake-shell")
	require.NoError(t, os.WriteFile(fakeShell, []byte("#!/bin/sh\necho SHELL_PWD=$(pwd)\n"), 0o755))
	fakeTmux := filepath.Join(binDir, "tmux")
	require.NoError(t, os.WriteFile(fakeTmux, []byte("#!/bin/sh\n[ \"$1\" = set ] && exit 0\necho TMUX_PWD=$(pwd)\necho TMUX_ARGS=$*\n"), 0o755))

	pathEnv := "/usr/bin:/bin"
	if withTmux {
		pathEnv = binDir + ":" + pathEnv
	}
	c := exec.Command("sh", "-c", cmd)
	c.Env = []string{
		"HOME=" + home,
		"SHELL=" + fakeShell,
		"PATH=" + pathEnv,
	}
	out, err := c.CombinedOutput()
	return string(out), err
}

func TestTerminalSessionStartsInCwd(t *testing.T) {
	for _, withTmux := range []bool{false, true} {
		name := "plain"
		if withTmux {
			name = "tmux"
		}
		t.Run(name, func(t *testing.T) {
			st, srv := newStack(t, harness.StackOptions{Tmux: withTmux})
			c := st.Client(alice)

			home := t.TempDir()
			dir := filepath.Join(t.TempDir(), "work dir")
			require.NoError(t, os.MkdirAll(dir, 0o755))

			resp, body := c.CreateSessionBody(map[string]any{
				"host": "devbox-1",
				"name": "cwd-term",
				"cols": 80,
				"rows": 24,
				"cwd":  dir,
			})
			require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

			var created harness.Session
			require.NoError(t, json.Unmarshal(body, &created))
			require.Equal(t, dir, created.Cwd)

			ws := c.DialWS(created.ID)
			ws.WaitForState("connected", 10*time.Second)

			listed := c.ListSessions()
			require.Len(t, listed, 1)
			require.Equal(t, dir, listed[0].Cwd)

			cmd := waitShellExec(t, srv, 0)
			out, err := runCapturedSSHCommand(t, cmd, home, withTmux)
			require.NoError(t, err, out)
			require.NotContains(t, out, "folder not found")
			if withTmux {
				require.Contains(t, out, "TMUX_PWD="+dir)
				require.Contains(t, out, "-c "+dir)
			} else {
				require.Contains(t, out, "SHELL_PWD="+dir)
			}
		})
	}
}

func TestTerminalSessionMissingCwdFallsBackToHomeWithNotice(t *testing.T) {
	for _, withTmux := range []bool{false, true} {
		name := "plain"
		if withTmux {
			name = "tmux"
		}
		t.Run(name, func(t *testing.T) {
			st, srv := newStack(t, harness.StackOptions{Tmux: withTmux})
			c := st.Client(alice)

			home := t.TempDir()
			missing := filepath.Join(t.TempDir(), "does-not-exist")

			resp, body := c.CreateSessionBody(map[string]any{
				"host": "devbox-1",
				"cwd":  missing,
				"cols": 80,
				"rows": 24,
			})
			require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

			var created harness.Session
			require.NoError(t, json.Unmarshal(body, &created))

			ws := c.DialWS(created.ID)
			ws.WaitForState("connected", 10*time.Second)

			cmd := waitShellExec(t, srv, 0)
			out, err := runCapturedSSHCommand(t, cmd, home, withTmux)
			require.NoError(t, err, out)
			require.Contains(t, out, "folder not found")
			require.Contains(t, out, "starting in home")
			if withTmux {
				require.Contains(t, out, "TMUX_PWD="+home)
				require.Contains(t, out, "-c "+home)
			} else {
				require.Contains(t, out, "SHELL_PWD="+home)
			}
		})
	}
}

func TestTerminalSessionHostileCwdCannotInject(t *testing.T) {
	st, srv := newStack(t, harness.StackOptions{Tmux: true})
	c := st.Client(alice)

	// Invalid paths (relative, control characters including newlines, too long)
	// are rejected at the HTTP boundary before anything reaches SSH.
	invalid := []string{
		"relative/dir",
		"../etc",
		"/tmp/ok\ntouch /tmp/pwned",
		"/tmp/ok\rid",
		"/tmp/ok\x00id",
		"/tmp/ok\tid",
		"/tmp/ok\x1bid",
		"/" + strings.Repeat("a", sshx.MaxCwdLen),
	}
	for _, bad := range invalid {
		resp, _ := c.CreateSessionBody(map[string]any{
			"host": "devbox-1",
			"cwd":  bad,
			"cols": 80,
			"rows": 24,
		})
		require.Equalf(t, http.StatusBadRequest, resp.StatusCode, "expected 400 for cwd %q", bad)
	}
	require.Empty(t, srv.Execs(), "rejected cwd values must never reach SSH")

	// Hostile paths with shell metacharacters (quotes, semicolons, $(), backticks)
	// are safely quoted and passed as arguments, never executed.
	home := t.TempDir()
	sentinel := filepath.Join(t.TempDir(), "pwned")
	hostile := []string{
		"/tmp/'; touch " + sentinel + "; '",
		"/tmp/$(touch " + sentinel + ")",
		"/tmp/`touch " + sentinel + "`",
		"/tmp/a;touch " + sentinel,
	}
	for _, hpath := range hostile {
		before := len(srv.Execs())
		resp, body := c.CreateSessionBody(map[string]any{
			"host": "devbox-1",
			"cwd":  hpath,
			"cols": 80,
			"rows": 24,
		})
		require.Equalf(t, http.StatusCreated, resp.StatusCode, "body: %s", body)

		var created harness.Session
		require.NoError(t, json.Unmarshal(body, &created))
		ws := c.DialWS(created.ID)
		ws.WaitForState("connected", 10*time.Second)

		cmd := waitShellExec(t, srv, before)
		out, err := runCapturedSSHCommand(t, cmd, home, true)
		require.NoError(t, err, out)
		require.NoFileExists(t, sentinel, "hostile path %q must not execute a command", hpath)
		require.Contains(t, out, "TMUX_PWD="+home)
		require.Contains(t, out, "folder not found")
	}
}

func TestTerminalSessionWithoutCwdOrThreadUnchanged(t *testing.T) {
	st, srv := newStack(t, harness.StackOptions{Tmux: false})
	c := st.Client(alice)

	resp, body := c.CreateSessionBody(map[string]any{
		"host": "devbox-1",
		"cols": 80,
		"rows": 24,
	})
	require.Equal(t, http.StatusCreated, resp.StatusCode)
	require.NotContains(t, string(body), `"thread"`, "thread must be omitted when not provided")
	require.NotContains(t, string(body), `"cwd"`, "cwd must be omitted when not provided")

	var created harness.Session
	require.NoError(t, json.Unmarshal(body, &created))
	ws := c.DialWS(created.ID)
	ws.WaitForState("connected", 10*time.Second)

	require.Empty(t, srv.Execs(), "plain session without cwd or tmux must use login shell")
}

// --- {thread: <id>} alone resolves machine, account and cwd from the thread ---

type stubWhoIs struct {
	login, node string
}

func (w stubWhoIs) WhoIs(context.Context, string) (*apitype.WhoIsResponse, error) {
	return &apitype.WhoIsResponse{
		Node:        &tailcfg.Node{StableID: tailcfg.StableNodeID(w.node)},
		UserProfile: &tailcfg.UserProfile{LoginName: w.login},
	}, nil
}

type stubIdentifier struct {
	mu     sync.Mutex
	byHost map[string]tsnode.HostIdentity
	byAddr map[string]string // remoteAddr -> host name
}

func (s *stubIdentifier) IdentifyHost(_ context.Context, host string) (tsnode.HostIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.byHost[strings.ToLower(strings.TrimSuffix(host, "."))]; ok {
		return id, nil
	}
	return tsnode.HostIdentity{}, os.ErrNotExist
}

func (s *stubIdentifier) IdentifyEndpoint(ctx context.Context, remoteAddr, _ string) (tsnode.HostIdentity, error) {
	s.mu.Lock()
	host, ok := s.byAddr[remoteAddr]
	s.mu.Unlock()
	if ok {
		return s.IdentifyHost(ctx, host)
	}
	h, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return tsnode.HostIdentity{}, err
	}
	return s.IdentifyHost(ctx, h)
}

type poolTargetDialer struct {
	pool *sshx.Pool
	mu   sync.Mutex
	// onAcquire, if set, runs once on the next AcquireVerified call and clears itself.
	onAcquire func(host, user, id string)
}

func (d *poolTargetDialer) AcquireVerified(ctx context.Context, host, user, id string, verify sshx.ConnVerifier) (*ssh.Client, func(), error) {
	client, release, err := d.pool.AcquireVerified(ctx, host, user, id, verify)
	d.mu.Lock()
	fn := d.onAcquire
	d.onAcquire = nil
	d.mu.Unlock()
	if fn != nil {
		fn(host, user, id)
	}
	return client, release, err
}

type stubAccountResolver struct {
	mu        sync.Mutex
	override  map[string]string // user -> uid
	onResolve func(conn *httpapi.TargetConn)
}

func (a *stubAccountResolver) EffectiveUser(_ context.Context, conn *httpapi.TargetConn) (string, error) {
	a.mu.Lock()
	uid, ok := a.override[conn.User]
	fn := a.onResolve
	a.onResolve = nil
	a.mu.Unlock()
	if fn != nil {
		fn(conn)
	}
	if ok {
		return uid, nil
	}
	return "uid-" + conn.User, nil
}

// HomeDir is the account's home folder (httpapi.AccountResolver); these
// tests always give a thread its folder.
func (a *stubAccountResolver) HomeDir(_ context.Context, conn *httpapi.TargetConn) (string, error) {
	return "/home/" + conn.User, nil
}

type noopRunners struct{}

func (noopRunners) EnsureBinary(context.Context, runner.Target) (string, error) { return "fake", nil }
func (noopRunners) Start(context.Context, runner.Target, runner.Spec) error     { return nil }
func (noopRunners) Attach(context.Context, runner.Target, string, int64, int64) (runner.Conn, error) {
	return nil, runner.ErrNotFound
}
func (noopRunners) List(context.Context, runner.Target) ([]runner.ThreadInfo, error) { return nil, nil }
func (noopRunners) Stop(context.Context, runner.Target, string, bool) error          { return nil }
func (noopRunners) RemoveState(context.Context, runner.Target, string) error         { return nil }

// The linked terminal with the test override on (PAPAYA_CHAT_LINKED_TERMINAL):
// the route's checks, unchanged.
func TestTerminalSessionFromThreadAlone(t *testing.T) { terminalSessionFromThread(t, true) }

// The linked terminal is off in this release (httpapi pilotLinkedTerminal):
// every {thread} request is refused with 403 linked_terminal_off before
// anything else, with zero remote exec; an ordinary terminal, with a folder,
// opens as before on the same hub with chat on.
func TestLinkedTerminalIsOffInThisRelease(t *testing.T) { terminalSessionFromThread(t, false) }

func terminalSessionFromThread(t *testing.T, linked bool) {
	const rootLogin = "root@example.com"

	boxSSH := harness.NewSSHServer(t, harness.AuthNone)
	plainSSH := harness.NewSSHServer(t, harness.AuthNone)
	kh := filepath.Join(t.TempDir(), "known_hosts")
	khContent := "box " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(boxSSH.Signer.PublicKey()))) + "\n" +
		"plainbox " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(plainSSH.Signer.PublicKey()))) + "\n"
	require.NoError(t, os.WriteFile(kh, []byte(khContent), 0o600))

	dialer := harness.NewCountingDialer(map[string]string{
		"box":      boxSSH.Addr,
		"plainbox": plainSSH.Addr,
	})
	pool := sshx.NewPool(dialer, sshx.Config{
		UseTailscaleSSH: true,
		KnownHostsPath:  kh,
	})
	t.Cleanup(pool.CloseAll)

	h := hub.New(pool, hub.Options{Tmux: true, UploadDir: t.TempDir()})
	t.Cleanup(func() { h.CloseAll("test done") })

	settings, err := setup.Open(filepath.Join(t.TempDir(), "settings.json"))
	require.NoError(t, err)
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Machines = []setup.Machine{
			{Name: "box", User: "dev", Ready: true},
			{Name: "plainbox", User: "ops", Ready: true},
		}
		// The single-person pilot allows chat on no machine of several until
		// the operator selects them (chat-wire-r5 part D).
		s.ChatMachines, s.ChatMachinesChosen = []string{"box", "plainbox"}, true
	}))

	ids := &stubIdentifier{
		byHost: map[string]tsnode.HostIdentity{
			"box":      {Tailnet: true, NodeID: "nBox", Address: "100.64.0.10"},
			"plainbox": {Tailnet: false, Address: "192.0.2.20:22", HostKey: ssh.FingerprintSHA256(plainSSH.Signer.PublicKey())},
		},
		byAddr: map[string]string{
			boxSSH.Addr:   "box",
			plainSSH.Addr: "plainbox",
		},
	}

	st := memstore.New()
	var chat *httpapi.Chat
	mgr := threads.New(threads.Config{
		Store:      st,
		Runners:    noopRunners{},
		Adapters:   map[string]agent.Adapter{agent.KindClaude: claude.Adapter{}},
		Visible:    func(c agent.Caller, th agent.Thread) bool { return chat.Visible(c, th) },
		CommitGate: func(ctx context.Context) (func(), bool) { return chat.CommitGate(ctx) },
	})
	t.Cleanup(mgr.Close)

	targets := &poolTargetDialer{pool: pool}
	accounts := &stubAccountResolver{override: map[string]string{}}
	chat = httpapi.NewChat(httpapi.ChatOptions{
		Store:    st,
		Manager:  mgr,
		Threads:  httpapi.NewThreadService(mgr),
		StateDir: t.TempDir(),
		Identify: ids,
		Targets:  targets,
		Accounts: accounts,
		// Off by default in this release; on only for this test's
		// override case.
		LinkedTerminal: linked,
	})
	t.Cleanup(func() { _ = chat.Close() })

	admins := map[string]bool{rootLogin: true}
	auth := tsnode.NewAuth(stubWhoIs{login: rootLogin, node: "nRootPhone"}, admins, nil)
	api := httpapi.New(h, auth, nil, nil, httpapi.Options{
		Hostname:       "papaya",
		DefaultSSHUser: "dev",
	})
	api.EnableSetup(httpapi.SetupDeps{Store: settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	api.EnableChat(chat)
	srvRoot := httptest.NewServer(api.Handler())
	t.Cleanup(srvRoot.Close)

	postJSON := func(srv *httptest.Server, path string, payload any) (int, []byte) {
		t.Helper()
		b, err := json.Marshal(payload)
		require.NoError(t, err)
		req, err := http.NewRequest(http.MethodPost, srv.URL+path, bytes.NewReader(b))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", srv.URL)
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}
	getJSON := func(srv *httptest.Server, path string) (int, []byte) {
		t.Helper()
		resp, err := srv.Client().Get(srv.URL + path)
		require.NoError(t, err)
		defer resp.Body.Close()
		out, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, out
	}

	// Create two threads: one on tailnet-verified "box" (node:nBox),
	// and one on plain-SSH-verified "plainbox" (ssh:<key>@<addr>).
	boxDir := filepath.Join(t.TempDir(), "box-repo")
	plainDir := filepath.Join(t.TempDir(), "plain-repo")
	require.NoError(t, os.MkdirAll(boxDir, 0o755))
	require.NoError(t, os.MkdirAll(plainDir, 0o755))

	code, body := postJSON(srvRoot, "/api/threads", map[string]any{
		"machine": "box",
		"cwd":     boxDir,
		"agent":   agent.KindClaude,
	})
	require.Equalf(t, http.StatusCreated, code, "create box thread: %s", body)
	var boxThread agent.Thread
	require.NoError(t, json.Unmarshal(body, &boxThread))
	require.True(t, strings.HasPrefix(boxThread.Machine, "node:"), "expected verified node target, got %q", boxThread.Machine)

	code, body = postJSON(srvRoot, "/api/threads", map[string]any{
		"machine": "plainbox",
		"cwd":     plainDir,
		"agent":   agent.KindClaude,
	})
	require.Equalf(t, http.StatusCreated, code, "create plainbox thread: %s", body)
	var plainThread agent.Thread
	require.NoError(t, json.Unmarshal(body, &plainThread))
	require.True(t, strings.HasPrefix(plainThread.Machine, "ssh:"), "expected verified ssh target, got %q", plainThread.Machine)

	if !linked {
		boxExecs, plainExecs := len(boxSSH.Execs()), len(plainSSH.Execs())
		for _, payload := range []map[string]any{
			{"thread": boxThread.ID},
			{"thread": plainThread.ID},
			{"thread": "thr_does_not_exist"},
			{"thread": boxThread.ID, "host": "box"},
		} {
			code, body = postJSON(srvRoot, "/api/sessions", payload)
			require.Equalf(t, http.StatusForbidden, code, "%v: %s", payload, body)
			var refusal map[string]string
			require.NoError(t, json.Unmarshal(body, &refusal))
			require.Equal(t, "linked_terminal_off", refusal["code"], "%s", body)
		}
		require.Equal(t, boxExecs, len(boxSSH.Execs()), "a refused linked terminal reached the machine")
		require.Equal(t, plainExecs, len(plainSSH.Execs()), "a refused linked terminal reached the machine")
		code, body = getJSON(srvRoot, "/api/sessions")
		require.Equal(t, http.StatusOK, code)
		require.JSONEq(t, "[]", string(body), "a refused linked terminal left a session")

		// An ordinary terminal, with its folder, is untouched.
		code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"host": "box", "user": "dev", "cwd": boxDir})
		require.Equalf(t, http.StatusCreated, code, "an ordinary terminal: %s", body)
		var plain harness.Session
		require.NoError(t, json.Unmarshal(body, &plain))
		require.Empty(t, plain.Thread)
		require.Equal(t, boxDir, plain.Cwd)
		cmd := waitShellExec(t, boxSSH, boxExecs)
		out, err := runCapturedSSHCommand(t, cmd, t.TempDir(), true)
		require.NoError(t, err, out)
		require.Contains(t, out, "TMUX_PWD="+boxDir)
		return
	}

	// 1. Refuse host, user, or cwd sent together with thread.
	for _, combo := range []map[string]any{
		{"thread": boxThread.ID, "host": "box"},
		{"thread": boxThread.ID, "user": "dev"},
		{"thread": boxThread.ID, "cwd": "/tmp"},
		{"thread": boxThread.ID, "host": "plainbox", "user": "ops"},
	} {
		code, _ = postJSON(srvRoot, "/api/sessions", combo)
		require.Equalf(t, http.StatusBadRequest, code, "expected 400 for %v", combo)
	}

	// 2. Missing thread returns 404.
	missCode, _ := postJSON(srvRoot, "/api/sessions", map[string]any{"thread": "thr_does_not_exist"})
	require.Equal(t, http.StatusNotFound, missCode)

	// 3. {thread} alone resolves node:<id> target, ssh user and cwd, and starts in that folder.
	code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": boxThread.ID})
	require.Equalf(t, http.StatusCreated, code, "body: %s", body)
	var sessBox harness.Session
	require.NoError(t, json.Unmarshal(body, &sessBox))
	require.Equal(t, boxThread.ID, sessBox.Thread)
	require.Equal(t, "box", sessBox.Host)
	require.Equal(t, "dev", sessBox.User)
	require.Equal(t, boxDir, sessBox.Cwd)

	cmd := waitShellExec(t, boxSSH, 0)
	out, err := runCapturedSSHCommand(t, cmd, t.TempDir(), true)
	require.NoError(t, err, out)
	require.Contains(t, out, "TMUX_PWD="+boxDir)

	// GET /api/sessions returns thread, host, user and cwd.
	code, body = getJSON(srvRoot, "/api/sessions")
	require.Equal(t, http.StatusOK, code)
	var listed []harness.Session
	require.NoError(t, json.Unmarshal(body, &listed))
	require.Len(t, listed, 1)
	require.Equal(t, boxThread.ID, listed[0].Thread)
	require.Equal(t, "box", listed[0].Host)
	require.Equal(t, "dev", listed[0].User)
	require.Equal(t, boxDir, listed[0].Cwd)

	// 4. {thread} alone also resolves plain-SSH (ssh:<key>@<addr>) target.
	code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": plainThread.ID})
	require.Equalf(t, http.StatusCreated, code, "body: %s", body)
	var sessPlain harness.Session
	require.NoError(t, json.Unmarshal(body, &sessPlain))
	require.Equal(t, plainThread.ID, sessPlain.Thread)
	require.Equal(t, "plainbox", sessPlain.Host)
	require.Equal(t, "ops", sessPlain.User)
	require.Equal(t, plainDir, sessPlain.Cwd)

	cmd = waitShellExec(t, plainSSH, 0)
	out, err = runCapturedSSHCommand(t, cmd, t.TempDir(), true)
	require.NoError(t, err, out)
	require.Contains(t, out, "TMUX_PWD="+plainDir)

	// 4b. The chat machine selection does not govern terminals: with "box"
	// taken off it (a new thread there is refused), the owner's linked
	// terminal for the existing box thread still opens in its folder.
	require.NoError(t, settings.SetChatMachines([]string{"plainbox"}))
	code, body = postJSON(srvRoot, "/api/threads", map[string]any{"machine": "box", "cwd": boxDir, "agent": agent.KindClaude})
	require.Equalf(t, http.StatusForbidden, code, "a thread on a de-listed machine: %s", body)
	delistedIdx := len(boxSSH.Execs())
	code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": boxThread.ID})
	require.Equalf(t, http.StatusCreated, code, "linked terminal on a de-listed machine: %s", body)
	var sessDelisted harness.Session
	require.NoError(t, json.Unmarshal(body, &sessDelisted))
	require.Equal(t, boxThread.ID, sessDelisted.Thread)
	cmd = waitShellExec(t, boxSSH, delistedIdx)
	out, err = runCapturedSSHCommand(t, cmd, t.TempDir(), true)
	require.NoError(t, err, out)
	require.Contains(t, out, "TMUX_PWD="+boxDir)
	require.NoError(t, settings.SetChatMachines([]string{"box", "plainbox"}))

	// 5. Persistence preserves thread and cwd across hub restart.
	require.Eventually(t, func() bool {
		_, b := getJSON(srvRoot, "/api/sessions")
		var s []harness.Session
		_ = json.Unmarshal(b, &s)
		return len(s) >= 1 && s[0].Workspace != ""
	}, 5*time.Second, 20*time.Millisecond)

	savePath := filepath.Join(t.TempDir(), "sessions.json")
	require.NoError(t, h.SaveSessions(savePath))

	h2 := hub.New(pool, hub.Options{Tmux: true, UploadDir: t.TempDir()})
	t.Cleanup(func() { h2.CloseAll("test done") })
	n, err := h2.RestoreSessions(savePath)
	require.NoError(t, err)
	require.GreaterOrEqual(t, n, 1)
	restored, err := h2.Get(rootLogin, sessBox.ID)
	require.NoError(t, err)
	rv := restored.View()
	require.Equal(t, boxThread.ID, rv.Thread)
	require.Equal(t, boxDir, rv.Cwd)

	// 6. Account remap between lookup and dial fails closed with zero remote exec.
	beforeBoxExecs := len(boxSSH.Execs())
	accounts.mu.Lock()
	accounts.onResolve = func(conn *httpapi.TargetConn) {
		// Lookup resolved uid-dev; flip the remote UID immediately afterward so
		// the session's dial sees a remapped account.
		accounts.mu.Lock()
		accounts.override["dev"] = "uid-remapped"
		accounts.mu.Unlock()
	}
	accounts.mu.Unlock()

	code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": boxThread.ID})
	require.Equalf(t, http.StatusCreated, code, "body: %s", body)
	var sessRemap harness.Session
	require.NoError(t, json.Unmarshal(body, &sessRemap))

	// Session must fail closed during dial without executing a shell command.
	require.Eventually(t, func() bool {
		s, err := h.Get(rootLogin, sessRemap.ID)
		return err == nil && s.State() == hub.StateClosed
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, beforeBoxExecs, len(boxSSH.Execs()), "remapped account between lookup and dial must perform zero remote exec")
	_, claimed, err := st.MachineAccountOwner(context.Background(), boxThread.Machine, "uid-remapped")
	require.NoError(t, err)
	require.False(t, claimed, "remapped UID must not be claimed")

	// Restore account mapping for the retarget test.
	accounts.mu.Lock()
	delete(accounts.override, "dev")
	accounts.mu.Unlock()

	// 7. Retarget between lookup and dial fails closed with zero remote exec and quarantines the target.
	// Drop pooled connections so the session's dial runs AcquireVerified fresh.
	beforeRetargetExecs := len(boxSSH.Execs())
	targets.mu.Lock()
	targets.onAcquire = func(host, user, id string) {
		// Lookup succeeded; now retarget "box" to a different node before the session dials.
		pool.CloseAll()
		ids.mu.Lock()
		ids.byHost["box"] = tsnode.HostIdentity{Tailnet: true, NodeID: "nImpostor", Address: "100.64.0.99"}
		ids.mu.Unlock()
	}
	targets.mu.Unlock()

	code, body = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": boxThread.ID})
	require.Equalf(t, http.StatusCreated, code, "body: %s", body)
	var sessRetarget harness.Session
	require.NoError(t, json.Unmarshal(body, &sessRetarget))

	require.Eventually(t, func() bool {
		s, err := h.Get(rootLogin, sessRetarget.ID)
		return err == nil && s.State() == hub.StateClosed
	}, 5*time.Second, 20*time.Millisecond)
	require.Equal(t, beforeRetargetExecs, len(boxSSH.Execs()), "retargeted endpoint between lookup and dial must perform zero remote exec")

	// Subsequent attempt on the now-quarantined target is refused at lookup with 409 Conflict.
	code, _ = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": boxThread.ID})
	require.Equal(t, http.StatusConflict, code, "quarantined thread target must be refused")

	// 8. Quarantined plain-SSH machine also refuses opening a thread's terminal with 409 Conflict.
	for _, mid := range settings.MachineIDs() {
		if mid.Host == "plainbox" {
			mid.Changed = true
			require.NoError(t, settings.SetMachineID(mid))
		}
	}
	code, _ = postJSON(srvRoot, "/api/sessions", map[string]any{"thread": plainThread.ID})
	require.Equal(t, http.StatusConflict, code, "quarantined thread target must be refused")
}
