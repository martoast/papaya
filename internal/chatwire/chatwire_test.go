package chatwire

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/tsnode"
)

// spyDialer records every connection asked of it and refuses them all.
type spyDialer struct {
	mu    sync.Mutex
	asked []string
}

func (d *spyDialer) AcquireVerified(_ context.Context, host, user, id string, verify sshx.ConnVerifier) (*ssh.Client, func(), error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.asked = append(d.asked, id+" "+user+"@"+host)
	return nil, nil, errors.New("spy: refused")
}

func (d *spyDialer) AddOnDeath(sshx.DeathFunc) func() { return func() {} }

func (d *spyDialer) calls() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.asked...)
}

func openTest(t *testing.T, o Options) *Chat {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	o.StateDir = dir
	w, err := Open(o)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, w.Close()) })
	return w
}

// Every operation of the wired runner client asks the checked dial for its
// connection, with the thread's verified identity key: the client has no
// other source of connections. Here the hub has not started (no Server), so
// the checked dial refuses, and the dialer itself is never asked: nothing
// reached a machine by name or otherwise.
func TestEveryRunnerOperationAsksTheCheckedDial(t *testing.T) {
	d := &spyDialer{}
	w := openTest(t, Options{Targets: d})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tg := runner.Target{Host: "node:nWorkstation", User: "dev"}
	ops := map[string]func() error{
		"EnsureBinary": func() error { _, err := w.Runner.EnsureBinary(ctx, tg); return err },
		"Start": func() error {
			return w.Runner.Start(ctx, tg, runner.Spec{Thread: "t1", Agent: agent.KindClaude, Argv: []string{"claude"}, Cwd: "/w"})
		},
		"Attach":                   func() error { _, err := w.Runner.Attach(ctx, tg, "t1", 0, 1); return err },
		"List":                     func() error { _, err := w.Runner.List(ctx, tg); return err },
		"Stop":                     func() error { return w.Runner.Stop(ctx, tg, "t1", true) },
		"RemoveState":              func() error { return w.Runner.RemoveState(ctx, tg, "t1") },
		"EffectiveIdentity":        func() error { _, err := w.Runner.EffectiveIdentity(ctx, tg); return err },
		"ResolveEffectiveIdentity": func() error { _, err := w.Runner.ResolveEffectiveIdentity(ctx, tg); return err },
	}
	for name, op := range ops {
		err := op()
		require.Errorf(t, err, "%s", name)
		require.Containsf(t, err.Error(), "cannot reach machines for chat work yet", "%s did not go through Chat.DialTarget: %v", name, err)
	}
	require.Empty(t, d.calls(), "a connection was asked for outside the checked dial")
}

// The pilot never launches an agent in plan mode, and launches every other
// mode as the adapter does.
func TestThePilotAdapterRefusesPlanMode(t *testing.T) {
	ad := pilotAdapter{claude.Adapter{}}
	th := agent.Thread{ID: "t1", Cwd: "/w", NativeSessionID: claude.Adapter{}.NewSessionID(), PermMode: agent.ModePlan}
	_, err := ad.LaunchSpec(th, agent.LaunchOptions{})
	require.ErrorIs(t, err, errPlanInPilot)

	th.PermMode = agent.ModeAuto
	spec, err := ad.LaunchSpec(th, agent.LaunchOptions{})
	require.NoError(t, err)
	require.Contains(t, spec.Argv, "auto", "autonomous start mode")
}

// The real account resolver and the runner-binary check are always wired
// (team mode: no pilot setting decides it any more).
func TestTheRealResolverIsAlwaysWired(t *testing.T) {
	w := openTest(t, Options{})
	co := chatOptions(Options{}, "", w.Store, w.Manager, w.Runner)
	require.NotNil(t, co.Accounts)
	require.NotNil(t, co.Prepare)
	require.Nil(t, co.Targets, "no dialer given, none set")
}

// Open lays the store out under the state directory, private, and Close
// closes it (a second Close is harmless).
func TestTheStoreLivesInTheStateDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	w, err := Open(Options{StateDir: dir})
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(dir, "chat"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	_, err = os.Stat(filepath.Join(dir, "chat", "papaya.db"))
	require.NoError(t, err)
	require.NoError(t, w.Close())
	require.NoError(t, w.Close())
	_, err = w.Store.PolicyVersion(context.Background())
	require.Error(t, err, "the store is closed")
}

// Review chat-attach-5ebe9a9, blocking 2: with attachments switched off,
// Open creates no attachments directory and leaves the store at the schema
// before attachments; switched on, it creates the directory, private, and
// the store takes attachments.
func TestAttachmentsLeaveNoTraceWhileOff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	w, err := Open(Options{StateDir: dir})
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(dir, "chat", "attachments"))
	require.ErrorIs(t, err, os.ErrNotExist, "an attachments directory was created with attachments off")
	_, err = w.Store.ListAttachments(ctx, store.AttachmentFilter{})
	require.ErrorIs(t, err, store.ErrAttachmentsOff, "the store moved to the attachments schema with them off")
	require.NoError(t, w.Close())

	w, err = Open(Options{StateDir: dir, AttachmentsOn: true})
	require.NoError(t, err)
	defer w.Close()
	info, err := os.Stat(filepath.Join(dir, "chat", "attachments"))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	_, err = w.Store.ListAttachments(ctx, store.AttachmentFilter{})
	require.NoError(t, err)
}

// Main crash-looped on 049n (2026-12-06): the credential service was wired
// with a method value of the *httpapi.Chat taken before NewChat assigned it,
// so the first hub-account credential panicked on a nil receiver. This goes
// through the real Open with accounts on, attaches a real server (admin and a
// team member) as the hub does, and asks the wired service: the admin gets
// the pooled accounts, the member does not. A nil-bound check answers false
// for the admin, or panics, and fails here (Neon's review of 9b111af).
func TestTheWiredCredentialsAnswerWithoutAPanic(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o700))
	w, err := Open(Options{StateDir: dir, Accounts: true, Codex: true, Gemini: true})
	require.NoError(t, err)
	t.Cleanup(func() { _ = w.Close() })
	hc, ok := w.creds.(hubCreds)
	require.True(t, ok, "accounts on: the manager gets the hub's credential service")
	require.NotNil(t, hc.pooled)

	settings, err := setup.Open(filepath.Join(dir, "settings.json"))
	require.NoError(t, err)
	const admin, member = "alex@example.com", "member@example.com"
	require.NoError(t, settings.Update(func(s *setup.Settings) {
		s.Machines = []setup.Machine{{Name: "box", User: "dev", Ready: true}}
	}))
	isAdmin := func(l string) bool { return l == admin }
	require.NoError(t, settings.SetTeam([]setup.Member{{Login: member, Machines: []string{"box"}}}, isAdmin))
	auth := tsnode.NewAuth(nil, map[string]bool{admin: true}, nil)
	auth.SetMembers(settings.MemberOf)
	api := httpapi.New(nil, auth, nil, nil, httpapi.Options{Hostname: "papaya", DefaultSSHUser: "dev"})
	api.EnableSetup(httpapi.SetupDeps{Store: settings, PublicKey: "ssh-ed25519 AAAAtest papaya"})
	api.EnableChat(w.Chat)

	require.True(t, hc.pooled(admin), "the admin's chats run on the hub's accounts")
	require.False(t, hc.pooled(member), "a member's never do")
	require.False(t, hc.pooled(""), "nor an unknown owner's")
	th := agent.Thread{ID: "t_wire", Owner: member, Agent: agent.KindClaude, Account: agent.HubAccountPrefix + "acct_x", Machine: "box"}
	require.NotPanics(t, func() { _, _, _ = w.creds.Token(context.Background(), th, "p1") })
}

// The *httpapi.Chat (c) in Open is nil until NewChat assigns it. Before that
// statement c may appear only inside a closure (which runs later): a method
// value (c.Method), a call, or c passed to anything binds or uses the nil
// pointer, as PooledAccounts did on main (049n).
func TestOpenUsesTheUnassignedChatOnlyInClosures(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "chatwire.go", nil, 0)
	require.NoError(t, err)
	var open *ast.FuncDecl
	for _, d := range f.Decls {
		if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "Open" && fn.Recv == nil {
			open = fn
		}
	}
	require.NotNil(t, open)
	assigned := false
	for _, st := range open.Body.List {
		if as, ok := st.(*ast.AssignStmt); ok && as.Tok == token.ASSIGN && len(as.Lhs) == 1 {
			if id, ok := as.Lhs[0].(*ast.Ident); ok && id.Name == "c" {
				assigned = true
				break
			}
		}
		if ds, ok := st.(*ast.DeclStmt); ok {
			if gd, ok := ds.Decl.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				if vs, ok := gd.Specs[0].(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "c" {
					continue // var c *httpapi.Chat
				}
			}
		}
		ast.Inspect(st, func(n ast.Node) bool {
			if _, ok := n.(*ast.FuncLit); ok {
				return false // runs later, after c is assigned
			}
			if id, ok := n.(*ast.Ident); ok && id.Name == "c" && id.Obj != nil && id.Obj.Kind == ast.Var {
				t.Errorf("%s: c used outside a closure before NewChat assigns it", fset.Position(id.Pos()))
			}
			return true
		})
	}
	require.True(t, assigned, "Open assigns c = httpapi.NewChat(...)")
}
