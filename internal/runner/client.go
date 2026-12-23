package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/sshx"
)

const (
	// defaultRemoteBinPath is a folder of Papaya's own, made 0700 at every
	// level it creates. ~/.local/bin is shared with the account's other
	// tools and commonly 0755 or 0775, which the install's rule (a private
	// parent, no ancestor writable by others) rightly refuses; a person must
	// not have to chmod their bin folder for chat to work (16-cutover.md F2).
	// A runner installed at the old place by an earlier build is not used
	// any more and can be deleted: running runners are found by their state
	// directory's sockets, which do not depend on where the binary is.
	defaultRemoteBinPath   = "$HOME/.local/share/papaya/bin/papaya-runner"
	defaultRemoteState     = "$HOME/.local/state/papaya"
	defaultWriteTimeout    = 35 * time.Second
	defaultStartTimeout    = 30 * time.Second
	defaultMaxPendingOpens = 4
	startProbeInterval     = 50 * time.Millisecond
)

var (
	// ErrWriteOutcomeUnknown is returned by Conn.Write when a write frame began
	// transport handoff and the context was cancelled, the deadline expired,
	// the stream closed, a malformed ack arrived, or the runner reported a
	// logged-only / post-stdin persistence failure. Callers must treat the
	// write outcome as unknown and reconcile from replay on the runner log
	// (docs/chat/12-review-resolutions.md R1).
	ErrWriteOutcomeUnknown = errors.New("runner: write outcome unknown; reconcile from replay")

	// ErrDuplicateWriteID is returned by Conn.Write when a write with the same
	// idempotency key is already in flight on this connection.
	ErrDuplicateWriteID = errors.New("runner: write id already in flight")

	// ErrTransportStalled is returned when a pooled SSH transport already has
	// MaxPendingOpens stalled session-open attempts in flight, preventing
	// unbounded goroutine and channel-open buildup.
	ErrTransportStalled = errors.New("runner: ssh transport stalled (max pending session opens reached)")
	// ErrSessionRefused is returned when the machine's SSH server takes no
	// further session on the connection.
	ErrSessionRefused = errors.New("the machine's SSH server refused another session (it may have too many open on one connection: MaxSessions); try again in a moment")
)

var safeThreadIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// AccountIdentity is the canonical effective OS identity on a machine, bound to
// the normalized machine identifier and normalized base-10 numeric UID from
// `id -u` so two SSH login aliases for the same OS account resolve to the same
// claim (docs/chat/12-review-resolutions.md T3). Note: higher layers (B7) must
// supply one authenticated machine identity for name/address aliases when
// binding account claims.
type AccountIdentity struct {
	Machine string
	UID     string
}

type idCacheKey struct {
	machine string
	user    string
}

type idCacheEntry struct {
	client *ssh.Client
	id     AccountIdentity
}

// TransportAcquirer acquires an authenticated, identity-verified *ssh.Client
// for a Target and registers death notifications for transport-bound caches
// and per-transport open limits. Callers such as B7 supply an implementation
// backed by their checked connection handle so runner operations never dial by
// unverified hostname.
type TransportAcquirer interface {
	Acquire(ctx context.Context, t Target) (*ssh.Client, func(), error)
	AddOnDeath(fn sshx.DeathFunc) func()
}

type poolAcquirer struct {
	pool *sshx.Pool
}

func (p poolAcquirer) Acquire(ctx context.Context, t Target) (*ssh.Client, func(), error) {
	return p.pool.Acquire(ctx, t.Host, t.User)
}

func (p poolAcquirer) AddOnDeath(fn sshx.DeathFunc) func() {
	return p.pool.AddOnDeath(fn)
}

// SSHClientConfig configures an SSHClient backed by a caller-supplied
// TransportAcquirer (or fallback sshx.Pool). SSHClient never dials SSH
// connections by host name itself; all connections come from Acquirer/Pool.
type SSHClientConfig struct {
	// Acquirer supplies identity-verified SSH transports for all runner
	// operations (EnsureBinary, Start, Attach, List, Stop, RemoveState,
	// EffectiveIdentity, ResolveEffectiveIdentity). When nil, Pool is wrapped
	// as the default acquirer.
	Acquirer        TransportAcquirer
	Pool            *sshx.Pool
	ExpectedVersion string
	// RemoteBinPath is the path to papaya-runner on the remote host.
	// Defaults to "$HOME/.local/share/papaya/bin/papaya-runner".
	RemoteBinPath string
	// StateDir, when non-empty, is passed via --state-dir to papaya-runner and
	// used by RemoveState. Defaults to "$HOME/.local/state/papaya".
	StateDir string
	// BinaryProvider supplies the compiled papaya-runner binary for (goos, goarch)
	// when EnsureBinary needs to upload or upgrade the remote binary.
	BinaryProvider func(goos, goarch string) ([]byte, error)
	WriteTimeout   time.Duration
	// StartTimeout bounds how long Start waits for SSH session/exec setup and
	// for papaya-runner to report ready (defaults to 30 s).
	StartTimeout time.Duration
	// MaxPendingOpens caps concurrent in-flight SSH NewSession calls per
	// transport (defaults to 4) so stalled session-open replies cannot
	// accumulate unbounded work.
	MaxPendingOpens int
}

// SSHClient implements Client by running papaya-runner subcommands over
// non-PTY SSH exec channels on caller-supplied SSH transports.
type SSHClient struct {
	cfg              SSHClientConfig
	acquirer         TransportAcquirer
	idMu             sync.Mutex
	idCache          map[idCacheKey]idCacheEntry
	openMu           sync.Mutex
	pendingOpens     map[*ssh.Client]int
	onFrameQueueFull func() // test-only hook invoked when sshConn.readLoop hits a full frame queue
}

var _ Client = (*SSHClient)(nil)

// NewSSHClient creates a Client backed by cfg.Acquirer (or cfg.Pool when
// cfg.Acquirer is nil).
func NewSSHClient(cfg SSHClientConfig) (*SSHClient, error) {
	acquirer := cfg.Acquirer
	if acquirer == nil {
		if cfg.Pool == nil {
			return nil, errors.New("runner: TransportAcquirer or sshx.Pool is required")
		}
		acquirer = poolAcquirer{pool: cfg.Pool}
	}
	if cfg.RemoteBinPath == "" {
		cfg.RemoteBinPath = defaultRemoteBinPath
	}
	if cfg.WriteTimeout <= 0 {
		cfg.WriteTimeout = defaultWriteTimeout
	}
	if cfg.StartTimeout <= 0 {
		cfg.StartTimeout = defaultStartTimeout
	}
	if cfg.MaxPendingOpens <= 0 {
		cfg.MaxPendingOpens = defaultMaxPendingOpens
	}
	c := &SSHClient{
		cfg:          cfg,
		acquirer:     acquirer,
		idCache:      make(map[idCacheKey]idCacheEntry),
		pendingOpens: make(map[*ssh.Client]int),
	}
	acquirer.AddOnDeath(func(_, _ string, dead *ssh.Client, _ error) {
		c.idMu.Lock()
		for k, v := range c.idCache {
			if v.client == dead {
				delete(c.idCache, k)
			}
		}
		c.idMu.Unlock()

		c.openMu.Lock()
		delete(c.pendingOpens, dead)
		c.openMu.Unlock()
	})
	return c, nil
}

func canonicalMachine(host string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// remotePathExpr formats a path that may start with "$HOME/" so $HOME expands
// safely in sh while everything after it is single-quoted.
func remotePathExpr(p string) string {
	if p == "$HOME" {
		return `"$HOME"`
	}
	if strings.HasPrefix(p, "$HOME/") {
		return `"$HOME/"` + shellQuote(strings.TrimPrefix(p, "$HOME/"))
	}
	return shellQuote(p)
}

func (c *SSHClient) runnerCmdPrefix() string {
	cmd := remotePathExpr(c.cfg.RemoteBinPath)
	if c.cfg.StateDir != "" {
		cmd += " --state-dir " + remotePathExpr(c.cfg.StateDir)
	}
	return cmd
}

func validateThreadID(threadID string) error {
	if !safeThreadIDRe.MatchString(threadID) || strings.Contains(threadID, "..") {
		return fmt.Errorf("runner: invalid thread id %q", threadID)
	}
	return nil
}

// execHandle wraps an owned *ssh.Session so timeout during sess.Start(cmd)
// immediately tears down that session channel without affecting other sessions
// (such as terminals) on the same pooled *ssh.Client.
type execHandle struct {
	sess           *ssh.Session
	stdin          io.WriteCloser
	stdout         io.Reader
	stderr         io.Reader
	writeMu        sync.Mutex
	stdinClosed    atomic.Bool
	closed         atomic.Bool
	stdinCloseOnce sync.Once
	closeOnce      sync.Once
}

func (e *execHandle) Stdout() io.Reader { return e.stdout }
func (e *execHandle) Stderr() io.Reader { return e.stderr }

func (e *execHandle) Write(b []byte) (int, error) {
	if e.closed.Load() || e.stdinClosed.Load() {
		return 0, errors.New("exec stdin closed")
	}
	e.writeMu.Lock()
	defer e.writeMu.Unlock()
	if e.closed.Load() || e.stdinClosed.Load() {
		return 0, errors.New("exec stdin closed")
	}
	return e.stdin.Write(b)
}

func (e *execHandle) CloseStdin() error {
	var err error
	e.stdinCloseOnce.Do(func() {
		e.stdinClosed.Store(true)
		e.writeMu.Lock()
		defer e.writeMu.Unlock()
		if !e.closed.Load() {
			err = e.stdin.Close()
		}
	})
	return err
}

func (e *execHandle) Wait() error { return e.sess.Wait() }

func (e *execHandle) Close() error {
	var err error
	e.closeOnce.Do(func() {
		e.closed.Store(true)
		e.stdinClosed.Store(true)
		err = e.sess.Close()
	})
	return err
}

func (c *SSHClient) acquireOpenSlot(client *ssh.Client) bool {
	c.openMu.Lock()
	defer c.openMu.Unlock()
	if c.pendingOpens[client] >= c.cfg.MaxPendingOpens {
		return false
	}
	c.pendingOpens[client]++
	return true
}

func (c *SSHClient) releaseOpenSlot(client *ssh.Client) {
	c.openMu.Lock()
	defer c.openMu.Unlock()
	if n := c.pendingOpens[client]; n <= 1 {
		delete(c.pendingOpens, client)
	} else {
		c.pendingOpens[client] = n - 1
	}
}

// PendingOpensForTest reports the number of in-flight NewSession attempts on
// the transport (exported for white-box/black-box tests verifying bounded work).
func (c *SSHClient) PendingOpens() int {
	c.openMu.Lock()
	defer c.openMu.Unlock()
	total := 0
	for _, n := range c.pendingOpens {
		total += n
	}
	return total
}

// openExecBounded opens a non-PTY SSH exec channel bounded by ctx:
//   - Phase 1 (client.NewSession): capped at MaxPendingOpens per *ssh.Client so
//     withheld session-open replies cannot pile up unbounded goroutines or
//     channel-open requests; existing terminals on the same transport stay alive,
//     and recovery happens when stalled replies drain or the pool's keepalive
//     tears down the dead transport.
//   - Phase 2 (sess.Start): once sess is owned, a ctx timeout immediately calls
//     sess.Close() to tear down that exec channel and unblock sess.Start cleanly
//     without disturbing other sessions on the same transport.
func (c *SSHClient) openExecBounded(ctx context.Context, client *ssh.Client, cmd string) (*execHandle, error) {
	if client == nil {
		return nil, errors.New("runner: ssh client is nil")
	}
	if cmd == "" {
		return nil, errors.New("runner: exec command is empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if !c.acquireOpenSlot(client) {
		return nil, ErrTransportStalled
	}

	type sessRes struct {
		sess *ssh.Session
		err  error
	}
	sessCh := make(chan sessRes, 1)
	go func() {
		sess, err := client.NewSession()
		c.releaseOpenSlot(client)
		sessCh <- sessRes{sess: sess, err: err}
	}()

	var sess *ssh.Session
	select {
	case r := <-sessCh:
		if r.err != nil {
			var refused *ssh.OpenChannelError
			if errors.As(r.err, &refused) {
				return nil, fmt.Errorf("%w: %w", ErrSessionRefused, r.err)
			}
			return nil, r.err
		}
		sess = r.sess
	case <-ctx.Done():
		go func() {
			if r := <-sessCh; r.err == nil && r.sess != nil {
				_ = r.sess.Close()
			}
		}()
		return nil, ctx.Err()
	}

	stdin, err := sess.StdinPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stdout, err := sess.StdoutPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}
	stderr, err := sess.StderrPipe()
	if err != nil {
		_ = sess.Close()
		return nil, err
	}

	// Own sess before sending the exec request: if ctx cancels while waiting
	// for exec acceptance, sess.Close() tears down only this channel and
	// unblocks sess.Start promptly.
	startCh := make(chan error, 1)
	go func() {
		startCh <- sess.Start(cmd)
	}()

	select {
	case err := <-startCh:
		if err != nil {
			_ = sess.Close()
			return nil, err
		}
	case <-ctx.Done():
		_ = sess.Close()
		<-startCh
		return nil, ctx.Err()
	}

	return &execHandle{
		sess:   sess,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}, nil
}

func (c *SSHClient) execCaptureOnClient(ctx context.Context, sshClient *ssh.Client, cmd string, stdin []byte) (stdout, stderr []byte, err error) {
	ex, err := c.openExecBounded(ctx, sshClient, cmd)
	if err != nil {
		return nil, nil, err
	}
	defer ex.Close()

	var outBuf, errBuf bytes.Buffer
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&outBuf, ex.Stdout())
	}()
	go func() {
		defer wg.Done()
		_, _ = io.Copy(&errBuf, ex.Stderr())
	}()

	// Cancel only this exec channel if ctx is cancelled while running.
	waitDone := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = ex.Close()
		case <-waitDone:
		}
	}()

	var writeErr error
	if len(stdin) > 0 {
		_, writeErr = ex.Write(stdin)
	}
	_ = ex.CloseStdin()

	waitErr := ex.Wait()
	close(waitDone)
	wg.Wait()
	if ctx.Err() != nil {
		return outBuf.Bytes(), errBuf.Bytes(), ctx.Err()
	}
	if waitErr != nil {
		return outBuf.Bytes(), errBuf.Bytes(), waitErr
	}
	if writeErr != nil {
		return outBuf.Bytes(), errBuf.Bytes(), writeErr
	}
	return outBuf.Bytes(), errBuf.Bytes(), nil
}

func (c *SSHClient) execCapture(ctx context.Context, t Target, cmd string, stdin []byte) (stdout, stderr []byte, err error) {
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	return c.execCaptureOnClient(ctx, sshClient, cmd, stdin)
}

type versionResp struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

func (c *SSHClient) probeVersionOnClient(ctx context.Context, sshClient *ssh.Client) (versionResp, error) {
	out, stderr, err := c.execCaptureOnClient(ctx, sshClient, c.runnerCmdPrefix()+" version", nil)
	if err != nil {
		return versionResp{}, fmt.Errorf("probe version: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var vr versionResp
	if err := json.Unmarshal(bytes.TrimSpace(out), &vr); err != nil {
		return versionResp{}, fmt.Errorf("parse version output %q: %w", strings.TrimSpace(string(out)), err)
	}
	return vr, nil
}

func normalizePlatform(unameS, unameM string) (goos, goarch string, err error) {
	switch strings.ToLower(strings.TrimSpace(unameS)) {
	case "linux":
		goos = "linux"
	case "darwin":
		goos = "darwin"
	default:
		return "", "", fmt.Errorf("runner: unsupported remote OS %q", strings.TrimSpace(unameS))
	}
	switch strings.ToLower(strings.TrimSpace(unameM)) {
	case "x86_64", "amd64":
		goarch = "amd64"
	case "aarch64", "arm64":
		goarch = "arm64"
	default:
		return "", "", fmt.Errorf("runner: unsupported remote arch %q", strings.TrimSpace(unameM))
	}
	return goos, goarch, nil
}

// EnsureBinary verifies that papaya-runner is installed on t at ExpectedVersion,
// atomically uploading it into a private, user-owned directory with a trusted
// ancestor chain using an exclusively created temp file (mktemp under umask
// 077, chmod 0700, mv -f) if missing or outdated. Existing non-regular-file
// destinations (such as directories or symlinks) are refused.
func (c *SSHClient) EnsureBinary(ctx context.Context, t Target) (string, error) {
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return "", err
	}
	defer release()
	return c.ensureBinaryOn(ctx, sshClient)
}

// Hold acquires a transport to t and keeps it until the returned release is
// called: the steps of one operation (a cold chat start's attach, provision
// and attach again) then share one connection instead of dialling each,
// while the pool still closes it at zero references, so no connection
// outlives the operation that held it (reviews/cold-hub-b2dbc3a.md).
// Every step still acquires (and checks) on its own.
func (c *SSHClient) Hold(ctx context.Context, t Target) (func(), error) {
	_, release, err := c.acquire(ctx, t) // with the runner-level gate guard
	if err != nil {
		return nil, err
	}
	return release, nil
}

// EnsureBinaryOn verifies that papaya-runner is installed on an already-dialed
// sshClient at ExpectedVersion, uploading it if missing or outdated.
func (c *SSHClient) EnsureBinaryOn(ctx context.Context, sshClient *ssh.Client) (string, error) {
	return c.ensureBinaryOn(ctx, sshClient)
}

// ensureBinaryOn is EnsureBinary on a transport the caller holds; it acquires
// nothing (Lease).
func (c *SSHClient) ensureBinaryOn(ctx context.Context, sshClient *ssh.Client) (string, error) {
	if vr, err := c.probeVersionOnClient(ctx, sshClient); err == nil && vr.Version != "" {
		if c.cfg.ExpectedVersion == "" || vr.Version == c.cfg.ExpectedVersion {
			return vr.Version, nil
		}
	} else if ctx.Err() != nil {
		return "", ctx.Err()
	}

	if c.cfg.BinaryProvider == nil {
		return "", errors.New("runner: binary missing or outdated and no BinaryProvider configured")
	}

	out, stderr, err := c.execCaptureOnClient(ctx, sshClient, "uname -s && uname -m", nil)
	if err != nil {
		return "", fmt.Errorf("runner: detect remote platform: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(parts) < 2 {
		return "", fmt.Errorf("runner: unexpected uname output %q", strings.TrimSpace(string(out)))
	}
	goos, goarch, err := normalizePlatform(parts[0], parts[1])
	if err != nil {
		return "", err
	}

	binBytes, err := c.cfg.BinaryProvider(goos, goarch)
	if err != nil {
		return "", fmt.Errorf("runner: load binary for %s/%s: %w", goos, goarch, err)
	}
	if len(binBytes) == 0 {
		return "", fmt.Errorf("runner: empty binary for %s/%s", goos, goarch)
	}

	// Validate the entire directory chain (installChecks), create the
	// missing folders 0700, require the immediate parent to be the user's
	// with 0700, refuse existing non-regular-file destinations (directories,
	// symlinks, FIFOs, devices), and create the temp file exclusively under
	// umask 077 before streaming bytes.
	uploadCmd := installChecks(remotePathExpr(c.cfg.RemoteBinPath)) + `mkdir -p -m 0700 "$dir"
if [ ! -d "$dir" ] || [ -L "$dir" ]; then echo "unsafe destination: parent is not a directory" >&2; exit 1; fi
if [ ! -O "$dir" ]; then echo "unsafe destination: parent not owned by user" >&2; exit 1; fi
mode=$(ls -ld "$dir" | awk '{print $1}')
case "$mode" in
  d???------*) ;;
  *) echo "unsafe destination: parent permissions $mode" >&2; exit 1 ;;
esac
tmp=$(mktemp "$dir/.papaya-runner.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
chmod 0700 "$tmp"
mv -f "$tmp" "$bin"
trap - EXIT`
	if _, ustderr, err := c.execCaptureOnClient(ctx, sshClient, uploadCmd, binBytes); err != nil {
		return "", fmt.Errorf("runner: atomic upload failed: %w (%s)", err, strings.TrimSpace(string(ustderr)))
	}

	vr, err := c.probeVersionOnClient(ctx, sshClient)
	if err != nil {
		return "", fmt.Errorf("runner: verify uploaded binary: %w", err)
	}
	if c.cfg.ExpectedVersion != "" && vr.Version != c.cfg.ExpectedVersion {
		return "", fmt.Errorf("runner: uploaded binary version %q != expected %q", vr.Version, c.cfg.ExpectedVersion)
	}
	return vr.Version, nil
}

// installChecks is the shell preamble shared by the upload and the readiness
// probe: it sets bin and dir and refuses an install location that cannot be
// made safe, changing nothing. Every existing ancestor of the folder (and the
// folder itself) must be a real directory (no symlink) not writable by group
// or others, except a root-owned sticky one such as /tmp; one inside $HOME
// must also be owned by the user. umask 077 makes every folder mkdir -p
// creates afterwards 0700. An existing folder must be the user's with 0700,
// and an existing binary path must be a regular file. Each refusal names the
// exact path.
func installChecks(binExpr string) string {
	return `set -eu
umask 077
bin=` + binExpr + `
dir=$(dirname "$bin")
if [ -L "$dir" ]; then echo "unsafe destination: parent $dir is a symlink" >&2; exit 1; fi
cur="$dir"
while [ "$cur" != "/" ] && [ "$cur" != "." ]; do
  if [ -L "$cur" ]; then echo "unsafe destination: ancestor $cur is symlink" >&2; exit 1; fi
  if [ -e "$cur" ]; then
    if [ ! -d "$cur" ]; then echo "unsafe destination: ancestor $cur is not a directory" >&2; exit 1; fi
    m=$(ls -ld "$cur" | awk '{print $1}')
    owner=$(ls -ld "$cur" | awk '{print $3}')
    case "$m" in
      d????w????*|d???????w?*)
        case "$m:$owner" in
          d????????t:root|d????????t:0) ;;
          *) echo "unsafe destination: ancestor $cur writable ($m)" >&2; exit 1 ;;
        esac
        ;;
    esac
    case "$cur" in
      "$HOME"|"$HOME"/*)
        if [ ! -O "$cur" ]; then echo "unsafe destination: ancestor $cur not owned by user" >&2; exit 1; fi ;;
    esac
  fi
  next=$(dirname "$cur")
  if [ "$next" = "$cur" ]; then break; fi
  cur="$next"
done
if [ -d "$dir" ]; then
  if [ ! -O "$dir" ]; then echo "unsafe destination: $dir not owned by user" >&2; exit 1; fi
  mode=$(ls -ld "$dir" | awk '{print $1}')
  case "$mode" in
    d???------*) ;;
    *) echo "unsafe destination: $dir has permissions $mode, not drwx------" >&2; exit 1 ;;
  esac
fi
if [ -L "$bin" ]; then echo "unsafe destination: $bin is a symlink" >&2; exit 1; fi
if [ -e "$bin" ] && [ ! -f "$bin" ]; then echo "unsafe destination: $bin is not a regular file" >&2; exit 1; fi
`
}

// readyTimeout bounds each short command of the readiness probe at thread
// creation (ReadyOn); readyInstallTimeout bounds the install it may make (an
// upload of the runner binary over the machine's link).
const (
	readyTimeout        = 5 * time.Second
	readyInstallTimeout = 2 * time.Minute
)

// ReadyOn tells, on a connection the caller already holds and has checked,
// whether chat work can start on the machine, before a thread is created:
// papaya-runner can be installed where EnsureBinary puts it, and the agent
// executable agentExe passes the runner's own resolution, the one a start
// applies (cmd/papaya-runner resolve.go: the trusted-executable rule over
// the spec's path, PATH and the fixed places).
//
// Readiness and launch must never disagree (reviews/chat-wire-d039b30.md,
// blocking 2), so the verdict on the agent is always papaya-runner's own
// (papaya-runner resolve), never an approximation. When the runner is not
// installed yet, ReadyOn installs it first, exactly as the first launch
// would (EnsureBinary on this connection: the install location checked, an
// exclusive temp file in Papaya's private folder, an atomic rename, the
// version verified; nothing is done when the expected version is already
// there), and then asks it. The install starts nothing and is idempotent;
// it is the step the thread's first message would take anyway, made earlier.
// If it cannot be made, the machine is not ready and the error says why.
// The error says what to fix.
// ProbeReadyOn performs a strictly read-only readiness check in one SSH exec
// on sshClient: it runs installChecks, probes the installed runner version, and
// invokes `resolve <agentExe>` ONLY when the installed runner reports
// ExpectedVersion (or any non-empty version when ExpectedVersion is empty).
// It never writes or installs anything on the machine.
//
// Returns (true, nil) when ready, (true, err) on a definitive refusal (unsafe
// install path or expected-version resolve failure), or (false, nil) when the
// runner is missing or outdated and needs PrepareTarget / ReadyOn to install.
func (c *SSHClient) ProbeReadyOn(ctx context.Context, sshClient *ssh.Client, agentExe string) (bool, error) {
	if sshClient == nil {
		return true, errors.New("runner: no connection to check the machine on")
	}
	var nonceBytes [12]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return true, fmt.Errorf("runner: generate readiness marker: %w", err)
	}
	nonce := hex.EncodeToString(nonceBytes[:])
	installOK := "PAPAYA_READY_INSTALL_OK_" + nonce
	versionEnd := "PAPAYA_READY_VERSION_END_" + nonce
	resolveStart := "PAPAYA_READY_RESOLVE_START_" + nonce

	// Only invoke `resolve` in the same exec if `papaya-runner version` prints
	// the exact canonical JSON for ExpectedVersion on a supported platform (no
	// substring wildcards, so malformed or conflicting version output never
	// triggers `resolve`). When ExpectedVersion is unset, fail closed and let
	// ReadyOn validate in Go before resolving.
	var versionGate string
	if c.cfg.ExpectedVersion != "" {
		exacts := make([]string, 0, 4)
		for _, p := range [][2]string{{"amd64", "linux"}, {"arm64", "linux"}, {"amd64", "darwin"}, {"arm64", "darwin"}} {
			raw, err := json.Marshal(map[string]string{"arch": p[0], "os": p[1], "version": c.cfg.ExpectedVersion})
			if err != nil {
				return true, fmt.Errorf("runner: encode expected version: %w", err)
			}
			exacts = append(exacts, shellQuote(string(raw)))
		}
		versionGate = "case \"$ver\" in " + strings.Join(exacts, "|") + ") ;; *) exit 0 ;; esac\n"
	} else {
		versionGate = "exit 0\n"
	}
	fastCmd := installChecks(remotePathExpr(c.cfg.RemoteBinPath)) +
		"printf '%s\\n' " + shellQuote(installOK) + "\n" +
		"ver=$(" + c.runnerCmdPrefix() + " version 2>/dev/null) || exit 2\n" +
		"printf '%s\\n%s\\n' \"$ver\" " + shellQuote(versionEnd) + "\n" +
		versionGate +
		"printf '%s\\n' " + shellQuote(resolveStart) + "\n" +
		c.runnerCmdPrefix() + " resolve " + shellQuote(agentExe)

	fctx, cancel := context.WithTimeout(ctx, readyTimeout)
	out, stderr, err := c.execCaptureOnClient(fctx, sshClient, fastCmd, nil)
	fctxErr := fctx.Err()
	cancel()

	outStr := string(out)
	installPrefix := installOK + "\n"
	if !strings.HasPrefix(outStr, installPrefix) {
		why := strings.TrimSpace(string(stderr))
		if why == "" && err != nil {
			why = err.Error()
			// Only the check itself, once it ran, blames the folder.
			if exit := (*ssh.ExitError)(nil); !errors.As(err, &exit) {
				return true, fmt.Errorf("papaya-runner could not be checked there: %w", err)
			}
		}
		return true, fmt.Errorf("papaya-runner cannot be installed there (%s); make that folder private to the account (owned by it, not writable by group or others)", why)
	}

	// installChecks passed. Accept the fast-path resolve only when version
	// matched ExpectedVersion AND the version gate actually entered resolve.
	rest := strings.TrimPrefix(outStr, installPrefix)
	verSep := "\n" + versionEnd + "\n"
	resolvePrefix := resolveStart + "\n"
	if before, after, ok := strings.Cut(rest, verSep); ok {
		var vr versionResp
		if c.cfg.ExpectedVersion != "" && strings.HasPrefix(after, resolvePrefix) &&
			json.Unmarshal(bytes.TrimSpace([]byte(before)), &vr) == nil && vr.Version == c.cfg.ExpectedVersion {
			resolveOut := strings.TrimPrefix(after, resolvePrefix)
			if err != nil {
				if fctxErr != nil {
					return true, fmt.Errorf("runner: the agent check did not answer: %w", fctxErr)
				}
				why := strings.TrimPrefix(strings.TrimSpace(string(stderr)), "papaya-runner: ")
				if why == "" {
					why = err.Error()
				}
				return true, errors.New(why)
			}
			var resp struct {
				Path string `json:"path"`
			}
			if json.Unmarshal(bytes.TrimSpace([]byte(resolveOut)), &resp) != nil || resp.Path == "" {
				return true, fmt.Errorf("runner: unexpected resolve output %q", strings.TrimSpace(resolveOut))
			}
			return true, nil
		}
	} else if ctx.Err() != nil {
		return true, ctx.Err()
	}

	return false, nil
}

func (c *SSHClient) ReadyOn(ctx context.Context, sshClient *ssh.Client, agentExe string) error {
	if ready, err := c.ProbeReadyOn(ctx, sshClient, agentExe); ready || err != nil {
		return err
	}

	// Slow path: runner is missing or outdated. installChecks already passed;
	// ensureBinaryOn re-validates under uploadCmd before writing atomically,
	// then resolve runs against the newly installed binary.
	ictx, cancel := context.WithTimeout(ctx, readyInstallTimeout)
	_, err := c.ensureBinaryOn(ictx, sshClient)
	cancel()
	if err != nil {
		return fmt.Errorf("papaya-runner could not be installed there: %w", err)
	}
	rctx, cancel := context.WithTimeout(ctx, readyTimeout)
	defer cancel()
	out, stderr, err := c.execCaptureOnClient(rctx, sshClient, c.runnerCmdPrefix()+" resolve "+shellQuote(agentExe), nil)
	if err != nil {
		if rctx.Err() != nil {
			return fmt.Errorf("runner: the agent check did not answer: %w", rctx.Err())
		}
		why := strings.TrimPrefix(strings.TrimSpace(string(stderr)), "papaya-runner: ")
		if why == "" {
			why = err.Error()
		}
		return errors.New(why)
	}
	var resp struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(bytes.TrimSpace(out), &resp) != nil || resp.Path == "" {
		return fmt.Errorf("runner: unexpected resolve output %q", strings.TrimSpace(string(out)))
	}
	return nil
}

func (c *SSHClient) resolveIdentityOnClient(ctx context.Context, sshClient *ssh.Client, t Target) (AccountIdentity, error) {
	stdout, stderr, err := c.execCaptureOnClient(ctx, sshClient, "id -u", nil)
	if err != nil {
		return AccountIdentity{}, fmt.Errorf("runner: resolve effective uid: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	raw := strings.TrimSpace(string(stdout))
	if raw == "" {
		return AccountIdentity{}, errors.New("runner: empty output from id -u")
	}
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil {
		return AccountIdentity{}, fmt.Errorf("runner: invalid uid %q from id -u", raw)
	}
	return AccountIdentity{
		Machine: canonicalMachine(t.Host),
		UID:     strconv.FormatUint(parsed, 10),
	}, nil
}

// EffectiveIdentity returns the canonical effective OS identity for t, caching
// it per (canonical machine, SSH user) bound to the live authenticated SSH
// transport. If the SSH transport is replaced, the identity is resolved fresh.
// For claim creation and account reassignment (12 T3), call
// ResolveEffectiveIdentity so a remapped login never reuses a cached UID.
func (c *SSHClient) EffectiveIdentity(ctx context.Context, t Target) (AccountIdentity, error) {
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return AccountIdentity{}, err
	}
	defer release()

	key := idCacheKey{machine: canonicalMachine(t.Host), user: t.User}
	c.idMu.Lock()
	if entry, ok := c.idCache[key]; ok && entry.client == sshClient {
		c.idMu.Unlock()
		return entry.id, nil
	}
	c.idMu.Unlock()

	id, err := c.resolveIdentityOnClient(ctx, sshClient, t)
	if err != nil {
		return AccountIdentity{}, err
	}

	c.idMu.Lock()
	c.idCache[key] = idCacheEntry{client: sshClient, id: id}
	c.idMu.Unlock()
	return id, nil
}

// ResolveEffectiveIdentity always resolves `id -u` fresh on the authenticated
// SSH target without serving a cached value, updating the cache entry on
// success. Use this for account claim creation and reassignment (12 T3).
func (c *SSHClient) ResolveEffectiveIdentity(ctx context.Context, t Target) (AccountIdentity, error) {
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return AccountIdentity{}, err
	}
	defer release()

	id, err := c.resolveIdentityOnClient(ctx, sshClient, t)
	if err != nil {
		return AccountIdentity{}, err
	}

	key := idCacheKey{machine: canonicalMachine(t.Host), user: t.User}
	c.idMu.Lock()
	c.idCache[key] = idCacheEntry{client: sshClient, id: id}
	c.idMu.Unlock()
	return id, nil
}

// ResolveEffectiveIdentityOn resolves `id -u` fresh on sshClient, a connection
// the caller already holds and has checked as t's machine (the hub's
// connection verified against the machine's recorded identity), so the
// identity is resolved on exactly that connection and no other is acquired.
// Nothing is cached. The UID is normalised to base 10; Machine is t.Host as
// given, trimmed but not lowercased: it is a verified identity key, and two
// keys that differ only in case are two machines.
func (c *SSHClient) ResolveEffectiveIdentityOn(ctx context.Context, sshClient *ssh.Client, t Target) (AccountIdentity, error) {
	if sshClient == nil {
		return AccountIdentity{}, errors.New("runner: no connection to resolve the account on")
	}
	id, err := c.resolveIdentityOnClient(ctx, sshClient, t)
	if err != nil {
		return AccountIdentity{}, err
	}
	id.Machine = strings.TrimSpace(t.Host)
	return id, nil
}

// BinaryAvailableOn reports whether EnsureBinary could make papaya-runner
// ready on sshClient's machine, a connection the caller already holds and has
// checked: the runner there already answers ExpectedVersion, or
// BinaryProvider has a binary for the machine's platform (`uname -s`,
// `uname -m`). It changes nothing on the machine. The error says why not: an
// unsupported platform, or the provider's own error (a missing directory or
// file).
func (c *SSHClient) BinaryAvailableOn(ctx context.Context, sshClient *ssh.Client) error {
	if sshClient == nil {
		return errors.New("runner: no connection to check the machine on")
	}
	if vr, err := c.probeVersionOnClient(ctx, sshClient); err == nil && vr.Version != "" &&
		(c.cfg.ExpectedVersion == "" || vr.Version == c.cfg.ExpectedVersion) {
		return nil
	} else if ctx.Err() != nil {
		return ctx.Err()
	}
	if c.cfg.BinaryProvider == nil {
		return errors.New("runner: papaya-runner is missing or outdated there and this hub has no runner binaries")
	}
	out, stderr, err := c.execCaptureOnClient(ctx, sshClient, "uname -s && uname -m", nil)
	if err != nil {
		return fmt.Errorf("runner: detect remote platform: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(parts) < 2 {
		return fmt.Errorf("runner: unexpected uname output %q", strings.TrimSpace(string(out)))
	}
	goos, goarch, err := normalizePlatform(parts[0], parts[1])
	if err != nil {
		return err
	}
	bin, err := c.cfg.BinaryProvider(goos, goarch)
	if err != nil {
		return fmt.Errorf("runner: no papaya-runner for %s/%s: %w", goos, goarch, err)
	}
	if len(bin) == 0 {
		return fmt.Errorf("runner: empty papaya-runner for %s/%s", goos, goarch)
	}
	return nil
}

// homeDirTimeout bounds the home folder lookup: it is one tiny command.
const homeDirTimeout = 5 * time.Second

// HomeDirOn returns the home folder of the account sshClient is logged in
// as, as the machine reports it, on a connection the caller already holds
// and has checked. `cd` with no argument goes to $HOME, which sshd sets from
// the account's passwd entry on Linux and macOS alike, and `pwd -P` prints
// it with symlinks resolved. It runs under sh explicitly, whatever the
// account's login shell, and reads no shell configuration (sh -c is not
// interactive). The result is returned as printed (one line, trimmed); the
// caller decides whether it is usable.
func (c *SSHClient) HomeDirOn(ctx context.Context, sshClient *ssh.Client) (string, error) {
	if sshClient == nil {
		return "", errors.New("runner: no connection to look the home folder up on")
	}
	ctx, cancel := context.WithTimeout(ctx, homeDirTimeout)
	defer cancel()
	out, stderr, err := c.execCaptureOnClient(ctx, sshClient, `sh -c 'cd && pwd -P'`, nil)
	if err != nil {
		return "", fmt.Errorf("runner: look up the home folder: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	home := strings.TrimSpace(string(out))
	if home == "" || strings.ContainsAny(home, "\n\r\x00") {
		return "", fmt.Errorf("runner: unexpected home folder output %q", home)
	}
	return home, nil
}

// InvalidateEffectiveIdentity drops any cached effective identity for t.
func (c *SSHClient) InvalidateEffectiveIdentity(t Target) {
	key := idCacheKey{machine: canonicalMachine(t.Host), user: t.User}
	c.idMu.Lock()
	delete(c.idCache, key)
	c.idMu.Unlock()
}

type startReadyResp struct {
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
	Thread    string `json:"thread,omitempty"`
	Proc      string `json:"proc,omitempty"`
	RunnerPID int    `json:"runnerPid,omitempty"`
	AgentPID  int    `json:"agentPid,omitempty"`
}

// probeThreadReadyAttach performs a live attach probe at gen=0 (no event-log
// open/repair) to confirm that an existing runner daemon is serving a running
// agent process, closing immediately after reading hello. Generation 0 never
// displaces any positive-generation writer, and if no writer existed yet, any
// concurrent or subsequent real attach (gen >= 1) immediately supersedes gen=0
// under the daemon's writer selection rules. stopped reports a hello that says
// the runner is stopped: its agent has exited (or none is serving yet).
func (c *SSHClient) probeThreadReadyAttach(ctx context.Context, sshClient *ssh.Client, threadID string) (ready, stopped bool, err error) {
	conn, err := c.attachOn(ctx, sshClient, func() {}, threadID, 0, 0)
	if err != nil {
		return false, false, err
	}
	hello := conn.Hello()
	_ = conn.Close()
	return hello.State == StateRunning && hello.Proc != "" && hello.AgentPID > 0, hello.State == StateStopped, nil
}

// errRunnerStopped says the runner that held the thread's lock reports its
// agent stopped: it is on its way out, not starting, so it will never become
// ready, and the start is to be tried again rather than waited out.
var errRunnerStopped = errors.New("runner: the existing runner is stopped")

// waitExistingThreadReady probes the runner that holds the thread's lock until
// it serves a running agent (nil), or reports its agent stopped
// (errRunnerStopped): a runner whose agent has just exited keeps the lock for
// the moment it takes to finish its own shutdown, and the person's next
// message must not wait for an agent that runner will never start.
func (c *SSHClient) waitExistingThreadReady(ctx context.Context, sshClient *ssh.Client, threadID string) error {
	for {
		ready, stopped, err := c.probeThreadReadyAttach(ctx, sshClient, threadID)
		if err == nil && ready {
			return nil
		}
		if err == nil && stopped {
			return errRunnerStopped
		}
		if ctx.Err() != nil {
			return fmt.Errorf("runner: start %s: existing runner not ready before deadline: %w", threadID, ctx.Err())
		}
		if err := sleepCtx(ctx, startProbeInterval); err != nil {
			return fmt.Errorf("runner: start %s: existing runner not ready before deadline: %w", threadID, err)
		}
	}
}

// sleepCtx waits d, or returns ctx's error if it ends first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Start launches the runner and agent for spec.Thread under a bounded startup
// deadline covering SSH session setup, exec acceptance, and readiness.
// On exit 0 it requires a valid structured ready record; on lock contention
// ("already running") it performs a bounded live read-only attach probe (gen=0,
// no writer takeover, no log repair) rather than calling List or blindly
// returning nil. A probe that finds the lock holder stopped (its agent exited
// and it is shutting down) starts again once the lock is free. The transport is acquired once, under the start-up
// deadline, and every command of the start (the probes included) runs on it.
func (c *SSHClient) Start(ctx context.Context, t Target, spec Spec) error {
	if err := validateThreadID(spec.Thread); err != nil {
		return err
	}
	startCtx, cancel := context.WithTimeout(ctx, c.cfg.StartTimeout)
	defer cancel()
	sshClient, release, err := c.acquire(startCtx, t)
	if err != nil {
		return fmt.Errorf("runner: start %s: %w", spec.Thread, err)
	}
	defer release()
	return c.startOn(startCtx, sshClient, spec)
}

// startOn is Start on a transport the caller holds: the start command and,
// on lock contention, the read-only readiness probes all run on sshClient,
// and nothing else is acquired (Lease).
func (c *SSHClient) startOn(ctx context.Context, sshClient *ssh.Client, spec Spec) error {
	if err := validateThreadID(spec.Thread); err != nil {
		return err
	}
	rawSpec, err := json.Marshal(spec)
	if err != nil {
		return fmt.Errorf("runner: marshal spec: %w", err)
	}
	startCtx, cancel := context.WithTimeout(ctx, c.cfg.StartTimeout)
	defer cancel()

	cmd := fmt.Sprintf("%s start --thread %s --spec -", c.runnerCmdPrefix(), shellQuote(spec.Thread))
	var stdout []byte
	for {
		out, stderr, err := c.execCaptureOnClient(startCtx, sshClient, cmd, rawSpec)
		if err == nil {
			stdout = out
			break
		}
		if startCtx.Err() != nil {
			return fmt.Errorf("runner: start %s: %w", spec.Thread, startCtx.Err())
		}
		if errors.Is(err, ErrTransportStalled) {
			return fmt.Errorf("runner: start %s: %w", spec.Thread, err)
		}
		combined := string(stderr) + " " + string(out)
		if !strings.Contains(combined, "already running") {
			return fmt.Errorf("runner: start %s: %w (%s)", spec.Thread, err, strings.TrimSpace(combined))
		}
		// The lock is held. A runner serving an agent means the start is
		// done; one whose agent has stopped releases the lock as it exits,
		// so the start is tried again after a moment.
		err = c.waitExistingThreadReady(startCtx, sshClient, spec.Thread)
		if !errors.Is(err, errRunnerStopped) {
			return err
		}
		if err := sleepCtx(startCtx, startProbeInterval); err != nil {
			return fmt.Errorf("runner: start %s: existing runner not ready before deadline: %w", spec.Thread, err)
		}
	}

	var ready startReadyResp
	if uerr := json.Unmarshal(bytes.TrimSpace(stdout), &ready); uerr != nil {
		return fmt.Errorf("runner: start %s exited without valid ready record: %w", spec.Thread, uerr)
	}
	if !ready.OK {
		return fmt.Errorf("runner: start %s not ready: %s", spec.Thread, ready.Error)
	}
	if ready.Thread != spec.Thread || ready.Proc == "" || ready.AgentPID <= 0 {
		return fmt.Errorf("runner: start %s incomplete ready record (thread=%q proc=%q agentPid=%d)",
			spec.Thread, ready.Thread, ready.Proc, ready.AgentPID)
	}
	return nil
}

// List returns all threads known to papaya-runner on t.
func (c *SSHClient) List(ctx context.Context, t Target) ([]ThreadInfo, error) {
	stdout, stderr, err := c.execCapture(ctx, t, c.runnerCmdPrefix()+" list", nil)
	if err != nil {
		if isMissingBinaryExit(err) {
			return nil, fmt.Errorf("runner: list: %w (%s)", ErrRunnerMissing, strings.TrimSpace(string(stderr)))
		}
		return nil, fmt.Errorf("runner: list: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	var infos []ThreadInfo
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &infos); err != nil {
		return nil, fmt.Errorf("runner: parse list output: %w", err)
	}
	return infos, nil
}

// Stop stops the agent for threadID and requires positive confirmation from
// papaya-runner stop.
func (c *SSHClient) Stop(ctx context.Context, t Target, threadID string, force bool) error {
	if err := validateThreadID(threadID); err != nil {
		return err
	}
	cmd := fmt.Sprintf("%s stop --thread %s", c.runnerCmdPrefix(), shellQuote(threadID))
	if force {
		cmd += " --force"
	}
	stdout, stderr, err := c.execCapture(ctx, t, cmd, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr) + " " + string(stdout))
		if cerr := classifyCLIError(err, msg); cerr != nil {
			return fmt.Errorf("runner: stop %s: %w (%s)", threadID, cerr, msg)
		}
		return fmt.Errorf("runner: stop %s: %w (%s)", threadID, err, msg)
	}
	var frame RunnerFrame
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &frame); err != nil {
		return fmt.Errorf("runner: invalid stop response: %w", err)
	}
	if frame.Kind != "state" || frame.State != StateStopped {
		return fmt.Errorf("runner: unconfirmed stop response: kind=%q state=%q", frame.Kind, frame.State)
	}
	return nil
}

// RemoveState has papaya-runner remove the thread's state directory on t
// (`papaya-runner remove --thread ID`). The runner removes it only after its
// own check finds the thread's runner stopped and the agent's process group
// drained, under the thread's lock, and only that directory under the state
// root; nil is its confirmation that the directory is gone. Nothing is ever
// removed from here with a shell command: a missing executable removes
// nothing (ErrRunnerMissing).
func (c *SSHClient) RemoveState(ctx context.Context, t Target, threadID string) error {
	if err := validateThreadID(threadID); err != nil {
		return err
	}
	cmd := fmt.Sprintf("%s remove --thread %s", c.runnerCmdPrefix(), shellQuote(threadID))
	stdout, stderr, err := c.execCapture(ctx, t, cmd, nil)
	if err != nil {
		msg := strings.TrimSpace(string(stderr) + " " + string(stdout))
		if cerr := classifyCLIError(err, msg); cerr != nil {
			return fmt.Errorf("runner: remove state %s: %w (%s)", threadID, cerr, msg)
		}
		return fmt.Errorf("runner: remove state %s: %w (%s)", threadID, err, msg)
	}
	var frame RunnerFrame
	if err := json.Unmarshal(bytes.TrimSpace(stdout), &frame); err != nil {
		return fmt.Errorf("runner: invalid remove response: %w", err)
	}
	if frame.Kind != "removed" || frame.Thread != threadID {
		return fmt.Errorf("runner: unconfirmed remove response: kind=%q thread=%q", frame.Kind, frame.Thread)
	}
	return nil
}

// cliPrefix starts every error papaya-runner itself prints before it exits
// with status 1 (cmd/papaya-runner main): only text after it is the runner's
// own answer.
const cliPrefix = "papaya-runner: "

// classifyCLIError tells apart the outcomes of a papaya-runner command that
// failed (waitErr, with its combined output msg) that are evidence of
// different things: the executable missing or not runnable (ErrRunnerMissing:
// nothing ran), the thread's state uninspectable (ErrUninspectable) or
// positively absent (ErrNotFound), the latter two only when the runner
// itself said so. nil for any other failure.
func classifyCLIError(waitErr error, msg string) error {
	if isMissingBinaryExit(waitErr) {
		return ErrRunnerMissing
	}
	if code, ok := extractSSHExitStatus(waitErr); !ok || code != 1 {
		return nil
	}
	switch {
	case strings.Contains(msg, cliPrefix+ErrUninspectable.Error()):
		return ErrUninspectable
	case strings.Contains(msg, cliPrefix+ErrNotFound.Error()):
		return ErrNotFound
	}
	return nil
}

func extractSSHExitStatus(err error) (int, bool) {
	var exitErr *ssh.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitStatus(), true
	}
	return 0, false
}

// isMissingBinaryExit reports true ONLY when the remote command completed with
// POSIX exit status 127 ("command not found") or 126 (found but cannot be
// executed): the papaya-runner executable did not run (ErrRunnerMissing).
// Dropped channels, missing exit statuses, cancellation, or other non-zero
// exit codes are never classified so. It is never evidence that a thread's
// state is absent.
func isMissingBinaryExit(waitErr error) bool {
	code, ok := extractSSHExitStatus(waitErr)
	return ok && (code == 127 || code == 126)
}

// Attach opens a streaming attach session to threadID over a non-PTY SSH exec
// channel. ErrNotFound (the thread's state positively absent) and
// ErrUninspectable come only from the runner's own structured refusal (Kind
// "err"); a completed SSH exit status 127 or 126 on EOF is ErrRunnerMissing
// (the executable did not run); transport drops, cancellation, malformed
// hello frames, and other exits remain errors.
func (c *SSHClient) Attach(ctx context.Context, t Target, threadID string, afterSeq int64, gen int64) (Conn, error) {
	if err := validateThreadID(threadID); err != nil {
		return nil, err
	}
	sshClient, release, err := c.acquire(ctx, t)
	if err != nil {
		return nil, err
	}
	return c.attachOn(ctx, sshClient, release, threadID, afterSeq, gen)
}

// attachOn is Attach on a transport the caller holds; release is called when
// the attachment ends (or fails). It acquires nothing.
func (c *SSHClient) attachOn(ctx context.Context, sshClient *ssh.Client, release func(), threadID string, afterSeq int64, gen int64) (Conn, error) {
	if err := validateThreadID(threadID); err != nil {
		release()
		return nil, err
	}
	cmd := fmt.Sprintf("%s attach --thread %s --after %d --gen %d",
		c.runnerCmdPrefix(), shellQuote(threadID), afterSeq, gen)
	ex, err := c.openExecBounded(ctx, sshClient, cmd)
	if err != nil {
		release()
		return nil, err
	}

	// Capture a bounded prefix of stderr for startup diagnostics, then drain
	// the rest so a verbose runner can never stall the channel.
	var stderrMu sync.Mutex
	var stderrHead bytes.Buffer
	stderrDone := make(chan struct{})
	go func() {
		defer close(stderrDone)
		var limited bytes.Buffer
		_, _ = io.Copy(&limited, io.LimitReader(ex.Stderr(), 8<<10))
		stderrMu.Lock()
		stderrHead.Write(limited.Bytes())
		stderrMu.Unlock()
		_, _ = io.Copy(io.Discard, ex.Stderr())
	}()

	// If gen == 0, papaya-runner attach reads one optional attach frame from stdin.
	if gen == 0 {
		if raw, err := json.Marshal(HubFrame{Kind: "attach", Gen: 0}); err == nil {
			_, _ = ex.Write(append(raw, '\n'))
		}
	}

	reader := bufio.NewReaderSize(ex.Stdout(), 64*1024)

	// Wait for the initial hello (or err) frame respecting ctx.
	type firstRes struct {
		frame RunnerFrame
		err   error
	}
	firstCh := make(chan firstRes, 1)
	go func() {
		f, rerr := readRunnerFrame(reader)
		firstCh <- firstRes{frame: f, err: rerr}
	}()

	var hello RunnerFrame
	select {
	case <-ctx.Done():
		_ = ex.Close()
		release()
		return nil, ctx.Err()
	case res := <-firstCh:
		if res.err != nil {
			// Only inspect ex.Wait() for a completed exit-127 missing-binary
			// status when stdout ended cleanly at EOF and ctx is still active.
			var waitErr error
			if ctx.Err() == nil && errors.Is(res.err, io.EOF) {
				waitCh := make(chan error, 1)
				go func() { waitCh <- ex.Wait() }()
				select {
				case waitErr = <-waitCh:
				case <-ctx.Done():
					_ = ex.Close()
					<-waitCh
					release()
					return nil, ctx.Err()
				case <-time.After(2 * time.Second):
					_ = ex.Close()
					<-waitCh
				}
			}
			_ = ex.Close()
			select {
			case <-stderrDone:
			case <-time.After(500 * time.Millisecond):
			}
			stderrMu.Lock()
			stderrText := strings.TrimSpace(stderrHead.String())
			stderrMu.Unlock()
			release()
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(res.err, io.EOF) && isMissingBinaryExit(waitErr) {
				// The executable did not run: nothing is known of the
				// thread's state (never ErrNotFound).
				return nil, ErrRunnerMissing
			}
			if stderrText != "" {
				return nil, fmt.Errorf("runner: read hello: %w (%s)", res.err, stderrText)
			}
			return nil, fmt.Errorf("runner: read hello: %w", res.err)
		}
		if res.frame.Kind == "err" {
			_ = ex.Close()
			release()
			return nil, mapRunnerError(res.frame.Msg)
		}
		if res.frame.Kind != "hello" {
			_ = ex.Close()
			release()
			return nil, fmt.Errorf("runner: expected hello frame, got %q", res.frame.Kind)
		}
		hello = res.frame
	}

	sc := &sshConn{
		ex:               ex,
		release:          release,
		hello:            hello,
		writeTimeout:     c.cfg.WriteTimeout,
		sendSem:          make(chan struct{}, 1),
		frames:           make(chan RunnerFrame, 256),
		closeCh:          make(chan struct{}),
		done:             make(chan struct{}),
		pending:          make(map[string]*pendingReq),
		quarantined:      make(map[string]struct{}),
		onFrameQueueFull: c.onFrameQueueFull,
	}
	go sc.readLoop(reader)
	return sc, nil
}

type writeAck struct {
	seq     int64
	err     error
	unknown bool
}

type pendingReq struct {
	ch           chan writeAck
	isStop       bool
	isCred       bool   // SetCredential: acked without a sequence, like a stop
	expectedProc string // for process-qualified Stop and for SetCredential, reply Proc must match
}

type sshConn struct {
	ex           *execHandle
	release      func()
	releaseOnce  sync.Once
	hello        RunnerFrame
	writeTimeout time.Duration

	// sendSem is a 1-slot semaphore serializing sends to ex.stdin while
	// remaining cancellable by caller ctx or Close.
	sendSem chan struct{}

	frames           chan RunnerFrame
	closeCh          chan struct{} // closed by Close() to unblock readLoop and senders
	done             chan struct{} // closed by readLoop on exit
	readErr          error
	onFrameQueueFull func() // test-only hook invoked when frames is full before blocking

	pendMu      sync.Mutex
	pending     map[string]*pendingReq
	quarantined map[string]struct{} // IDs with unresolved handoff outcomes, quarantined for this attachment
	closed      bool
	closeOp     sync.Once
	autoSeq     int64
}

func (c *sshConn) Hello() RunnerFrame { return c.hello }

func (c *sshConn) releaseLease() {
	c.releaseOnce.Do(func() {
		if c.release != nil {
			c.release()
		}
	})
}

func (c *sshConn) failPendingWaiters(err error) {
	c.pendMu.Lock()
	c.closed = true
	pend := c.pending
	c.pending = nil
	c.pendMu.Unlock()
	for _, pw := range pend {
		select {
		case pw.ch <- writeAck{err: err, unknown: true}:
		default:
		}
	}
}

func (c *sshConn) removePending(id string, pw *pendingReq, quarantine bool) {
	c.pendMu.Lock()
	if c.pending[id] == pw {
		delete(c.pending, id)
	}
	if quarantine && c.quarantined != nil {
		c.quarantined[id] = struct{}{}
	}
	c.pendMu.Unlock()
}

func (c *sshConn) readLoop(r *bufio.Reader) {
	defer func() {
		err := c.readErr
		if err == nil {
			err = io.EOF
		}
		c.failPendingWaiters(err)
		_ = c.ex.Close()
		c.releaseLease()
		close(c.done)
		close(c.frames)
	}()

	for {
		f, err := readRunnerFrame(r)
		if err != nil {
			c.readErr = err
			return
		}
		if (f.Kind == "ack" || f.Kind == "err") && f.ID != "" {
			var (
				pw      *pendingReq
				ok      bool
				outcome writeAck
			)
			c.pendMu.Lock()
			pw, ok = c.pending[f.ID]
			if ok {
				delete(c.pending, f.ID)
				if f.Kind == "ack" {
					if pw.isStop || pw.isCred {
						if pw.expectedProc != "" && f.Proc != pw.expectedProc {
							what := "stop"
							if pw.isCred {
								what = "cred"
							}
							outcome = writeAck{
								err: fmt.Errorf("%w: %s ack proc %q != requested %q", ErrStaleProcess, what, f.Proc, pw.expectedProc),
							}
						} else {
							outcome = writeAck{seq: f.Seq}
						}
					} else if f.Seq <= 0 {
						// Atomically quarantine under c.pendMu before releasing the lock
						// so no same-ID retry can register before the caller observes the error.
						if c.quarantined != nil {
							c.quarantined[f.ID] = struct{}{}
						}
						outcome = writeAck{
							err:     fmt.Errorf("runner: malformed ack for %q: non-positive seq %d", f.ID, f.Seq),
							unknown: true,
						}
					} else {
						outcome = writeAck{seq: f.Seq}
					}
				} else {
					mapped, unknown := mapRunnerRequestError(f.Msg, !pw.isStop && !pw.isCred)
					if unknown && !pw.isStop && !pw.isCred && c.quarantined != nil {
						c.quarantined[f.ID] = struct{}{}
					}
					outcome = writeAck{err: mapped, unknown: unknown}
				}
			}
			c.pendMu.Unlock()
			if ok {
				pw.ch <- outcome
				continue
			}
			// Late ack or correlated err for a cancelled/timed-out request: drop
			// quietly so it never triggers an uncorrelated error or stalls frames.
			continue
		}
		select {
		case c.frames <- f:
		default:
			if c.onFrameQueueFull != nil {
				c.onFrameQueueFull()
			}
			select {
			case c.frames <- f:
			case <-c.closeCh:
				c.readErr = io.EOF
				return
			}
		}
	}
}

func (c *sshConn) Next(ctx context.Context) (RunnerFrame, error) {
	select {
	case <-ctx.Done():
		return RunnerFrame{}, ctx.Err()
	case f, ok := <-c.frames:
		if !ok {
			if c.readErr != nil {
				return RunnerFrame{}, c.readErr
			}
			return RunnerFrame{}, io.EOF
		}
		return f, nil
	}
}

// sendHubFrame serializes frame transmission on ex.stdin with cancellable slot
// acquisition and a pre-handoff deadline check. handedOff is true once bytes
// have begun transport handoff to SSH; if ctx expires or the connection closes
// during a stalled SSH write, only this exec channel is retired (leaving the
// pooled ssh.Client intact for other sessions).
func (c *sshConn) sendHubFrame(ctx context.Context, f HubFrame) (handedOff bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	select {
	case <-c.closeCh:
		return false, io.EOF
	default:
	}

	raw, err := json.Marshal(f)
	if err != nil {
		return false, err
	}
	raw = append(raw, '\n')
	if f.Kind == "cred" {
		// The encoded frame carries a token: it is wiped once the write has
		// returned (every path below waits for the write before returning).
		// The frame is never traced or logged here.
		defer clear(raw)
	}

	// Wait for the send slot without blocking past ctx or Close.
	select {
	case c.sendSem <- struct{}{}:
	case <-ctx.Done():
		return false, ctx.Err()
	case <-c.closeCh:
		return false, io.EOF
	}

	// Re-check cancellation and shutdown immediately before handing bytes to SSH.
	if err := ctx.Err(); err != nil {
		<-c.sendSem
		return false, err
	}
	select {
	case <-c.closeCh:
		<-c.sendSem
		return false, io.EOF
	default:
	}

	writeDone := make(chan error, 1)
	go func() {
		_, werr := c.ex.Write(raw)
		writeDone <- werr
	}()

	select {
	case werr := <-writeDone:
		<-c.sendSem
		return true, werr
	case <-ctx.Done():
		// Retire only this exec channel so the blocked SSH Write unblocks
		// without affecting other sessions on the shared SSH client.
		_ = c.ex.Close()
		<-writeDone
		<-c.sendSem
		return true, ctx.Err()
	case <-c.closeCh:
		_ = c.ex.Close()
		<-writeDone
		<-c.sendSem
		return true, io.EOF
	}
}

func (c *sshConn) Write(ctx context.Context, proc string, id string, line json.RawMessage, redact []string) (int64, error) {
	writeCtx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()

	if err := writeCtx.Err(); err != nil {
		return 0, err
	}

	c.pendMu.Lock()
	if c.closed {
		c.pendMu.Unlock()
		return 0, io.EOF
	}
	if id == "" {
		for {
			c.autoSeq++
			cand := "w_" + strconv.FormatInt(c.autoSeq, 10)
			if _, inP := c.pending[cand]; !inP {
				if _, inQ := c.quarantined[cand]; !inQ {
					id = cand
					break
				}
			}
		}
	}
	if _, q := c.quarantined[id]; q {
		c.pendMu.Unlock()
		return 0, fmt.Errorf("%w: id %q quarantined after unresolved handoff on this attachment", ErrWriteOutcomeUnknown, id)
	}
	if _, exists := c.pending[id]; exists {
		c.pendMu.Unlock()
		return 0, fmt.Errorf("%w: %s", ErrDuplicateWriteID, id)
	}
	pw := &pendingReq{ch: make(chan writeAck, 1), isStop: false}
	c.pending[id] = pw
	c.pendMu.Unlock()

	handedOff, err := c.sendHubFrame(writeCtx, HubFrame{
		Kind:   "write",
		ID:     id,
		Proc:   proc,
		Line:   line,
		Redact: redact,
	})
	if err != nil {
		c.removePending(id, pw, handedOff)
		if handedOff {
			return 0, fmt.Errorf("%w: %w", ErrWriteOutcomeUnknown, err)
		}
		return 0, err
	}

	select {
	case ack := <-pw.ch:
		if ack.err != nil {
			if ack.unknown {
				c.removePending(id, pw, true)
				return 0, fmt.Errorf("%w: %w", ErrWriteOutcomeUnknown, ack.err)
			}
			return 0, ack.err
		}
		return ack.seq, nil
	case <-writeCtx.Done():
		c.removePending(id, pw, true)
		return 0, fmt.Errorf("%w: %w", ErrWriteOutcomeUnknown, writeCtx.Err())
	}
}

func (c *sshConn) SetIdleOK(ctx context.Context, ok bool, proc string, seq int64) error {
	v := ok
	_, err := c.sendHubFrame(ctx, HubFrame{Kind: "idle_ok", V: &v, Proc: proc, Seq: seq})
	return err
}

// Tail submits a file-tail request to the runner. Note: papaya-runner currently
// treats tail as a no-op and this method should stay out of the pilot UI.
func (c *sshConn) Tail(ctx context.Context, id, path string, from int64) error {
	_, err := c.sendHubFrame(ctx, HubFrame{Kind: "tail", ID: id, Path: path, From: from})
	return err
}

// Untail submits a file-untail request to the runner. Note: papaya-runner
// currently treats untail as a no-op and this method should stay out of the
// pilot UI.
func (c *sshConn) Untail(ctx context.Context, id string) error {
	_, err := c.sendHubFrame(ctx, HubFrame{Kind: "untail", ID: id})
	return err
}

func (c *sshConn) MCPResult(ctx context.Context, id string, payload json.RawMessage) error {
	_, err := c.sendHubFrame(ctx, HubFrame{Kind: "mcp_result", ID: id, Payload: payload})
	return err
}

// Stop sends a correlated stop request for proc to the runner and waits for
// the runner's correlated result (ack on acceptance, or ErrStaleProcess /
// ErrReadOnly on refusal). Final process exit confirmation arrives as a
// "state" frame with StateStopped on Next. Callers should pass a
// process-qualified proc except for an explicit user force stop.
func (c *sshConn) Stop(ctx context.Context, proc string, force bool) error {
	stopCtx, cancel := context.WithTimeout(ctx, c.writeTimeout)
	defer cancel()

	if err := stopCtx.Err(); err != nil {
		return err
	}

	c.pendMu.Lock()
	if c.closed {
		c.pendMu.Unlock()
		return io.EOF
	}
	// Allocate a stop wire ID in a dedicated namespace while also skipping any
	// colliding caller-supplied pending or quarantined write ID.
	var id string
	for {
		c.autoSeq++
		cand := "s_" + strconv.FormatInt(c.autoSeq, 10)
		if _, inP := c.pending[cand]; !inP {
			if _, inQ := c.quarantined[cand]; !inQ {
				id = cand
				break
			}
		}
	}
	pw := &pendingReq{ch: make(chan writeAck, 1), isStop: true, expectedProc: proc}
	c.pending[id] = pw
	c.pendMu.Unlock()

	handedOff, err := c.sendHubFrame(stopCtx, HubFrame{
		Kind:  "stop",
		ID:    id,
		Proc:  proc,
		Force: force,
	})
	if err != nil {
		// Reserve the stop wire ID through detachment whenever bytes began
		// transport handoff so a late stop reply can never settle a later Write.
		c.removePending(id, pw, handedOff)
		return err
	}

	select {
	case ack := <-pw.ch:
		return ack.err
	case <-stopCtx.Done():
		// Quarantine the timed-out stop wire ID for the life of this attachment
		// so a later Write reusing that ID can never receive the late stop reply.
		c.removePending(id, pw, true)
		return stopCtx.Err()
	}
}

// CloseWait bounds how long Close waits for the remote end to finish the
// session. A machine whose connection died without a reset (a sleeping Mac,
// a network that drops packets) never answers the close: an unbounded wait
// held the thread's actor, and with it every command and subscription of
// the chat, for as long as the connection stayed half-open (2026-12-21,
// the Iron man chats on the Mac mini: "This thread no longer exists").
var CloseWait = 5 * time.Second

func (c *sshConn) Close() error {
	var err error
	c.closeOp.Do(func() {
		close(c.closeCh)
		c.failPendingWaiters(io.EOF)
		err = c.ex.Close()
		deadline := time.Now().Add(CloseWait)
		select {
		case <-c.done:
		case <-time.After(CloseWait):
			// The reader goes on until the transport gives up; nothing waits for it.
		}
		c.releaseLease()
		waited := make(chan struct{})
		go func() {
			_ = c.ex.Wait()
			close(waited)
		}()
		select {
		case <-waited:
		case <-time.After(max(0, time.Until(deadline))):
		}
	})
	return err
}

func readRunnerFrame(r *bufio.Reader) (RunnerFrame, error) {
	for {
		line, err := r.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			var f RunnerFrame
			if uerr := json.Unmarshal(bytes.TrimSpace(line), &f); uerr != nil {
				return RunnerFrame{}, fmt.Errorf("invalid runner frame: %w", uerr)
			}
			return f, nil
		}
		if err != nil {
			return RunnerFrame{}, err
		}
	}
}

func mapRunnerError(msg string) error {
	switch {
	case strings.Contains(msg, ErrStaleProcess.Error()):
		return ErrStaleProcess
	case strings.Contains(msg, ErrReadOnly.Error()):
		return ErrReadOnly
	case strings.Contains(msg, ErrClosing.Error()):
		return ErrClosing
	case strings.Contains(msg, ErrStopped.Error()):
		return ErrStopped
	case strings.Contains(msg, ErrCredRefused.Error()):
		return fmt.Errorf("%w%s", ErrCredRefused, strings.TrimPrefix(msg, ErrCredRefused.Error()))
	case strings.Contains(msg, ErrUninspectable.Error()):
		return fmt.Errorf("%w: %s", ErrUninspectable, strings.TrimPrefix(msg, ErrUninspectable.Error()+": "))
	case strings.Contains(msg, ErrNotFound.Error()):
		return ErrNotFound
	default:
		return errors.New("runner: " + msg)
	}
}

// mapRunnerRequestError classifies runner error frames for correlated requests.
// For Write requests (isWrite=true), deterministic pre-dispatch rejections
// return unknown=false, while explicit logged-only or post-stdin persistence
// failures (or any other ambiguous error) return unknown=true so the caller
// reconciles from the log and quarantines the write ID.
func mapRunnerRequestError(msg string, isWrite bool) (error, bool) {
	mapped := mapRunnerError(msg)
	if !isWrite {
		return mapped, false
	}
	switch {
	case errors.Is(mapped, ErrStaleProcess),
		errors.Is(mapped, ErrReadOnly),
		errors.Is(mapped, ErrClosing),
		errors.Is(mapped, ErrStopped),
		errors.Is(mapped, ErrNotFound):
		return mapped, false
	case strings.Contains(msg, "write id conflict"),
		strings.Contains(msg, "write previously failed"):
		return mapped, false
	default:
		return mapped, true
	}
}
