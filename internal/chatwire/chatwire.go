// Package chatwire builds Papaya chat from its real parts: the SQLite store,
// the thread manager, the Claude adapter, the hub-side runner client and the
// hub's chat routes (internal/httpapi). cmd/papaya calls it when chat is
// switched on; the end-to-end tests (test/chatflow) call the same functions,
// with test seams in Options, so they exercise this wiring and not a copy.
//
// The one rule it exists to keep: every runner operation for a thread runs on
// a connection verified against the thread's recorded machine identity. The
// runner client is built with a TransportAcquirer backed by Chat.DialTarget
// and with no pool of its own, so it has no way to open an SSH connection by
// host name (a thread's machine is a verified identity key, never a name).
package chatwire

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/martoast/papaya/internal/memory"
	"github.com/martoast/papaya/internal/usage"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/agent"
	"github.com/martoast/papaya/internal/agent/claude"
	"github.com/martoast/papaya/internal/agent/codex"
	"github.com/martoast/papaya/internal/agent/gemini"
	"github.com/martoast/papaya/internal/attach"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/providers"
	"github.com/martoast/papaya/internal/runner"
	"github.com/martoast/papaya/internal/runnerbin"
	"github.com/martoast/papaya/internal/sshx"
	"github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/vault"
	"github.com/martoast/papaya/internal/vault/chatgpt"
	geminivault "github.com/martoast/papaya/internal/vault/gemini"
	"github.com/martoast/papaya/internal/version"
	"github.com/martoast/papaya/internal/voice"
	"github.com/martoast/papaya/internal/webpush"
)

// Dialer opens the SSH connections of chat work, each checked by the
// per-connection verifier Chat.DialTarget installs, and reports connections
// that die. *sshx.Pool is one.
type Dialer interface {
	httpapi.TargetDialer
	AddOnDeath(fn sshx.DeathFunc) func()
}

// Options build the chat of one hub. StateDir, RunnerBinDir and
// Targets are the production inputs; every other field is a test seam whose
// zero value is the production behaviour.
type Options struct {
	// NoPapayaTools turns off Papaya's own MCP tools for agents
	// (PAPAYA_CHAT_TOOLS=0): agent-to-agent messaging from chats.
	NoPapayaTools bool
	// Voice opens voice calls to a Conductor; nil leaves them off.
	Voice voice.Driver

	// StateDir is the hub's state directory: the store is
	// <StateDir>/chat/papaya.db, with StateDir as its trusted root.
	StateDir string
	// RunnerBinDir holds the pre-built papaya-runner binaries uploaded to
	// machines (config.Config.RunnerBinDir; "" is runnerbin.DefaultDir).
	RunnerBinDir string
	// Targets opens the connections of chat work. Nil: no machine can be
	// reached, so no thread can be created and no agent run.
	Targets Dialer
	// ChatMachines is PAPAYA_CHAT_MACHINES (config.Config.ChatMachines): the
	// ceiling on the machines chat may run on; nil when it is not set
	// (httpapi.ChatOptions.ChatMachines).
	ChatMachines []string
	// IdleCloseAfter is how long an idle agent process is kept before it is
	// closed (threads.Config.IdleCloseAfter; config.Config.ChatIdleClose).
	// Zero: the manager's default, 2 minutes; negative: never.
	IdleCloseAfter time.Duration
	// LinkedTerminal is PAPAYA_CHAT_LINKED_TERMINAL
	// (config.Config.ChatLinkedTerminal; httpapi.ChatOptions.LinkedTerminal):
	// for testing only, not for production until accepted.
	LinkedTerminal bool
	// EnrolledApprovals keeps the old rule that only an enrolled device
	// with a person session may approve (httpapi.ChatOptions). Off in the
	// product; the end-to-end tests of that rule turn it on.
	EnrolledApprovals bool
	// DeleteThread is PAPAYA_CHAT_DELETE (config.Config.ChatDelete;
	// httpapi.ChatOptions.DeleteThread): when set, it overrides the hub's
	// switch for deleting chats either way.
	DeleteThread *bool
	// AttachmentsOn turns attachments on while the hub's switch is off
	// (httpapi.ChatOptions.AttachmentsOn): PAPAYA_CHAT_ATTACHMENTS, and tests.
	AttachmentsOn bool
	// Codex is PAPAYA_CHAT_CODEX (config.Config.ChatCodex): the Codex agent
	// kind is offered beside Claude Code.
	Codex bool
	// Gemini is PAPAYA_CHAT_GEMINI (config.Config.ChatGemini): the Gemini
	// (Antigravity CLI) agent kind is offered beside Claude Code.
	Gemini bool
	// Accounts is PAPAYA_CHAT_ACCOUNTS (config.Config.ChatAccounts): the hub
	// holds provider sign-ins in <StateDir>/vault. Only in the single-person
	// pilot; ignored otherwise.
	Accounts bool
	// GeminiOAuthClientID and GeminiOAuthClientSecret are Google OAuth client
	// credentials from the hub's private environment for refreshing Gemini tokens.
	GeminiOAuthClientID     string
	GeminiOAuthClientSecret string

	// Identify identifies machines (httpapi.ChatOptions.Identify). Nil takes
	// the tailnet node of the Server chat is enabled on.
	Identify httpapi.HostIdentifier
	// Adapter replaces the Claude adapter (the tests' fake agent). It is
	// still wrapped in the pilot's launch rules.
	Adapter agent.Adapter
	// BinaryProvider replaces the binaries of RunnerBinDir.
	BinaryProvider func(goos, goarch string) ([]byte, error)
	// RemoteBinPath and RemoteStateDir replace papaya-runner's default
	// locations on the machines ($HOME/.local/...).
	RemoteBinPath, RemoteStateDir string
	// Now is the clock of the chat and the manager. Nil: the system clock.
	Now func() time.Time
	// Backoff, NewID: threads.Config's. Nil: the manager's defaults.
	Backoff func(attempt int) time.Duration
	NewID   func(prefix string) string
	// NewVerifyTicker: httpapi.ChatOptions'. Nil: the system clock.
	NewVerifyTicker func(d time.Duration) httpapi.Ticker
	// BeforeDispatch runs on the thread manager's sender just before it asks
	// the dispatch gate about a runner write (Chat.DispatchGate), with the
	// thread's machine: a test holds a write there. Nil: nothing.
	BeforeDispatch func(machine string)
	// AgentExecutable is the agent command the readiness probe at thread
	// creation looks for on the machine (runner.SSHClient.ReadyOn): what
	// the adapter's launch spec starts. Empty: "claude", the Claude
	// adapter's.
	AgentExecutable string
}

// Chat is the chat of one hub, wired.
type Chat struct {
	Chat    *httpapi.Chat
	Store   *store.SQLite
	Manager *threads.Manager
	Runner  *runner.SSHClient
	// Vault holds the provider sign-ins, when they are on (Options.Accounts).
	Vault     *vault.Vault
	Providers *providers.Discoverer
	// Usage polls the hub accounts' usage limits (nil without accounts).
	Usage *usage.Poller
	// stopUsage ends the poller; usageKeep keeps its state across restarts.
	stopUsage context.CancelFunc
	usageKeep *usage.Persist

	// creds is the credential service as wired into the manager, kept for
	// the wiring tests (TestTheWiredCredentialsAnswerWithoutAPanic).
	creds threads.Credentials

	closeOnce sync.Once
	closeErr  error
}

// errPlanInPilot is the launch refusal of a thread in plan mode: the pilot
// offers no plan mode (the hub refuses it at creation and on thread.set; this
// is the last check, at the launch).
var errPlanInPilot = errors.New("plan mode is not available in the chat pilot")

// pilotAdapter is the agent adapter with the pilot's launch rules: a thread
// starts in the mode it holds, which is autonomous (auto) unless the person
// chose otherwise (docs/chat/11-accounts-models.md 11.7: threads.CreateThread
// stores auto for an empty mode), and never in plan mode.
type pilotAdapter struct{ agent.Adapter }

func (p pilotAdapter) LaunchSpec(t agent.Thread, opt agent.LaunchOptions) (runner.Spec, error) {
	if t.PermMode == agent.ModePlan {
		return runner.Spec{}, errPlanInPilot
	}
	return p.Adapter.LaunchSpec(t, opt)
}

// targetAcquirer is the runner client's only source of SSH connections:
// every one comes from dial (Chat.DialTarget), checked against the verified
// identity the target names.
type targetAcquirer struct {
	dial   func(ctx context.Context, target, user string) (*httpapi.TargetConn, error)
	deaths func(fn sshx.DeathFunc) func()
}

func (a targetAcquirer) Acquire(ctx context.Context, t runner.Target) (*ssh.Client, func(), error) {
	conn, err := a.dial(ctx, t.Host, t.User)
	if err != nil {
		return nil, nil, err
	}
	if conn.Client == nil {
		conn.Close()
		return nil, nil, fmt.Errorf("chat: no connection to %s", conn.Host)
	}
	return conn.Client, conn.Close, nil
}

func (a targetAcquirer) AddOnDeath(fn sshx.DeathFunc) func() {
	if a.deaths == nil {
		return func() {}
	}
	return a.deaths(fn)
}

// accounts is the pilot's account resolver: the effective uid of the
// connection's account, looked up fresh by the runner client on that very
// connection (checked by DialTarget against the verified identity), so the
// claim's key is the verified machine identity and the normalised uid.
type accounts struct{ rc *runner.SSHClient }

func (a accounts) EffectiveUser(ctx context.Context, conn *httpapi.TargetConn) (string, error) {
	id, err := a.rc.ResolveEffectiveIdentityOn(ctx, conn.Client, runner.Target{Host: conn.Target, User: conn.User})
	if err != nil {
		return "", err
	}
	return id.UID, nil
}

// HomeDir resolves conn.User's home folder on the checked connection
// (runner.SSHClient.HomeDirOn).
func (a accounts) HomeDir(ctx context.Context, conn *httpapi.TargetConn) (string, error) {
	return a.rc.HomeDirOn(ctx, conn.Client)
}

// preparer checks, on the checked connection, that papaya-runner is on the
// machine or that this hub has a binary for the machine's platform, that it
// can be installed there, and that the agent can be found there
// (runner.SSHClient.ReadyOn), so an unusable machine is reported when the
// thread is created rather than after the first message.
type preparer struct {
	rc       *runner.SSHClient
	agentExe string
}

func (p preparer) resolveExe(agentKind string) (string, error) {
	exe, ok := p.agentExe, true
	if agentKind != "" && agentKind != agent.KindClaude {
		exe, ok = agentExecutables[agentKind]
	}
	if !ok {
		return "", fmt.Errorf("this hub does not know how to find a %s agent", agentKind)
	}
	return exe, nil
}

// ProbeTarget is the read-only fast path (httpapi.TargetProber): checks the
// runner's install directory, version, and agent availability in one SSH exec
// without writing or installing anything.
func (p preparer) ProbeTarget(ctx context.Context, conn *httpapi.TargetConn, agentKind string) (bool, error) {
	exe, err := p.resolveExe(agentKind)
	if err != nil {
		return true, err
	}
	return p.rc.ProbeReadyOn(ctx, conn.Client, exe)
}

func (p preparer) PrepareTarget(ctx context.Context, conn *httpapi.TargetConn, agentKind string) error {
	if err := p.rc.BinaryAvailableOn(ctx, conn.Client); err != nil {
		return err
	}
	exe, err := p.resolveExe(agentKind)
	if err != nil {
		return err
	}
	return p.rc.ReadyOn(ctx, conn.Client, exe)
}

// agentExecutables are the names the runner looks up on a machine
// (papaya-runner resolve) for the agent kinds other than Claude Code, whose
// name is an option (Options.AgentExecutable).
var agentExecutables = map[string]string{
	agent.KindCodex:  "codex",
	agent.KindGemini: "agy",
}

// attachments is the thread manager's threads.Attachments: the hub's
// attachments directory, from which the sender reads an image's stored
// bytes. Nothing is placed on a machine.
type attachments struct{ dir *attach.Dir }

func (a attachments) Open(name string) (io.ReadCloser, error) { return a.dir.Open(name) }

// Open opens the store (its migrations run as it opens), builds the runner
// client, the thread manager and the hub's Chat, and starts nothing: no
// thread is resumed and no request served until Start.
func Open(o Options) (*Chat, error) {
	if o.Now == nil {
		o.Now = time.Now
	}
	root, err := filepath.Abs(o.StateDir)
	if err != nil {
		return nil, fmt.Errorf("chat: state directory: %w", err)
	}
	// Attachments, switched off, leave no trace: the store stays at the
	// schema before them (so the previous release can still open it) and
	// no attachments directory is created. Switching them on is a one-way
	// step for the store (internal/store, currentSchemaVersion).
	attachOn := httpapi.AttachmentsSwitchedOn(o.AttachmentsOn)
	st, err := store.OpenSQLiteWithOptions(filepath.Join(root, "chat", "papaya.db"), store.SQLiteOptions{TrustedRoot: root, Attachments: attachOn})
	if err != nil {
		return nil, fmt.Errorf("chat: open store: %w", err)
	}

	// c is set below, before any of these can run: nothing reaches the
	// manager or the runner client before Start.
	var c *httpapi.Chat
	acq := targetAcquirer{dial: func(ctx context.Context, target, user string) (*httpapi.TargetConn, error) {
		return c.DialTarget(ctx, target, user)
	}}
	if o.Targets != nil {
		acq.deaths = o.Targets.AddOnDeath
	}
	provider := o.BinaryProvider
	if provider == nil {
		provider = runnerbin.DirProvider(o.RunnerBinDir)
	}
	rc, err := runner.NewSSHClient(runner.SSHClientConfig{
		Acquirer:        acq,
		ExpectedVersion: version.Version,
		RemoteBinPath:   o.RemoteBinPath,
		StateDir:        o.RemoteStateDir,
		BinaryProvider:  provider,
	})
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("chat: runner client: %w", err)
	}

	// The hub keeps attachments under its own state directory, private,
	// once they are switched on.
	var dir *attach.Dir
	var managerAttach threads.Attachments
	if attachOn {
		dir, err = attach.OpenDir(filepath.Join(root, "chat", "attachments"))
		if err != nil {
			st.Close()
			return nil, fmt.Errorf("chat: %w", err)
		}
		managerAttach = attachments{dir: dir}
	}

	// Pictures and videos agents produce (proof of work) are kept whether
	// or not attachments are on, in their own directory.
	media, err := attach.OpenDirOf(filepath.Join(root, "chat", "media"), agent.ValidMediaID)
	if err != nil {
		st.Close()
		return nil, fmt.Errorf("chat: %w", err)
	}

	ad := o.Adapter
	if ad == nil {
		ad = claude.Adapter{}
	}
	adapters := map[string]agent.Adapter{agent.KindClaude: pilotAdapter{ad}}
	if o.Codex {
		adapters[agent.KindCodex] = codex.Adapter{}
	}
	if o.Gemini {
		adapters[agent.KindGemini] = gemini.Adapter{}
	}
	// The provider sign-ins live beside the chat state, not inside it: the
	// chat directory is what gets copied and exported.
	var vlt *vault.Vault
	var acct *httpapi.AccountOptions
	if o.Accounts {
		vdir := filepath.Join(root, "vault")
		vlt, err = vault.Open(vdir, vault.Options{Now: func() int64 { return o.Now().UnixMilli() }})
		if err == nil {
			var host string
			if host, err = hostID(vdir); err == nil {
				acct = &httpapi.AccountOptions{
					Vault: vlt,
					ChatGPT: &chatgpt.Client{
						HTTP: &http.Client{Timeout: 30 * time.Second}, Endpoints: chatgpt.Default, Now: o.Now,
						HostID: host, AgentName: "Papaya",
					},
					Gemini: &geminivault.Client{
						HTTP:         &http.Client{Timeout: 30 * time.Second},
						TokenURL:     geminivault.DefaultTokenURL,
						ClientID:     o.GeminiOAuthClientID,
						ClientSecret: o.GeminiOAuthClientSecret,
						Now:          o.Now,
					},
				}
			}
		}
		if err != nil {
			if vlt != nil {
				vlt.Close()
			}
			st.Close()
			return nil, fmt.Errorf("chat: provider accounts: %w", err)
		}
	}
	var creds threads.Credentials
	if acct != nil {
		creds = hubCreds{
			v: vlt,
			refreshers: map[string]vault.Refresher{
				agent.KindCodex:  acct.ChatGPT.Refresh,
				agent.KindGemini: acct.Gemini.Refresh,
			},
			machine: func(key string) string { return c.MachineState(key).Name },
			// A closure, like machine: c is assigned below (NewChat), and a
			// method value taken now would bind the nil *Chat.
			pooled: func(owner string) bool { return c.PooledAccounts(owner) },
			// Whose account a process runs on, judged for its payer (a
			// teammate's own, on a chat shared with them; P1).
			refusal:    func(ctx context.Context, t agent.Thread) string { return c.TokenRefusal(ctx, t) },
			defaultFor: func(owner, accountOwner string) bool { return c.DefaultAccountFor(owner, accountOwner) },
		}
	}
	// The accounts' usage limits (internal/usage), told to the admins'
	// pages on every change.
	// Kept across restarts (internal/usage Persist), beside the providers'
	// cache: a restart neither blanks the bars nor asks the providers again
	// at once.
	var keep *usage.Persist
	ustore := usage.NewStore(func() {
		c.UsageChanged()
		if keep != nil {
			keep.Changed()
		}
	})
	keep = &usage.Persist{Path: filepath.Join(root, "chat", "usage.json"), Store: ustore}
	m := threads.New(threads.Config{
		DefaultFull: true,
		OnUsage:     func(t agent.Thread, ws []usage.Window) { c.OnUsage(t, ws) },
		Store:       st,
		Adapters:    adapters,
		Runners:     rc,
		// One restart or a slow identity check must not post a notice.
		OutageNoticeAfter: 20 * time.Second,
		Now:               func() int64 { return o.Now().UnixMilli() },
		NewID:             o.NewID,
		Backoff:           o.Backoff,
		// The hub's machines: their names and quarantines, for the sidebar.
		Machine:        func(key string) threads.MachineState { return c.MachineState(key) },
		IdleCloseAfter: o.IdleCloseAfter,
		// A deleted thread's account claim is the hub's to release.
		ReleaseThread: func(ctx context.Context, t agent.Thread) error { return c.ReleaseThread(ctx, t) },
		// A deletion that completed later (a retry, a start, an operator's
		// forget) leaves the open sidebars too.
		Deleted: func(id string) { c.ThreadRemoved(id) },
		// The hub's visibility rule, commit fence and dispatch fence.
		Visible:    func(caller agent.Caller, t agent.Thread) bool { return c.Visible(caller, t) },
		CommitGate: func(ctx context.Context) (func(), bool) { return c.CommitGate(ctx) },
		DispatchGate: func(ctx context.Context, d threads.DispatchInfo) (func(), bool, string) {
			if o.BeforeDispatch != nil {
				o.BeforeDispatch(d.Machine)
			}
			return c.DispatchGate(ctx, d)
		},
		Attachments: managerAttach,
		StoreMedia: func(ctx context.Context, threadID, owner string, b agent.Blob) error {
			return c.StoreMedia(ctx, threadID, owner, agent.MediaFromTool, b)
		},
		// Sign-ins the hub holds, handed to the processes that run on them.
		Credentials: creds,
		// A switch to another agent's account is judged as a new thread's.
		SwitchCheck: func(ctx context.Context, caller agent.Caller, t agent.Thread, kind, account string) string {
			return c.SwitchCheck(ctx, caller, t, kind, account)
		},
		// A message's own model, judged for whoever pays for it (P1).
		DriverCheck: func(ctx context.Context, caller agent.Caller, t agent.Thread, d agent.Driver) (string, string) {
			return c.DriverCheck(ctx, caller, t, d)
		},
		// Papaya's own MCP tools (agent-to-agent messaging): every agent is
		// offered them and the hub answers them (httpapi/chat_peers.go).
		PapayaTools: !o.NoPapayaTools,
		// A Conductor whose context fills up starts a fresh session seeded
		// with its ledger and the overview (threads/rotate.go).
		RotationSeed: func(ctx context.Context, t agent.Thread) string {
			if c == nil {
				return ""
			}
			return c.ConductorSeed(ctx, t)
		},
		// The hub's handler, its guarded answers included (view_shared's
		// handoff check: threads.MCPGuardedHandler).
		MCP: mcpBridge{get: func() *httpapi.Chat { return c }},
	})
	if acct != nil {
		// The owner taking an account away stops the processes holding it;
		// the vault refuses them a new token already.
		acct.Revoked = func(ctx context.Context, held []vault.Holder) {
			for _, h := range held {
				if h.Thread == "probe" {
					continue
				}
				if err := m.CredentialRevoked(ctx, h.Thread, h.Proc); err != nil {
					log.Printf("chat: stopping %s after its account was taken away: %v", h.Thread, err)
				}
			}
		}
		// One-tap sign-in on a configured machine over the hub's runner client.
		acct.BeginMachineSignIn = func(ctx context.Context, target runner.Target) (httpapi.MachineSignInSession, error) {
			return rc.BeginSignIn(ctx, target)
		}
		// CLI token import on a configured machine over the hub's runner client.
		acct.ReadMachineToken = rc.ReadToken
	}

	co := chatOptions(o, filepath.Join(root, "chat"), st, m, rc)
	// Phone notifications sign with the hub's VAPID key, made once and kept
	// beside the store: every subscription is bound to it. Without it chat
	// still runs, only without notifications.
	if push, err := webpush.Open(filepath.Join(root, "chat", "vapid.pem")); err != nil {
		log.Printf("chat: phone notifications off: %v", err)
	} else {
		co.Push = push
	}
	co.ProviderAccounts = acct
	co.ScanSessions = rc.ScanSessions
	co.ReadSession = rc.ReadSession
	co.StopSessionProcess = rc.StopSessionProcess
	agents := []string{agent.KindClaude}
	if o.Codex {
		agents = append(agents, agent.KindCodex)
	}
	if o.Gemini {
		agents = append(agents, agent.KindGemini)
	}
	if len(agents) > 1 {
		co.Agents = agents
	}
	co.Attachments = dir
	co.Media = media
	co.FetchFile = func(ctx context.Context, t agent.Thread, path string, max int64) ([]byte, error) {
		return rc.FetchFile(ctx, runner.Target{Host: t.Machine, User: t.SSHUser}, path, max)
	}
	probeDrivers := append([]string(nil), agents...)
	disc := providers.NewDiscoverer(providers.DiscovererConfig{
		CachePath: filepath.Join(root, "chat", "providers.json"),
		Machines:  func() []string { return c.ChatAllowedMachines() },
		Drivers:   func() []string { return probeDrivers },
		Probe: func(ctx context.Context, machine, driver string) (runner.ProbeResult, error) {
			conn, err := c.DialConfiguredMachine(ctx, machine)
			if err != nil {
				return runner.ProbeResult{}, err
			}
			defer conn.Close()
			_, _ = rc.EnsureBinaryOn(ctx, conn.Client)
			if vlt != nil && (driver == agent.KindCodex || driver == agent.KindGemini) {
				for _, in := range vlt.For(driver, machine) {
					if in.State == vault.StateNeedsSignIn {
						continue
					}
					hd := vault.Holder{Account: in.ID, Machine: machine, Thread: "probe", Proc: "probe"}
					var ref vault.Refresher
					if hc, ok := creds.(hubCreds); ok {
						ref = hc.refresherFor(driver)
					}
					cred, cerr := vlt.Issue(ctx, hd, credMarginFor(driver).Milliseconds(), ref)
					if cerr != nil {
						continue
					}
					defer vlt.Release(hd)
					tok := cred.AccessToken
					if tok == "" {
						tok = cred.APIKey
					}
					if tok != "" {
						r, err := rc.ProbeOnWithToken(ctx, conn.Client, driver, tok, cred.ExpiresAt)
						if err == nil && driver == agent.KindCodex {
							// Codex read this hub account's limits with its own
							// token (account/rateLimits/read): the reading is the
							// account's (internal/usage).
							if l, ok := probeLimits(r, o.Now().UnixMilli()); ok {
								ustore.Set(usage.HubKey(in.ID), l)
							}
						}
						return r, err
					}
					break
				}
			}
			return rc.ProbeOn(ctx, conn.Client, driver)
		},
		Now: o.Now,
		OnChange: func(all []providers.Provider) {
			c.BroadcastProviders(all)
			machineUsage(ustore, vlt, all, o.Now().UnixMilli())
		},
	})
	co.Providers = disc
	co.Usage = ustore
	var poller *usage.Poller
	if vlt != nil {
		var geminiRefresh vault.Refresher
		if hc, ok := creds.(hubCreds); ok {
			geminiRefresh = hc.refresherFor(agent.KindGemini)
		}
		poller = &usage.Poller{Store: ustore, Accounts: func() []usage.Account { return usageAccounts(vlt, geminiRefresh) },
			Changed: func() { keep.Changed() },
			GeminiVersion: func() string {
				for _, p := range disc.Snapshot() {
					if p.Driver == agent.KindGemini && p.Version != "" {
						return p.Version
					}
				}
				return ""
			}}
		co.UsagePoll = poller.Poll
	}
	keep.Poller = poller
	if err := keep.Load(); err != nil {
		log.Printf("chat: usage limits kept from before could not be read: %v", err)
	}
	c = httpapi.NewChat(co)
	return &Chat{Chat: c, Store: st, Manager: m, Runner: rc, Vault: vlt, Providers: disc, Usage: poller, usageKeep: keep, creds: creds}, nil
}

// usageAccounts are the hub's accounts the usage poller reads, each with a
// way to its current token that never rotates a sign-in.
func usageAccounts(v *vault.Vault, geminiRefresh vault.Refresher) []usage.Account {
	var out []usage.Account
	for _, in := range v.List() {
		id, driver := in.ID, in.Driver
		key := driver
		if in.Gateway == vault.GatewayOpenRouter {
			key = usage.DriverOpenRouter // its credit, from OpenRouter: never Anthropic's usage endpoint
		}
		out = append(out, usage.Account{Key: usage.HubKey(id), Driver: key, Token: func() (string, string, error) {
			var cred vault.Credential
			var err error
			if driver == agent.KindGemini && geminiRefresh != nil {
				// Google's access tokens last an hour and its refresh tokens
				// are not rotated: the hub may refresh one to read the quota
				// between agent runs (vault.UsageCredentialRefreshed).
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				cred, err = v.UsageCredentialRefreshed(ctx, id, credMarginFor(driver).Milliseconds(), geminiRefresh)
				cancel()
			} else {
				cred, err = v.UsageCredential(id)
			}
			switch {
			case errors.Is(err, vault.ErrStale):
				return "", "", usage.ErrNoToken
			case err != nil:
				return "", "", err
			}
			tok := cred.AccessToken
			if tok == "" {
				tok = cred.APIKey
			}
			return tok, cred.AccountID, nil
		}})
	}
	return out
}

// probeLimits are a Codex probe's limits as usage windows.
func probeLimits(r runner.ProbeResult, now int64) (usage.Limits, bool) {
	if r.Limits == nil {
		return usage.Limits{}, false
	}
	conv := func(w *runner.ProbeWindow) *usage.CodexWindow {
		if w == nil {
			return nil
		}
		used, resets, mins := w.UsedPercent, w.ResetsAt, w.WindowMins
		cw := &usage.CodexWindow{UsedPercent: &used}
		if resets > 0 {
			cw.ResetsAt = &resets
		}
		if mins > 0 {
			cw.WindowDurationMins = &mins
		}
		return cw
	}
	snap := usage.CodexSnapshot{Primary: conv(r.Limits.Primary), Secondary: conv(r.Limits.Secondary)}
	plan := ""
	if r.Who != nil {
		snap.PlanType, plan = r.Who.Plan, usage.CodexPlan(r.Who.Plan)
	}
	ws := usage.CodexWindows(snap)
	if len(ws) == 0 {
		return usage.Limits{}, false
	}
	return usage.Limits{CheckedAt: now, Windows: ws, Plan: plan}, true
}

// machineUsage takes the machine probes' Codex readings for a machine's own
// sign-in. A machine with a hub Codex account was probed with that
// account's token, and the poller reads that account itself: those
// readings are left out rather than shown under the machine.
func machineUsage(st *usage.Store, v *vault.Vault, all []providers.Provider, now int64) {
	for _, p := range all {
		if p.Limits == nil || p.Driver != agent.KindCodex {
			continue
		}
		if v != nil && len(v.For(agent.KindCodex, p.Machine)) > 0 {
			continue
		}
		var snap usage.CodexSnapshot
		conv := func(w *providers.Window) *usage.CodexWindow {
			if w == nil {
				return nil
			}
			used, resets, mins := w.UsedPercent, w.ResetsAt, w.WindowMins
			cw := &usage.CodexWindow{UsedPercent: &used}
			if resets > 0 {
				cw.ResetsAt = &resets
			}
			if mins > 0 {
				cw.WindowDurationMins = &mins
			}
			return cw
		}
		snap.Primary, snap.Secondary = conv(p.Limits.Primary), conv(p.Limits.Secondary)
		if p.Who != nil {
			snap.PlanType = p.Who.Plan
		}
		l := usage.Limits{CheckedAt: p.CheckedAt, Windows: usage.CodexWindows(snap)}
		if l.Windows == nil {
			l.Windows = []usage.Window{}
		}
		st.Set(usage.MachineKey(p.Machine, p.Driver), l)
	}
}

// chatOptions are the hub's chat options, with the real account resolver
// and the runner-binary check.
func chatOptions(o Options, chatDir string, st store.Store, m *threads.Manager, rc *runner.SSHClient) httpapi.ChatOptions {
	co := httpapi.ChatOptions{
		Store: st, Manager: m, Now: o.Now, Identify: o.Identify,
		StateDir: chatDir, NewVerifyTicker: o.NewVerifyTicker, ChatMachines: o.ChatMachines,
		LinkedTerminal: o.LinkedTerminal,
		// PAPAYA_EMBED_URL: the papaya-embed sidecar (deploy/embed), for
		// the Conductor's memory's meaning search; unset, keyword only.
		Embedder:      embedderFromEnv(),
		DeleteThread:  o.DeleteThread,
		AttachmentsOn: o.AttachmentsOn,
		Voice:         o.Voice,

		EnrolledApprovals: o.EnrolledApprovals,
	}
	if o.Targets != nil {
		co.Targets = o.Targets
	}
	co.Accounts = accounts{rc}
	co.Prepare = preparer{rc: rc, agentExe: cmp.Or(o.AgentExecutable, "claude")}
	return co
}

// Start turns chat on for api and then resumes the threads that were
// working, in that order: EnableChat marks every machine identity loaded from
// disk as not yet verified in this process (approvals paused, no dial for
// work) and starts its verification before anything is served, so a resumed
// thread reaches its machine only once that machine answered as recorded.
// Account claims a previous process left without their thread are reported
// (a journal that cannot be read is logged and kept for the next start).
func (w *Chat) Start(ctx context.Context, api *httpapi.Server) error {
	// First of all: every person session of the previous process ended with
	// it, so authority recorded before this start (a pending outbox row's
	// policy version) must not read as current (12 T7).
	if err := w.Chat.StartPolicyEpoch(ctx); err != nil {
		return fmt.Errorf("chat: start: %w", err)
	}
	api.EnableChat(w.Chat)
	if _, err := w.Chat.CheckClaims(ctx); err != nil {
		// Kept in the journal and tried again at the next start.
		log.Printf("chat: check stranded account claims: %v", err)
	}
	rctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	if err := w.Manager.Resume(rctx); err != nil {
		return fmt.Errorf("chat: resume threads: %w", err)
	}
	if w.Providers != nil {
		w.Providers.Start(ctx)
	}
	if w.Usage != nil {
		uctx, stop := context.WithCancel(context.WithoutCancel(ctx))
		w.stopUsage = stop
		go w.Usage.Run(uctx)
	}
	return nil
}

// Close shuts chat down in order: it ends every chat socket and the
// verifier, then closes the thread manager, which leaves every agent and
// runner on its machine running (a new hub re-attaches), then closes the
// store. The caller stops accepting requests first. Safe to call more than
// once.
func (w *Chat) Close() error {
	w.closeOnce.Do(func() {
		if w.Providers != nil {
			w.Providers.Stop()
		}
		if w.stopUsage != nil {
			w.stopUsage()
		}
		if w.usageKeep != nil {
			if err := w.usageKeep.Save(); err != nil {
				log.Printf("chat: usage limits not kept: %v", err)
			}
		}
		err := w.Chat.Close()
		w.Manager.Close()
		w.closeErr = errors.Join(err, w.Store.Close())
		if w.Vault != nil {
			w.closeErr = errors.Join(w.closeErr, w.Vault.Close())
		}
	})
	return w.closeErr
}

// hostID is this hub's stable identity towards a sign-in provider: a random
// UUID kept beside the vault. Not a secret.
func hostID(dir string) (string, error) {
	p := filepath.Join(dir, "host-id")
	if b, err := os.ReadFile(p); err == nil {
		if id := strings.TrimSpace(string(b)); len(id) == 36 {
			return id, nil
		}
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	id := fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
	return id, os.WriteFile(p, []byte(id+"\n"), 0o600)
}

// hubCreds is the manager's threads.Credentials: the vault, with the
// provider's refresh, for a thread whose Account names a hub account. A
// grant names the machine as the owner configured it; machine maps a
// thread's verified target key to that name.
type hubCreds struct {
	v          *vault.Vault
	refresh    vault.Refresher
	refreshers map[string]vault.Refresher
	machine    func(key string) string
	// pooled reports whether owner may run on the hub's accounts: the
	// admin's only. A team member never gets a pooled reusable credential
	// (reviews/team-mode-requirements.md, "pooled provider access").
	pooled func(owner string) bool
	// refusal, when set, judges the process's account for its payer
	// (Thread.Payer, or the owner) instead of pooled; defaultFor whether a
	// hub account of accountOwner may be owner's default.
	refusal    func(ctx context.Context, t agent.Thread) string
	defaultFor func(owner, accountOwner string) bool
}

// credMargin is how close to its expiry the vault asks the provider for a new
// token: more than the manager's refresh margin, so the manager's refresh
// gets a new one.
const (
	credMargin       = 6 * time.Minute
	credMarginGemini = 20 * time.Minute
)

func credMarginFor(agentKind string) time.Duration {
	if agentKind == agent.KindGemini {
		return credMarginGemini
	}
	return credMargin
}

func (h hubCreds) refresherFor(agentKind string) vault.Refresher {
	if r := h.refreshers[agentKind]; r != nil {
		return r
	}
	return h.refresh
}

func (h hubCreds) holder(t agent.Thread, proc string) (vault.Holder, error) {
	id, ok := agent.HubAccountID(t.Account)
	if !ok {
		return vault.Holder{}, fmt.Errorf("%w: the chat does not name a hub account", threads.ErrCredentialFinal)
	}
	name := h.machine(t.Machine)
	if name == "" {
		return vault.Holder{}, fmt.Errorf("%w: its machine is not one of the configured machines", threads.ErrCredentialFinal)
	}
	return vault.Holder{Account: id, Machine: name, Thread: t.ID, Proc: proc}, nil
}

func (h hubCreds) Token(ctx context.Context, t agent.Thread, proc string) (string, int64, error) {
	hd, err := h.holder(t, proc)
	if err != nil {
		return "", 0, err
	}
	if h.refusal != nil {
		if msg := h.refusal(ctx, t); msg != "" {
			return "", 0, fmt.Errorf("%w: %s", threads.ErrCredentialFinal, msg)
		}
	} else if h.pooled != nil && !h.pooled(t.Owner) {
		return "", 0, fmt.Errorf("%w: the hub's accounts are the admin's; a team member's chat runs on its machine's own sign-in", threads.ErrCredentialFinal)
	}
	margin := credMarginFor(t.Agent).Milliseconds()
	ref := h.refresherFor(t.Agent)
	cred, err := h.v.Refresh(ctx, hd, margin, ref)
	if errors.Is(err, vault.ErrNotIssued) {
		// The first hand-over to this process, or the first since the hub
		// started.
		cred, err = h.v.Issue(ctx, hd, margin, ref)
	}
	switch {
	case errors.Is(err, vault.ErrNotFound):
		return "", 0, fmt.Errorf("%w: it was removed from Settings > Accounts", threads.ErrCredentialFinal)
	case errors.Is(err, vault.ErrNotGranted):
		return "", 0, fmt.Errorf("%w: it is not allowed on %s", threads.ErrCredentialFinal, hd.Machine)
	case errors.Is(err, vault.ErrNeedsSignIn):
		return "", 0, fmt.Errorf("%w: it needs a new sign-in", threads.ErrCredentialFinal)
	case errors.Is(err, vault.ErrInvalid):
		return "", 0, fmt.Errorf("%w: %v", threads.ErrCredentialFinal, err)
	case err != nil:
		return "", 0, err
	}
	token := cred.AccessToken
	if token == "" {
		token = cred.APIKey
	}
	return token, cred.ExpiresAt, nil
}

func (h hubCreds) DefaultAccount(agentKind, machineKey, owner string) string {
	if h.v == nil || (h.defaultFor == nil && h.pooled != nil && !h.pooled(owner)) {
		return ""
	}
	name := h.machine(machineKey)
	if name == "" {
		return ""
	}
	for _, in := range h.v.For(agentKind, name) {
		if h.defaultFor != nil && !h.defaultFor(owner, in.Owner) {
			continue // the hub's for an admin; a person's own for them
		}
		if in.State != vault.StateNeedsSignIn {
			return agent.HubAccountPrefix + in.ID
		}
	}
	return ""
}

func (h hubCreds) Release(t agent.Thread, proc string) {
	if hd, err := h.holder(t, proc); err == nil {
		h.v.Release(hd)
	}
}

// mcpBridge hands the thread manager's MCP calls to the Chat, made after
// the manager; its guarded answers too.
type mcpBridge struct{ get func() *httpapi.Chat }

func (b mcpBridge) HandleMCP(ctx context.Context, t agent.Thread, payload json.RawMessage) json.RawMessage {
	c := b.get()
	if c == nil {
		return nil
	}
	return c.HandleMCP(ctx, t, payload)
}

func (b mcpBridge) HandleMCPGuarded(ctx context.Context, t agent.Thread, payload json.RawMessage) (json.RawMessage, func() (func(), bool)) {
	c := b.get()
	if c == nil {
		return nil, nil
	}
	return c.HandleMCPGuarded(ctx, t, payload)
}

// embedderFromEnv is the memory's embedder from PAPAYA_EMBED_URL (and
// PAPAYA_EMBED_MODEL; PAPAYA_EMBED_TRUST names the URL's host when it is on
// a private network, the operator's approval: memory.NewHTTPEmbedder), nil
// when unset.
func embedderFromEnv() memory.Embedder {
	u := strings.TrimSpace(os.Getenv("PAPAYA_EMBED_URL"))
	if u == "" {
		return nil
	}
	e, err := memory.NewHTTPEmbedder(u, strings.TrimSpace(os.Getenv("PAPAYA_EMBED_MODEL")), strings.TrimSpace(os.Getenv("PAPAYA_EMBED_TRUST")))
	if err != nil {
		log.Printf("chat: PAPAYA_EMBED_URL: %v; the Conductor's memory searches by keyword only", err)
		return nil
	}
	return e
}

// GatewayFor is threads.GatewayResolver: the base URL of the gateway a hub
// account's key is for.
func (h hubCreds) GatewayFor(account string) string {
	id, ok := agent.HubAccountID(account)
	if !ok || h.v == nil {
		return ""
	}
	return vault.GatewayURL(h.v.Gateway(id))
}
