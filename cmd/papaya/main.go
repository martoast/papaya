// Command papaya serves a web terminal on a tailnet and SSHes out to tailnet
// hosts.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"github.com/martoast/papaya/internal/update"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/chatwire"
	"github.com/martoast/papaya/internal/config"
	"github.com/martoast/papaya/internal/httpapi"
	"github.com/martoast/papaya/internal/hub"
	"github.com/martoast/papaya/internal/setup"
	"github.com/martoast/papaya/internal/sshx"
	chatstore "github.com/martoast/papaya/internal/store"
	"github.com/martoast/papaya/internal/themes"
	"github.com/martoast/papaya/internal/threads"
	"github.com/martoast/papaya/internal/tlsx"
	"github.com/martoast/papaya/internal/transcribe"
	"github.com/martoast/papaya/internal/tsnode"
	"github.com/martoast/papaya/internal/version"
	"github.com/martoast/papaya/internal/voice"
	"github.com/martoast/papaya/web"
)

func main() {
	// The operator's commands on the hub host come before the server's flags.
	if len(os.Args) > 1 && os.Args[1] == "chat-enrol-code" {
		os.Exit(enrolCodeCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "chat-machine" {
		os.Exit(machineCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "chat-thread" {
		os.Exit(threadCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "voice-calls" {
		os.Exit(voiceCallsCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && os.Args[1] == "accounts" {
		os.Exit(accountsCommand(os.Args[2:], os.Stdout, os.Stderr))
	}
	var (
		addr        = flag.String("addr", ":80", "tailnet listen address")
		verbose     = flag.Bool("verbose", false, "log verbose tailscale backend output")
		showVersion = flag.Bool("version", false, "print papaya version and exit")
	)
	flag.Parse()
	if *showVersion {
		fmt.Println(version.Version)
		return
	}

	log.SetFlags(log.LstdFlags | log.Lmsgprefix)
	log.SetPrefix("papaya: ")

	if err := run(*addr, *verbose); err != nil {
		log.Printf("fatal: %v", err)
		os.Exit(1)
	}
}

// ownerWait is how long, and how often, start-up asks the tailnet for this
// node's owner while its status does not say yet. after is the clock
// (time.After), injectable for tests.
type ownerWait struct {
	every, bound time.Duration
	after        func(time.Duration) <-chan time.Time
}

var defaultOwnerWait = ownerWait{every: 500 * time.Millisecond, bound: 15 * time.Second, after: time.After}

var (
	errTaggedNode = errors.New("this papaya node is tagged, so it belongs to no person and " +
		"cannot default to its owner: set PAPAYA_ALLOWED_USERS (or PAPAYA_ALLOWED_TAGS)")
	errOwnerUnknown = errors.New("the tailnet did not say who owns this papaya node, so it " +
		"cannot default to its owner: try again, or set PAPAYA_ALLOWED_USERS (or PAPAYA_ALLOWED_TAGS)")
)

// resolveOwner reads the login of the person this node belongs to.
//
// Right after the node comes up, its status may not list its owner yet: the
// first start of a new image once exited here as "tagged", and the restart
// that followed found the owner with the same node. So the status is asked
// again, every w.every for up to w.bound, until it settles the question
// (tsnode.OwnerKnown): an owner, or tags (a tagged node belongs to no person,
// which no wait changes, so it is decided at once). A status that never
// settles it ends the wait with errOwnerUnknown when only the owner may use
// papaya; otherwise papaya goes on without an owner, as with a tagged node.
func resolveOwner(ctx context.Context, read func(context.Context) (string, bool, error), ownerOnly bool, w ownerWait) (string, error) {
	var waited time.Duration
	for {
		owner, known, err := read(ctx)
		if err != nil {
			return "", fmt.Errorf("read tailnet owner: %w", err)
		}
		if known || waited >= w.bound {
			if waited > 0 {
				if known {
					log.Printf("the tailnet named this node's owner after %s", waited)
				} else {
					log.Printf("the tailnet did not name this node's owner within %s", waited)
				}
			}
			switch {
			case !ownerOnly || owner != "":
				return owner, nil
			case known:
				return "", errTaggedNode
			default:
				return "", errOwnerUnknown
			}
		}
		select {
		case <-ctx.Done():
			return "", fmt.Errorf("read tailnet owner: %w", ctx.Err())
		case <-w.after(w.every):
		}
		waited += w.every
	}
}

func run(addr string, verbose bool) error {
	// Validate before touching the network: a node that has already joined the
	// tailnet with a bad config is worse than one that never started.
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("configuration invalid:\n%w", err)
	}
	if len(cfg.AllowedHosts) > 0 {
		log.Printf("hosts restricted to: %s", strings.Join(cfg.AllowedHosts, ", "))
	} else if cfg.OwnerOnly() {
		// A personal install: reaching any of your own machines is the point.
		log.Printf("hosts: any machine on your tailnet (set PAPAYA_ALLOWED_HOSTS to restrict)")
	} else {
		log.Printf("WARNING: PAPAYA_ALLOWED_HOSTS is unset — any tailnet host the ACL permits can be reached")
	}
	if len(cfg.AllowedSSHUsers) > 0 {
		log.Printf("remote users restricted to: %s", strings.Join(sortedKeys(cfg.AllowedSSHUsers), ", "))
	} else {
		log.Printf("remote users: any (set PAPAYA_ALLOWED_SSH_USERS to restrict)")
	}

	if cfg.InsecureSkipHostKey {
		log.Printf("WARNING: PAPAYA_INSECURE_SKIP_HOST_KEY is enabled — host keys are NOT verified")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// With an auth key, joining is automatic and a stall is a fault. Without
	// one, papaya waits for its owner to open the sign-in link, however long
	// that takes.
	startCtx, cancelStart := context.WithCancel(ctx)
	if cfg.AuthKey != "" {
		startCtx, cancelStart = context.WithTimeout(ctx, 2*time.Minute)
	} else {
		log.Printf("no TS_AUTHKEY: waiting for you to sign in to Tailscale (link below)")
	}
	defer cancelStart()

	node, err := tsnode.Start(startCtx, cfg, verbose)
	if err != nil {
		return err
	}
	defer node.Close()

	// Who may use papaya. With no list configured, only the person whose
	// tailnet account papaya was signed in with — never everyone.
	allowedUsers := cfg.AllowedUsers
	owner, err := resolveOwner(ctx, node.OwnerStatus, cfg.OwnerOnly(), defaultOwnerWait)
	if err != nil {
		return err
	}
	if cfg.OwnerOnly() {
		allowedUsers = map[string]bool{owner: true}
		log.Printf("access: only %s (the account papaya is signed in with)", owner)
	}

	// The setup screen's choices, papaya's own SSH key, and the host keys it
	// has been told to trust all live in the state directory.
	store, err := setup.Open(cfg.SettingsPath())
	if err != nil {
		return fmt.Errorf("read %s: %w", cfg.SettingsPath(), err)
	}
	keyPath := cfg.KeyPath
	if keyPath == "" {
		keyPath = cfg.GeneratedKeyPath()
	}
	publicKey, err := sshx.EnsureKey(keyPath)
	if err != nil {
		return fmt.Errorf("papaya's SSH key at %s: %w", keyPath, err)
	}

	sshCfg := sshx.Config{
		UseTailscaleSSH:     cfg.UseTailscaleSSH,
		KeyPath:             keyPath,
		KnownHostsPath:      cfg.KnownHostsPath,
		TrustedHostsPath:    cfg.TrustedHostsPath(),
		TailnetHostKeys:     node.PeerSSHHostKeys,
		InsecureSkipHostKey: cfg.InsecureSkipHostKey,
		UploadDir:           cfg.UploadDir,
		DialTimeout:         10 * time.Second,
	}
	pool := sshx.NewPool(node, sshCfg)
	defer pool.CloseAll()

	h := hub.New(pool, hub.Options{
		MaxSessions: cfg.MaxSessions,
		UploadDir:   cfg.UploadDir,
		DetachedTTL: cfg.DetachedTTL,
		Tmux:        cfg.Tmux,
	})
	if cfg.Tmux {
		log.Printf("tmux enabled: sessions persist on the remote host across restarts")
	}
	defer h.CloseAll("server shutting down")

	// Tabs survive papaya restarts and updates: the list is kept in the state
	// directory and every tab is recreated, with its id, attached to its tmux
	// workspace again. Browsers that were open just reconnect.
	if cfg.Tmux {
		tabsPath := filepath.Join(cfg.StateDir, "sessions.json")
		if n, err := h.RestoreSessions(tabsPath); err != nil {
			log.Printf("restore tabs from %s: %v", tabsPath, err)
		} else if n > 0 {
			log.Printf("restored %d tab(s) from before the restart", n)
		}
		go h.RunPersist(ctx, tabsPath, 3*time.Second)
	}

	go h.RunReaper(ctx, time.Minute)

	// Voice: the key comes from the environment, or from the app (saved in the
	// state directory). The client always exists so the app can turn it on.
	voiceKeyPath := filepath.Join(cfg.StateDir, "openai-key")
	voiceKey := cfg.OpenAIAPIKey
	if voiceKey == "" {
		voiceKey = httpapi.LoadVoiceKey(voiceKeyPath)
	}
	transcriber := transcribe.New(transcribe.Options{
		APIKey:    voiceKey,
		BaseURL:   cfg.OpenAIBaseURL,
		Model:     cfg.TranscribeModel,
		Languages: cfg.TranscribeLangs,
		Keywords:  cfg.TranscribeWords,
	})
	if transcriber.Enabled() {
		log.Printf("voice transcription enabled (model %s)", cfg.TranscribeModel)
	} else {
		log.Printf("voice transcription off: tap the mic in the app to turn it on")
	}

	// Account precedence: "user@host" in PAPAYA_HOSTS, then the account chosen
	// in the setup screen, then PAPAYA_SSH_USER.
	userForHost := setup.AccountResolver(cfg.ExplicitUserForHost, store.UserFor, cfg.SSHUser)

	// Team members are matched only for callers who are not admins, and only
	// ever get their own tabs on their own machines (see internal/httpapi/scope.go).
	auth := tsnode.NewAuth(node.LocalClient(), allowedUsers, cfg.AllowedTags)
	auth.SetMembers(store.MemberOf)

	api := httpapi.NewWithTranscriber(h,
		auth,
		node, web.Assets(), transcriber, httpapi.Options{
			UIReleases: os.Getenv("PAPAYA_UI_RELEASES"),
			DefaultSSHUser:     cfg.SSHUser,
			StaticHosts:        append(append([]string(nil), cfg.Hosts...), store.Hosts()...),
			MaxUploadBytes:     cfg.MaxUploadBytes,
			MaxAudioBytes:      cfg.MaxAudioBytes,
			MaxSessions:        cfg.MaxSessions,
			Hostname:           cfg.Hostname,
			HostAllowed:        cfg.HostAllowed,
			SSHUserAllowed:     cfg.SSHUserAllowed,
			SSHUserForHost:     userForHost,
			VoiceKeyPath:       voiceKeyPath,
			VoiceKeyFromEnv:    cfg.OpenAIAPIKey != "",
			Update:             updateChecker(ctx),
			PeerStatusCacheTTL: 3 * time.Second,
		})

	https := &httpsState{}
	selfName := func() string {
		name, _, _ := strings.Cut(node.DNSName(context.Background()), ".")
		if name == "" {
			name = cfg.Hostname
		}
		return name
	}
	api.EnableSetup(httpapi.SetupDeps{
		Store:          store,
		Peers:          node,
		Dialer:         node,
		SSH:            sshCfg,
		PublicKey:      publicKey,
		Owner:          func() string { return owner },
		HTTPS:          func() httpapi.HTTPSState { return https.get(node) },
		SSHUserAllowed: cfg.SSHUserAllowed,
		Self:           selfName,
	})

	// Themes: colours and animated backdrops, written by agents with
	// papaya-theme and kept in the state directory.
	themeStore, err := themes.Open(filepath.Join(cfg.StateDir, "themes"))
	if err != nil {
		return fmt.Errorf("themes: %w", err)
	}
	api.EnableThemes(themeStore)

	// Chat, only when switched on: without PAPAYA_CHAT=1 none of it exists.
	// Its connections to machines come from the same pool as the terminals',
	// each checked against the machine's verified identity. Deferred after
	// the hub and the pool, so it closes before them: on shutdown the server
	// stops accepting first (srv.Shutdown below), then chat closes its
	// sockets, its thread manager (agents keep running on their machines)
	// and its store.
	chatEnabled, closeChat, err := enableChat(ctx, cfg, api, store, owner, pool)
	if err != nil {
		return err
	}
	defer closeChat()
	if chatEnabled != nil {
		// Linked Papayas: calls to another person's hub go over this hub's
		// own tailnet node, and the node that answers is checked (WhoIs).
		chatEnabled.Chat.EnableFederation(httpapi.FederationDeps{
			Dial:  node.DialContext,
			WhoIs: node.LocalClient(),
			// The address another hub calls: always the tailnet name over
			// HTTPS (a link is made only to one), whatever the page uses.
			Self: func() (string, string) {
				u := ""
				if dns := node.DNSName(context.Background()); dns != "" {
					u = "https://" + dns
				}
				return u, owner
			},
		})
		closeOp, err := startOperatorSocket(cfg.StateDir, api)
		if err != nil {
			log.Printf("WARNING: operator socket not started: %v", err)
		} else {
			defer closeOp()
		}
	}

	// The listener is the tsnet one, never net.Listen. This is what keeps the
	// terminal off the host's LAN.
	//
	// TLS matters beyond encryption here: browsers only expose the microphone in
	// a secure context, so voice input requires it. The certificate comes from
	// Tailscale, which needs HTTPS enabled for the tailnet.
	scheme, listenAddr := "http", addr
	if cfg.TLS {
		scheme = "https"
		if listenAddr == ":80" {
			listenAddr = ":443"
		}
	}

	srv := &http.Server{
		Handler:           https.redirect(api.Handler()),
		ReadHeaderTimeout: 15 * time.Second,
		// No WriteTimeout: it would kill long-lived WebSockets.
		IdleTimeout: 120 * time.Second,
	}
	// Event streams are ordinary requests that Shutdown would wait for until
	// its deadline (10 s, then docker kills the process): every open browser
	// held one, so every deploy waited 10 s. They end as shutdown starts.
	srv.RegisterOnShutdown(api.CloseEvents)
	errCh := make(chan error, 2)
	serve := func(ln net.Listener, url string) {
		log.Printf("serving on tailnet at %s", url)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}

	var ln net.Listener
	var customName string // the name on a certificate you supplied
	switch {
	case cfg.TLSAuto:
		// Plain HTTP on the tailnet always, so papaya is reachable however
		// the tailnet is set up; HTTPS as well as soon as the tailnet offers
		// a certificate. Once HTTPS is up, page loads over HTTP are sent to it.
		plain, err := node.Listen("tcp", addr)
		if err != nil {
			return fmt.Errorf("tailnet listen %s: %w", addr, err)
		}
		dns := node.DNSName(ctx)
		host := dns
		if host == "" {
			if ip4, _ := node.TailscaleIPs(); ip4.IsValid() {
				host = ip4.String()
			}
		}
		go serve(plain, "http://"+host)

		if https.tryStart(ctx, node, serve) {
			announce(https.get(node).URL, "")
		} else {
			announce("http://"+host, "HTTPS is off for your tailnet. The page shows how to turn it on.")
			go https.keepTrying(ctx, node, serve)
		}
		goto running

	case cfg.TLS && cfg.TLSCert != "":
		// A certificate you supply, which is what allows a custom domain:
		// Tailscale only issues for names inside your tailnet's ts.net domain.
		reloader, err := tlsx.New(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return err
		}
		names, notAfter := reloader.Leaf()
		if len(names) > 0 {
			customName = names[0]
		}
		log.Printf("serving your own certificate for %v (expires %s)",
			names, notAfter.Format("2006-01-02"))

		// Still the tsnet listener: the certificate changes who the page claims
		// to be, not who can reach it.
		raw, err := node.Listen("tcp", listenAddr)
		if err != nil {
			return fmt.Errorf("tailnet listen %s: %w", listenAddr, err)
		}
		ln = tls.NewListener(raw, reloader.TLSConfig())

	case cfg.TLS:
		// Pay the issuance cost here rather than in the first visitor's browser.
		certCtx, cancelCert := context.WithTimeout(ctx, 90*time.Second)
		err := node.EnsureCert(certCtx)
		cancelCert()
		if err != nil {
			log.Printf("WARNING: %v — the first HTTPS request will be slow and may time out", err)
		}

		ln, err = node.ListenTLS("tcp", listenAddr)
		if err != nil {
			return fmt.Errorf("tailnet TLS listen %s: %w "+
				"(enable HTTPS certificates for the tailnet at https://login.tailscale.com/admin/dns)",
				listenAddr, err)
		}

	default:
		ln, err = node.Listen("tcp", listenAddr)
		if err != nil {
			return fmt.Errorf("tailnet listen %s: %w", listenAddr, err)
		}
	}

	if cfg.TranscriptionEnabled() && !cfg.TLS && !cfg.TLSAuto {
		log.Printf("WARNING: voice transcription is configured but TLS is off. " +
			"Browsers block microphone access outside a secure context, so the " +
			"microphone will not work. Set PAPAYA_TLS=true.")
	}

	if scheme == "https" {
		https.markOn(node)
	}
	go serve(ln, fmt.Sprintf("%s://%s%s", scheme, cfg.Hostname, listenAddr))
	switch dns := node.DNSName(ctx); {
	case customName != "":
		https.setURL("https://" + customName)
		announce("https://"+customName, "")
	case dns != "":
		announce(scheme+"://"+dns, "")
	}

running:
	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Printf("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("graceful shutdown: %v", err)
	}

	// A tab closed moments ago may still be tearing down its remote tmux
	// session. Exiting now would abandon it and leave the shell running on the
	// target host, which is the leak this cleanup exists to prevent. Each
	// teardown is individually bounded, so this cannot wait indefinitely.
	h.WaitForCleanup()
	return nil
}

// enableChat turns chat on when cfg asks for it, through the same wiring the
// end-to-end tests use (internal/chatwire): the store under the state
// directory, the runner client whose every connection is checked by
// Chat.DialTarget (pool is where they come from), the thread manager, and the
// chat routes and socket; then the threads that were working are resumed,
// after start-up verification has begun. When cfg does not ask for chat it
// does nothing at all: no route, no store, no file, no runner client (the
// returned *chatwire.Chat is nil). It records owner, the login Papaya was signed in with, as the login enrolment codes
// are bound to. The returned function closes what was opened.
func enableChat(ctx context.Context, cfg *config.Config, api *httpapi.Server, settings *setup.Store, owner string, pool chatwire.Dialer) (*chatwire.Chat, func(), error) {
	if !cfg.Chat {
		return nil, func() {}, nil
	}
	idle := cfg.ChatIdleClose
	if idle == 0 {
		idle = -1 // PAPAYA_CHAT_IDLE_CLOSE=0: never close an idle agent
	}
	chat, err := chatwire.Open(chatwire.Options{
		StateDir:       cfg.StateDir,
		RunnerBinDir:   cfg.RunnerBinDir,
		Targets:        pool,
		ChatMachines:   cfg.ChatMachines,
		IdleCloseAfter: idle,
		// Off unless PAPAYA_CHAT_LINKED_TERMINAL=1: for testing only.
		LinkedTerminal: cfg.ChatLinkedTerminal,
		// PAPAYA_CHAT_DELETE=1 or 0 overrides the deletion switch.
		DeleteThread: cfg.ChatDelete,
		// PAPAYA_CHAT_TOOLS=0 turns off agents' Papaya tools (agent-to-agent).
		NoPapayaTools:           os.Getenv("PAPAYA_CHAT_TOOLS") == "0",
		Voice:                   liveVoice(os.Getenv("PAPAYA_LIVE_KEY_FILE")),
		Codex:                   cfg.ChatCodex,
		Gemini:                  cfg.ChatGemini,
		Accounts:                cfg.ChatAccounts,
		GeminiOAuthClientID:     cfg.GeminiOAuthClientID,
		GeminiOAuthClientSecret: cfg.GeminiOAuthClientSecret,
		// Off unless PAPAYA_CHAT_ATTACHMENTS=1.
		AttachmentsOn: cfg.ChatAttachments,
	})
	if err != nil {
		return nil, nil, err
	}
	if err := chat.Start(ctx, api); err != nil {
		chat.Close()
		return nil, nil, err
	}
	log.Printf("chat enabled: store in %s, runner binaries from %s", filepath.Dir(cfg.ChatDBPath()), cfg.RunnerBinDir)
	if settings != nil {
		if owner != "" {
			if err := settings.SetBootstrapOwner(owner); err != nil {
				log.Printf("chat: record the owner for enrolment codes: %v", err)
			}
		}
		if !settings.BootstrapConsumed() {
			// The code itself is never printed by the server: only the
			// operator command shows it, on its own terminal.
			tsnode.PrintBox([]string{
				"To answer your agents' approvals from your phone, enrol it first.",
				"On this host, run:",
				"",
				"    papaya chat-enrol-code",
				"",
				"and enter the code it prints on the phone, in Papaya.",
			})
		}
	}
	return chat, func() {
		if err := chat.Close(); err != nil {
			log.Printf("chat: close: %v", err)
		}
	}, nil
}

// enrolCodeCommand is `papaya chat-enrol-code [-login L] [-ttl D]`, run by an
// operator on the hub host: it issues one single-use enrolment code, bound
// to a login (by default the one Papaya was signed in with), records that in
// the audit trail, and prints the code on its own standard output. It is the
// only way to enrol a first device, and the recovery when the last enrolled
// device is lost. Nothing over HTTP can do it.
func enrolCodeCommand(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("chat-enrol-code", flag.ContinueOnError)
	fs.SetOutput(stderr)
	login := fs.String("login", "", "the tailnet login the code is for (default: the login Papaya was signed in with)")
	ttl := fs.Duration("ttl", setup.ProofTTL, "how long the code stays valid")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration invalid:\n%v\n", err)
		return 1
	}
	code, who, err := issueEnrolCode(cfg.StateDir, *login, *ttl, time.Now())
	if err != nil {
		fmt.Fprintf(stderr, "papaya chat-enrol-code: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "Enrolment code for %s, valid once for %s:\n\n    %s\n\n"+
		"Enter it in Papaya on the device to enrol, signed in as %s.\n", who, ttl.String(), code, who)
	return 0
}

// issueEnrolCode issues an enrolment code for login (or the recorded owner)
// under stateDir, and audits it. A code whose issue cannot be audited is
// withdrawn.
func issueEnrolCode(stateDir, login string, ttl time.Duration, now time.Time) (code, who string, err error) {
	settingsPath := filepath.Join(stateDir, "settings.json")
	who = strings.TrimSpace(login)
	if who == "" {
		if who, err = setup.ReadBootstrapOwner(settingsPath); err != nil {
			return "", "", fmt.Errorf("read %s: %w", settingsPath, err)
		}
		if who == "" {
			return "", "", errors.New("no login is recorded for this Papaya yet (start it with chat on once, or pass -login)")
		}
	}
	proofPath := setup.ProofPathFor(settingsPath)
	if code, err = setup.IssueProof(proofPath, who, ttl, now); err != nil {
		return "", "", err
	}
	root, err := filepath.Abs(stateDir)
	if err == nil {
		var st *chatstore.SQLite
		st, err = chatstore.OpenSQLiteWithOptions(filepath.Join(root, "chat", "papaya.db"), chatstore.SQLiteOptions{TrustedRoot: root})
		if err == nil {
			err = st.AppendAudit(context.Background(), chatstore.AuditEntry{
				At: now.UnixMilli(), Actor: "operator", Role: "operator", Action: "device.enrol.code.issue", Target: who, Outcome: "ok",
			})
			st.Close()
		}
	}
	if err != nil {
		os.Remove(proofPath)
		return "", "", fmt.Errorf("record the code in the audit trail (so none was issued): %w", err)
	}
	return code, who, nil
}

// machineCommand is `papaya chat-machine accept|remove NAME...`, run by an
// operator on the hub host. It is the way out when approvals are paused
// because a machine cannot be verified (after a restart every machine is
// verified again before approvals resume, and while they are paused no
// session can be confirmed, so nothing over HTTP that needs one can fix it):
// remove takes a setup machine out of use; accept records what answers for
// it now as its identity. Each queues a request that the hub applies, as an
// audited policy change, on its next verification pass: at start, on the
// periodic check, or when an admin asks for a check
// (POST /api/chat/machines/verify).
func machineCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || (args[0] != httpapi.OperatorAccept && args[0] != httpapi.OperatorRemove) {
		fmt.Fprintln(stderr, "usage: papaya chat-machine accept|remove NAME...")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration invalid:\n%v\n", err)
		return 1
	}
	return queueMachineRequests(cfg.StateDir, args[0], args[1:], time.Now(), stdout, stderr)
}

// queueMachineRequests queues one request per machine under stateDir.
func queueMachineRequests(stateDir, action string, machines []string, now time.Time, stdout, stderr io.Writer) int {
	for _, m := range machines {
		if _, err := httpapi.QueueMachineRequest(stateDir, action, m, now); err != nil {
			fmt.Fprintf(stderr, "papaya chat-machine: %s: %v\n", m, err)
			return 1
		}
		fmt.Fprintf(stdout, "Queued: %s %s.\n", action, m)
	}
	fmt.Fprintln(stdout, "Papaya applies it at its next machine check: restart Papaya to apply it now, or it is applied within 10 minutes.")
	return 0
}

// threadCommand is `papaya chat-thread forget THREAD...`, run by an operator
// on the hub host. It is the way out for a thread whose deletion waits on a
// machine that will not come back (unreachable, retired, reinstalled):
// forget records, in the audit trail, the operator's request to forget the
// thread's runner on its machine and delete the thread's records. The hub
// applies it at the deletion's next attempt (it retries at least every two
// minutes, at once when the owner deletes the thread again, and at start):
// it skips the machine's steps, releases the account claim and deletes the
// records. Whatever still runs on that machine for the thread (an agent, its
// runner, their files) is no longer known to Papaya and must be dealt with
// on the machine by hand. Only a thread whose deletion was asked for can be
// forgotten.
func threadCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) < 2 || args[0] != "forget" {
		fmt.Fprintln(stderr, "usage: papaya chat-thread forget THREAD...")
		return 2
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(stderr, "configuration invalid:\n%v\n", err)
		return 1
	}
	return forgetThreads(cfg.StateDir, args[1:], time.Now(), stdout, stderr)
}

// forgetThreads records the operator's forget request for each thread under
// stateDir.
func forgetThreads(stateDir string, ids []string, now time.Time, stdout, stderr io.Writer) int {
	root, err := filepath.Abs(stateDir)
	if err != nil {
		fmt.Fprintf(stderr, "papaya chat-thread: %v\n", err)
		return 1
	}
	st, err := chatstore.OpenSQLiteWithOptions(filepath.Join(root, "chat", "papaya.db"), chatstore.SQLiteOptions{TrustedRoot: root})
	if err != nil {
		fmt.Fprintf(stderr, "papaya chat-thread: open the chat store: %v\n", err)
		return 1
	}
	defer st.Close()
	ctx := context.Background()
	for _, id := range ids {
		t, err := st.GetThread(ctx, id)
		if errors.Is(err, chatstore.ErrNotFound) {
			fmt.Fprintf(stderr, "papaya chat-thread: %s: no such thread (already deleted?)\n", id)
			return 1
		}
		if err != nil {
			fmt.Fprintf(stderr, "papaya chat-thread: %s: %v\n", id, err)
			return 1
		}
		if t.DeletingAt == 0 {
			fmt.Fprintf(stderr, "papaya chat-thread: %s is not being deleted: delete it in Papaya first; only a deletion that waits can be forgotten\n", id)
			return 1
		}
		if err := st.AppendAudit(ctx, chatstore.AuditEntry{
			At: now.UnixMilli(), Actor: "operator", Role: "operator", Action: threads.AuditDeleteForget,
			ThreadID: id, Target: t.Machine, Outcome: threads.OutcomeRequested,
		}); err != nil {
			fmt.Fprintf(stderr, "papaya chat-thread: %s: record the request in the audit trail: %v\n", id, err)
			return 1
		}
		machine := t.MachineName
		if machine == "" {
			machine = t.Machine
		}
		fmt.Fprintf(stdout, "Recorded: forget the runner of %s on %s and delete its records.\n", id, machine)
	}
	fmt.Fprintln(stdout, "Papaya applies it at the deletion's next attempt: within two minutes, at once if the thread is deleted again in Papaya, or at its next start. Anything still running for the thread on that machine is no longer tracked; stop it there by hand.")
	return 0
}

// sortedKeys returns map keys in a stable order for logging.
func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// announce prints the address papaya can be opened at, framed so it stands
// out from the log.
func announce(url, note string) {
	lines := []string{
		"Papaya is running. Open it from any device on your tailnet:",
		"",
		"    " + url,
	}
	if note != "" {
		lines = append(lines, "", note)
	}
	tsnode.PrintBox(lines)
}

// httpsState tracks whether HTTPS is serving, for the automatic mode and for
// the setup screen's hint.
type httpsState struct {
	mu  sync.Mutex
	on  bool
	url string
}

func (h *httpsState) markOn(node *tsnode.Node) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.on = true
	if d := node.CertDomains(); len(d) > 0 {
		h.url = "https://" + d[0]
	}
}

func (h *httpsState) setURL(url string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.url = url
}

func (h *httpsState) get(node *tsnode.Node) httpapi.HTTPSState {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := httpapi.HTTPSState{On: h.on, URL: h.url, Available: len(node.CertDomains()) > 0}
	if !h.on {
		if dns := node.DNSName(context.Background()); dns != "" {
			st.URL = "http://" + dns
		}
	}
	return st
}

// tryStart serves HTTPS if the tailnet offers a certificate now.
func (h *httpsState) tryStart(ctx context.Context, node *tsnode.Node, serve func(net.Listener, string)) bool {
	domains := node.CertDomains()
	if len(domains) == 0 {
		return false
	}
	certCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	err := node.EnsureCert(certCtx)
	cancel()
	if err != nil {
		log.Printf("tls: %v — staying on HTTP for now, will retry", err)
		return false
	}
	ln, err := node.ListenTLS("tcp", ":443")
	if err != nil {
		log.Printf("tls: listen :443: %v — staying on HTTP for now, will retry", err)
		return false
	}
	h.markOn(node)
	go serve(ln, "https://"+domains[0])
	return true
}

// keepTrying checks every so often whether HTTPS has been switched on for the
// tailnet, and starts serving it when it has — no restart needed.
func (h *httpsState) keepTrying(ctx context.Context, node *tsnode.Node, serve func(net.Listener, string)) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(15 * time.Second):
		}
		if h.tryStart(ctx, node, serve) {
			log.Printf("HTTPS is now on: %s", h.get(node).URL)
			return
		}
	}
}

// redirect sends page loads that arrive over HTTP to the HTTPS address once it
// is serving. Only top-level navigations: an API call or a WebSocket from a
// page still open on the HTTP address keeps working until it reloads.
func (h *httpsState) redirect(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		on, url := h.on, h.url
		h.mu.Unlock()
		if on && url != "" && r.TLS == nil && r.Method == http.MethodGet &&
			r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.URL.Path != "/healthz" {
			http.Redirect(w, r, url+r.URL.RequestURI(), http.StatusTemporaryRedirect)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// liveVoice is the GPT-Live voice driver when a key file is set
// (PAPAYA_LIVE_KEY_FILE, mounted read-only); nil leaves voice calls off.
func liveVoice(keyFile string) voice.Driver {
	if keyFile == "" {
		return nil
	}
	return &voice.Live{KeyFile: keyFile, Model: os.Getenv("PAPAYA_LIVE_MODEL"), Voice: os.Getenv("PAPAYA_LIVE_VOICE")}
}

// updateChecker looks for newer Papaya releases for the admin's notice;
// PAPAYA_UPDATE_CHECK=off (or 0, false) never asks GitHub.
func updateChecker(ctx context.Context) interface{ Status() update.Status } {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("PAPAYA_UPDATE_CHECK"))) {
	case "off", "0", "false", "no":
		return nil
	}
	c := &update.Checker{Current: version.Version}
	c.Start(ctx)
	return c
}
