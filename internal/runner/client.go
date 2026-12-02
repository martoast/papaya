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

	"github.com/martoast/papaya/internal/sshx"
)

const (
	defaultRemoteBinPath = "$HOME/.local/bin/papaya-runner"
	defaultRemoteState   = "$HOME/.local/state/papaya"
	defaultWriteTimeout  = 35 * time.Second
	defaultStartTimeout  = 30 * time.Second
)

var safeThreadIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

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
	// StartTimeout bounds how long Start waits for papaya-runner to report
	// ready (defaults to 30 s) so a stalled startup cannot block the hub.
	StartTimeout time.Duration
}

// SSHClient implements Client by running papaya-runner subcommands over
// sshx.OpenExec on pooled SSH connections.
type SSHClient struct {
	cfg     SSHClientConfig
	idMu    sync.Mutex
	idCache map[Target]string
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
	return &SSHClient{
		cfg:     cfg,
		idCache: make(map[Target]string),
	}, nil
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

func (c *SSHClient) execCapture(ctx context.Context, t Target, cmd string, stdin []byte) (stdout, stderr []byte, err error) {
	sshClient, release, err := c.cfg.Pool.Acquire(ctx, t.Host, t.User)
	if err != nil {
		return nil, nil, err
	}
	defer release()

	ex, err := sshx.OpenExec(sshClient, cmd)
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

	// Cancel the exec channel if ctx is cancelled while waiting for exit.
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
// atomically uploading it (write temp, chmod 0700, mv -f) if missing or outdated.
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

	// Atomic upload: create parent dir (0700), write temp file in same directory,
	// chmod 0700, mv -f into place. Clean up temp file on failure.
	binExpr := remotePathExpr(c.cfg.RemoteBinPath)
	uploadCmd := fmt.Sprintf(
		`bin=%s; dir=$(dirname "$bin"); mkdir -p -m 0700 "$dir" && tmp="$bin.tmp.$$" && trap 'rm -f "$tmp"' EXIT && cat > "$tmp" && chmod 0700 "$tmp" && mv -f "$tmp" "$bin" && trap - EXIT`,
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

// EffectiveIdentity resolves the effective OS identity (numeric UID from
// `id -u`) for t and caches it per (Host, User) so machine-account claims key
// on the real OS account rather than an SSH alias (12 T3).
func (c *SSHClient) EffectiveIdentity(ctx context.Context, t Target) (string, error) {
	c.idMu.Lock()
	if uid, ok := c.idCache[t]; ok {
		c.idMu.Unlock()
		return uid, nil
	}
	c.idMu.Unlock()

	stdout, stderr, err := c.execCapture(ctx, t, "id -u", nil)
	if err != nil {
		return "", fmt.Errorf("runner: resolve effective uid: %w (%s)", err, strings.TrimSpace(string(stderr)))
	}
	uid := strings.TrimSpace(string(stdout))
	if uid == "" {
		return "", errors.New("runner: empty output from id -u")
	}
	if _, err := strconv.ParseUint(uid, 10, 64); err != nil {
		return "", fmt.Errorf("runner: invalid uid %q from id -u", uid)
	}

	c.idMu.Lock()
	c.idCache[t] = uid
	c.idMu.Unlock()
	return uid, nil
}

// Start launches the runner and agent for spec.Thread under a bounded startup
// deadline. If a runner for the thread is already running with an agent
// process, Start changes nothing and returns nil (contract 873988b).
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
		combined := string(stderr) + " " + string(stdout)
		if strings.Contains(combined, "already running") {
			return nil
		}
		return fmt.Errorf("runner: start %s: %w (%s)", spec.Thread, err, strings.TrimSpace(combined))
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
	ex, err := sshx.OpenExec(sshClient, cmd)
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
		frames:       make(chan RunnerFrame, 256),
		done:         make(chan struct{}),
		pending:      make(map[string]chan writeAck),
	}
	go sc.readLoop(reader)
	return sc, nil
}

type writeAck struct {
	seq int64
	err error
}

type sshConn struct {
	ex           *sshx.Exec
	release      func()
	hello        RunnerFrame
	writeTimeout time.Duration

	writeMu sync.Mutex

	frames  chan RunnerFrame
	done    chan struct{}
	readErr error

	pendMu  sync.Mutex
	pending map[string]chan writeAck
	closed  bool
	closeOp sync.Once
	autoSeq int64
}

func (c *sshConn) Hello() RunnerFrame { return c.hello }

func (c *sshConn) readLoop(r *bufio.Reader) {
	defer func() {
		c.pendMu.Lock()
		c.closed = true
		pend := c.pending
		c.pending = nil
		err := c.readErr
		if err == nil {
			err = io.EOF
		}
		c.pendMu.Unlock()
		for _, ch := range pend {
			ch <- writeAck{err: err}
		}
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
			ch, ok := c.pending[f.ID]
			if ok {
				delete(c.pending, f.ID)
			}
			c.pendMu.Unlock()
			if ok {
				if f.Kind == "ack" {
					ch <- writeAck{seq: f.Seq}
				} else {
					ch <- writeAck{err: mapRunnerError(f.Msg)}
				}
				continue
			}
		}
		select {
		case c.frames <- f:
		case <-c.done:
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

func (c *sshConn) sendHubFrame(f HubFrame) error {
	raw, err := json.Marshal(f)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_, err = c.ex.Write(raw)
	return err
}

func (c *sshConn) Write(ctx context.Context, proc string, id string, line json.RawMessage, redact []string) (int64, error) {
	c.pendMu.Lock()
	if c.closed {
		c.pendMu.Unlock()
		return 0, io.EOF
	}
	if id == "" {
		c.autoSeq++
		id = "w_" + strconv.FormatInt(c.autoSeq, 10)
	}
	ch := make(chan writeAck, 1)
	c.pending[id] = ch
	c.pendMu.Unlock()

	if err := c.sendHubFrame(HubFrame{
		Kind:   "write",
		ID:     id,
		Proc:   proc,
		Line:   line,
		Redact: redact,
	}); err != nil {
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return 0, err
	}

	timer := time.NewTimer(c.writeTimeout)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return 0, ctx.Err()
	case <-timer.C:
		c.pendMu.Lock()
		delete(c.pending, id)
		c.pendMu.Unlock()
		return 0, context.DeadlineExceeded
	case ack := <-ch:
		return ack.seq, ack.err
	}
}

func (c *sshConn) SetIdleOK(_ context.Context, ok bool, proc string, seq int64) error {
	v := ok
	return c.sendHubFrame(HubFrame{Kind: "idle_ok", V: &v, Proc: proc, Seq: seq})
}

func (c *sshConn) Tail(_ context.Context, id, path string, from int64) error {
	return c.sendHubFrame(HubFrame{Kind: "tail", ID: id, Path: path, From: from})
}

func (c *sshConn) Untail(_ context.Context, id string) error {
	return c.sendHubFrame(HubFrame{Kind: "untail", ID: id})
}

func (c *sshConn) MCPResult(_ context.Context, id string, payload json.RawMessage) error {
	return c.sendHubFrame(HubFrame{Kind: "mcp_result", ID: id, Payload: payload})
}

func (c *sshConn) Stop(_ context.Context, proc string, force bool) error {
	return c.sendHubFrame(HubFrame{Kind: "stop", Proc: proc, Force: force})
}

func (c *sshConn) Close() error {
	var err error
	c.closeOp.Do(func() {
		err = c.ex.Close()
		_ = c.ex.Wait()
		if c.release != nil {
			c.release()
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
	case strings.Contains(msg, ErrNotFound.Error()):
		return ErrNotFound
	default:
		return errors.New("runner: " + msg)
	}
}
