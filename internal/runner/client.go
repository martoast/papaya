package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/martoast/papaya/internal/sshx"
)

const (
	defaultRemoteBinPath = "$HOME/.local/bin/papaya-runner"
	defaultRemoteState   = "$HOME/.local/state/papaya"
	defaultWriteTimeout  = 35 * time.Second
	defaultStartTimeout  = 30 * time.Second
	startProbeInterval   = 50 * time.Millisecond
)

var (
	// ErrWriteOutcomeUnknown is returned by Conn.Write when a write frame began
	// transport handoff and the context was cancelled, the deadline expired, or
	// the stream closed before an acknowledgement arrived. Callers must treat
	// the write outcome as unknown and reconcile from replay on the runner log
	// (docs/chat/12-review-resolutions.md R1).
	ErrWriteOutcomeUnknown = errors.New("runner: write outcome unknown; reconcile from replay")

	// ErrDuplicateWriteID is returned by Conn.Write when a write with the same
	// idempotency key is already in flight on this connection.
	ErrDuplicateWriteID = errors.New("runner: write id already in flight")
)

var safeThreadIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

// AccountIdentity is the canonical effective OS identity on a machine, bound to
// the canonical machine identity and normalized base-10 numeric UID from
// `id -u` so two SSH login aliases for the same OS account resolve to the same
// claim (docs/chat/12-review-resolutions.md T3).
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

// SSHClientConfig configures an SSHClient backed by sshx.Pool.
type SSHClientConfig struct {
	Pool            *sshx.Pool
	ExpectedVersion string
	// RemoteBinPath is the path to papaya-runner on the remote host.
	// Defaults to "$HOME/.local/bin/papaya-runner".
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
}

// SSHClient implements Client by running papaya-runner subcommands over
// sshx.OpenExec on pooled SSH connections.
type SSHClient struct {
	cfg     SSHClientConfig
	idMu    sync.Mutex
	idCache map[idCacheKey]idCacheEntry
}

var _ Client = (*SSHClient)(nil)

// NewSSHClient creates a Client backed by sshx.Pool.
func NewSSHClient(cfg SSHClientConfig) (*SSHClient, error) {
	if cfg.Pool == nil {
		return nil, errors.New("runner: sshx.Pool is required")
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
	c := &SSHClient{
		cfg:     cfg,
		idCache: make(map[idCacheKey]idCacheEntry),
	}
	cfg.Pool.AddOnDeath(func(_, _ string, dead *ssh.Client, _ error) {
		c.idMu.Lock()
		for k, v := range c.idCache {
			if v.client == dead {
				delete(c.idCache, k)
			}
		}
		c.idMu.Unlock()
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

// openExecContext bounds SSH session creation and exec acceptance by ctx so a
// server that withholds the session-open or exec reply cannot stall the caller.
func openExecContext(ctx context.Context, client *ssh.Client, cmd string) (*sshx.Exec, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	type res struct {
		ex  *sshx.Exec
		err error
	}
	ch := make(chan res, 1)
	go func() {
		ex, err := sshx.OpenExec(client, cmd)
		ch <- res{ex: ex, err: err}
	}()
	select {
	case r := <-ch:
		return r.ex, r.err
	case <-ctx.Done():
		go func() {
			if r := <-ch; r.err == nil && r.ex != nil {
				_ = r.ex.Close()
			}
		}()
		return nil, ctx.Err()
	}
}

func execCaptureOnClient(ctx context.Context, sshClient *ssh.Client, cmd string, stdin []byte) (stdout, stderr []byte, err error) {
	ex, err := openExecContext(ctx, sshClient, cmd)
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
	sshClient, release, err := c.cfg.Pool.Acquire(ctx, t.Host, t.User)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	return execCaptureOnClient(ctx, sshClient, cmd, stdin)
}

type versionResp struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
}

func (c *SSHClient) probeVersion(ctx context.Context, t Target) (versionResp, error) {
	out, stderr, err := c.execCapture(ctx, t, c.runnerCmdPrefix()+" version", nil)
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
// atomically uploading it into a private, user-owned directory using an
// exclusively created temp file (mktemp under umask 077, chmod 0700, mv -f)
// if missing or outdated.
func (c *SSHClient) EnsureBinary(ctx context.Context, t Target) (string, error) {
	if vr, err := c.probeVersion(ctx, t); err == nil && vr.Version != "" {
		if c.cfg.ExpectedVersion == "" || vr.Version == c.cfg.ExpectedVersion {
			return vr.Version, nil
		}
	}

	if c.cfg.BinaryProvider == nil {
		return "", errors.New("runner: binary missing or outdated and no BinaryProvider configured")
	}

	out, stderr, err := c.execCapture(ctx, t, "uname -s && uname -m", nil)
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

	// Validate destination directory ownership/permissions (not a symlink, owned
	// by effective user, not group/world-writable), refuse symlink targets, and
	// create the temp file exclusively under umask 077 before streaming bytes.
	binExpr := remotePathExpr(c.cfg.RemoteBinPath)
	uploadCmd := fmt.Sprintf(
		`set -eu
umask 077
bin=%s
dir=$(dirname "$bin")
if [ -L "$dir" ]; then echo "unsafe destination: parent is symlink" >&2; exit 1; fi
mkdir -p -m 0700 "$dir"
if [ ! -d "$dir" ] || [ -L "$dir" ]; then echo "unsafe destination: parent is not a directory" >&2; exit 1; fi
if [ ! -O "$dir" ]; then echo "unsafe destination: parent not owned by user" >&2; exit 1; fi
mode=$(ls -ld "$dir" | awk '{print $1}')
case "$mode" in
  d???------*) ;;
  *) echo "unsafe destination: parent permissions $mode" >&2; exit 1 ;;
esac
if [ -L "$bin" ]; then echo "unsafe destination: binary path is symlink" >&2; exit 1; fi
tmp=$(mktemp "$dir/.papaya-runner.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cat > "$tmp"
chmod 0700 "$tmp"
mv -f "$tmp" "$bin"
trap - EXIT`,
		binExpr,
	)
	if _, ustderr, err := c.execCapture(ctx, t, uploadCmd, binBytes); err != nil {
		return "", fmt.Errorf("runner: atomic upload failed: %w (%s)", err, strings.TrimSpace(string(ustderr)))
	}

	vr, err := c.probeVersion(ctx, t)
	if err != nil {
		return "", fmt.Errorf("runner: verify uploaded binary: %w", err)
	}
	if c.cfg.ExpectedVersion != "" && vr.Version != c.cfg.ExpectedVersion {
		return "", fmt.Errorf("runner: uploaded binary version %q != expected %q", vr.Version, c.cfg.ExpectedVersion)
	}
	return vr.Version, nil
}

func (c *SSHClient) resolveIdentityOnClient(ctx context.Context, sshClient *ssh.Client, t Target) (AccountIdentity, error) {
	stdout, stderr, err := execCaptureOnClient(ctx, sshClient, "id -u", nil)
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
	sshClient, release, err := c.cfg.Pool.Acquire(ctx, t.Host, t.User)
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
	sshClient, release, err := c.cfg.Pool.Acquire(ctx, t.Host, t.User)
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

func (c *SSHClient) waitExistingThreadReady(ctx context.Context, t Target, threadID string) error {
	for {
		infos, err := c.List(ctx, t)
		if err == nil {
			for _, info := range infos {
				if info.Thread == threadID && info.State == StateRunning && info.AgentPID > 0 {
					return nil
				}
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("runner: start %s: existing runner not ready before deadline: %w", threadID, ctx.Err())
		}
		timer := time.NewTimer(startProbeInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("runner: start %s: existing runner not ready before deadline: %w", threadID, ctx.Err())
		case <-timer.C:
		}
	}
}

// Start launches the runner and agent for spec.Thread under a bounded startup
// deadline covering SSH session setup, exec acceptance, and readiness.
// On exit 0 it requires a valid structured ready record; on lock contention
// ("already running") it performs a bounded positive probe of the existing
// thread's running agent process rather than blindly returning nil.
func (c *SSHClient) Start(ctx context.Context, t Target, spec Spec) error {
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
	stdout, stderr, err := c.execCapture(startCtx, t, cmd, rawSpec)
	if err != nil {
		if startCtx.Err() != nil {
			return fmt.Errorf("runner: start %s: %w", spec.Thread, startCtx.Err())
		}
		combined := string(stderr) + " " + string(stdout)
		if strings.Contains(combined, "already running") {
			return c.waitExistingThreadReady(startCtx, t, spec.Thread)
		}
		return fmt.Errorf("runner: start %s: %w (%s)", spec.Thread, err, strings.TrimSpace(combined))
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
		if strings.Contains(msg, ErrNotFound.Error()) {
			return ErrNotFound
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

// RemoveState removes the per-thread state directory on t.
func (c *SSHClient) RemoveState(ctx context.Context, t Target, threadID string) error {
	if err := validateThreadID(threadID); err != nil {
		return err
	}
	stateBase := c.cfg.StateDir
	if stateBase == "" {
		stateBase = defaultRemoteState
	}
	threadDir := stateBase + "/threads/" + threadID
	cmd := "rm -rf " + remotePathExpr(threadDir)
	_, stderr, err := c.execCapture(ctx, t, cmd, nil)
	if err != nil {
		return fmt.Errorf("runner: remove state %s: %w (%s)", threadID, err, strings.TrimSpace(string(stderr)))
	}
	return nil
}

// Attach opens a streaming attach session to threadID over sshx.OpenExec.
func (c *SSHClient) Attach(ctx context.Context, t Target, threadID string, afterSeq int64, gen int64) (Conn, error) {
	if err := validateThreadID(threadID); err != nil {
		return nil, err
	}
	sshClient, release, err := c.cfg.Pool.Acquire(ctx, t.Host, t.User)
	if err != nil {
		return nil, err
	}
	cmd := fmt.Sprintf("%s attach --thread %s --after %d --gen %d",
		c.runnerCmdPrefix(), shellQuote(threadID), afterSeq, gen)
	ex, err := openExecContext(ctx, sshClient, cmd)
	if err != nil {
		release()
		return nil, err
	}

	// Drain stderr in the background so a verbose runner cannot stall the channel.
	go func() { _, _ = io.Copy(io.Discard, ex.Stderr()) }()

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
			_ = ex.Close()
			release()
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
		ex:           ex,
		release:      release,
		hello:        hello,
		writeTimeout: c.cfg.WriteTimeout,
		sendSem:      make(chan struct{}, 1),
		frames:       make(chan RunnerFrame, 256),
		closeCh:      make(chan struct{}),
		done:         make(chan struct{}),
		pending:      make(map[string]*pendingWrite),
	}
	go sc.readLoop(reader)
	return sc, nil
}

type writeAck struct {
	seq     int64
	err     error
	unknown bool
}

type pendingWrite struct {
	ch chan writeAck
}

type sshConn struct {
	ex           *sshx.Exec
	release      func()
	releaseOnce  sync.Once
	hello        RunnerFrame
	writeTimeout time.Duration

	// sendSem is a 1-slot semaphore serializing sends to ex.stdin while
	// remaining cancellable by caller ctx or Close.
	sendSem chan struct{}

	frames  chan RunnerFrame
	closeCh chan struct{} // closed by Close() to unblock readLoop and senders
	done    chan struct{} // closed by readLoop on exit
	readErr error

	pendMu  sync.Mutex
	pending map[string]*pendingWrite
	closed  bool
	closeOp sync.Once
	autoSeq int64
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

func (c *sshConn) removePending(id string, pw *pendingWrite) {
	c.pendMu.Lock()
	if c.pending[id] == pw {
		delete(c.pending, id)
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
			c.pendMu.Lock()
			pw, ok := c.pending[f.ID]
			if ok {
				delete(c.pending, f.ID)
			}
			c.pendMu.Unlock()
			if ok {
				if f.Kind == "ack" {
					if f.Seq <= 0 {
						pw.ch <- writeAck{err: fmt.Errorf("runner: malformed ack for %q: non-positive seq %d", f.ID, f.Seq)}
					} else {
						pw.ch <- writeAck{seq: f.Seq}
					}
				} else {
					pw.ch <- writeAck{err: mapRunnerError(f.Msg)}
				}
				continue
			}
			// Late ack for a cancelled write: drop quietly without stalling frames.
			if f.Kind == "ack" {
				continue
			}
		}
		select {
		case c.frames <- f:
		case <-c.closeCh:
			c.readErr = io.EOF
			return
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
		c.autoSeq++
		id = "w_" + strconv.FormatInt(c.autoSeq, 10)
	}
	if _, exists := c.pending[id]; exists {
		c.pendMu.Unlock()
		return 0, fmt.Errorf("%w: %s", ErrDuplicateWriteID, id)
	}
	pw := &pendingWrite{ch: make(chan writeAck, 1)}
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
		c.removePending(id, pw)
		if handedOff {
			return 0, fmt.Errorf("%w: %w", ErrWriteOutcomeUnknown, err)
		}
		return 0, err
	}

	select {
	case ack := <-pw.ch:
		if ack.err != nil {
			if ack.unknown {
				return 0, fmt.Errorf("%w: %w", ErrWriteOutcomeUnknown, ack.err)
			}
			return 0, ack.err
		}
		return ack.seq, nil
	case <-writeCtx.Done():
		c.removePending(id, pw)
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

// Stop submits an attached stop request for proc to the runner stream.
// Confirmation does not arrive as the return value of Stop: callers must read
// the runner stream via Next and verify the outcome (a "state" frame with
// StateStopped, or an "err" frame with ErrStaleProcess when proc is stale and
// the replacement process was left running). Callers should pass a
// process-qualified proc except for an explicit user force stop.
func (c *sshConn) Stop(ctx context.Context, proc string, force bool) error {
	_, err := c.sendHubFrame(ctx, HubFrame{Kind: "stop", Proc: proc, Force: force})
	return err
}

func (c *sshConn) Close() error {
	var err error
	c.closeOp.Do(func() {
		close(c.closeCh)
		c.failPendingWaiters(io.EOF)
		err = c.ex.Close()
		<-c.done
		c.releaseLease()
		_ = c.ex.Wait()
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
	case strings.Contains(msg, ErrNotFound.Error()):
		return ErrNotFound
	default:
		return errors.New("runner: " + msg)
	}
}
