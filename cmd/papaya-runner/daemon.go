package main

import (
	"bufio"
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

const (
	heartbeatInterval      = 20 * time.Second
	defaultIntWait         = 10 * time.Second
	defaultTermWait        = 5 * time.Second
	maxMCPInFlight         = 8
	defaultMCPTimeout      = 60 * time.Second
	defaultMaxSubFrames    = 256
	defaultMaxSubBytes     = 4 << 20 // 4 MB queued per subscriber before stalling disconnect
	defaultSubWriteTimeout = 30 * time.Second
)

// clock abstracts time for fake-clock unit tests of the R6 idle-close races.
type clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) timerHandle
}

type timerHandle interface {
	Stop() bool
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) AfterFunc(d time.Duration, f func()) timerHandle {
	return time.AfterFunc(d, f)
}

// sockHello is the first JSON frame sent by a local client connecting to runner.sock.
// Local security boundary:
//   - OS-account boundary (runner.sock 0600 inside 0700 thread dir owned by euid):
//     attach, stop, list, start, fetch.
//   - Process-token boundary (OS-account + per-process random token & proc ID):
//     mcp (requires PAPAYA_MCP_TOKEN and PAPAYA_MCP_PROC matching the live agent).
type sockHello struct {
	Kind  string `json:"k"` // "attach" | "mcp" | "stop"
	Gen   int64  `json:"gen,omitempty"`
	After int64  `json:"after,omitempty"`
	Force bool   `json:"force,omitempty"`
	// mcp auth (12 Part 4 T4): per-process random token & proc from launch env
	Token string `json:"token,omitempty"`
	Proc  string `json:"proc,omitempty"`
}

type queuedFrame struct {
	frame runner.RunnerFrame
	size  int
}

type subscriber struct {
	gen       int64
	conn      net.Conn
	maxFrames int
	maxBytes  int

	mu          sync.Mutex
	queue       []queuedFrame
	queuedBytes int
	closed      bool
	stalled     bool

	notify chan struct{}
	done   chan struct{}
	once   sync.Once
}

func newSubscriber(conn net.Conn, gen int64, maxFrames, maxBytes int) *subscriber {
	if maxFrames <= 0 {
		maxFrames = defaultMaxSubFrames
	}
	if maxBytes <= 0 {
		maxBytes = defaultMaxSubBytes
	}
	return &subscriber{
		gen:       gen,
		conn:      conn,
		maxFrames: maxFrames,
		maxBytes:  maxBytes,
		notify:    make(chan struct{}, 1),
		done:      make(chan struct{}),
	}
}

func (s *subscriber) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.once.Do(func() {
		close(s.done)
	})
}

func (s *subscriber) abortConn() {
	s.close()
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

func estimateFrameBytes(f runner.RunnerFrame) int {
	return 128 + len(f.Line) + len(f.Payload) + len(f.Msg)
}

// emit enqueues f into s's bounded queue without blocking or doing network I/O.
// A single valid line larger than maxBytes is admitted when the queue is empty
// (up to runner.MaxLineBytes+4096) so a healthy reader can drain valid large
// lines without an endless drop/reconnect loop; once queued data backs up, a
// stalled subscriber is disconnected immediately.
func (s *subscriber) emit(f runner.RunnerFrame) bool {
	size := estimateFrameBytes(f)
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return false
	}
	overFrames := len(s.queue) >= s.maxFrames
	overBytes := s.maxBytes > 0 && len(s.queue) >= 4 && s.queuedBytes+size > s.maxBytes
	tooLarge := size > runner.MaxLineBytes+4096
	if overFrames || overBytes || tooLarge {
		s.stalled = true
		s.closed = true
		s.queue = nil
		s.queuedBytes = 0
		s.mu.Unlock()
		s.abortConn()
		return false
	}
	s.queue = append(s.queue, queuedFrame{frame: f, size: size})
	s.queuedBytes += size
	s.mu.Unlock()

	select {
	case s.notify <- struct{}{}:
	default:
	}
	return true
}

func (s *subscriber) dequeue() (runner.RunnerFrame, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.queue) == 0 {
		return runner.RunnerFrame{}, false
	}
	qf := s.queue[0]
	s.queue[0] = queuedFrame{}
	s.queue = s.queue[1:]
	if len(s.queue) == 0 {
		s.queue = nil
	}
	s.queuedBytes -= qf.size
	if s.queuedBytes < 0 {
		s.queuedBytes = 0
	}
	return qf.frame, true
}

type mcpWaiter struct {
	owner *subscriber
	gen   int64
	ch    chan json.RawMessage
	timer timerHandle
	// rpcID is the agent's JSON-RPC id of the call: every answer, a failure
	// included, carries it, or the agent cannot match it to the call and
	// waits for it forever (Alex, 2026-12-14: a tool call in flight across a
	// hub restart hung for good).
	rpcID json.RawMessage
}

type daemonConfig struct {
	threadDir         string
	ancestorStopDir   string // stop ancestor writability check here (typically $HOME)
	attachmentsDir    string // optional: checked 0700 + euid if set
	agentConfigDir    string // optional: checked 0700 + euid if set
	spec              runner.Spec
	maxSegmentBytes   int64
	intWait           time.Duration
	termWait          time.Duration
	idleCloseDur      time.Duration
	stdinWriteTimeout time.Duration
	mcpTimeout        time.Duration
	mcpCallTimeout    time.Duration // tools/call; 0 = defaultMCPCallTimeout
	maxSubFrames      int
	maxSubBytes       int
	subWriteTimeout   time.Duration
	groupDrainTimeout time.Duration
	credReqTimeout    time.Duration // credential socket: time allowed for the request line (default 2 s)
	clk               clock
	readyNotify       func(Meta)

	// Test-only hooks (nil in production).
	beforePublish  func(runner.Line)
	injectWriteErr func(step string) error
	injectSyncErr  func(step string) error
	beforeStdout   func()
	afterReserve   func()
}

type daemon struct {
	cfg daemonConfig
	clk clock
	log *EventLog

	ln     net.Listener
	stderr *cappedFileWriter

	cmd   *exec.Cmd
	stdin *deadlinePipe

	// cred is the credential socket and the one credential held for this
	// process (cred.go); nil when the spec did not ask for it.
	cred *credServer

	// T4: per-process random token for `papaya-runner mcp --thread <id>` on runner.sock.
	mcpToken   string
	mcpSem     chan struct{}
	mcpSeq     atomic.Int64
	mcpMu      sync.Mutex
	mcpPending map[string]*mcpWaiter

	// Ordered live publication state: guarantees every subscriber sees lines in
	// strict contiguous Seq order without holding EventLog.mu over network I/O.
	pubMu        sync.Mutex
	publishedSeq int64
	pendingLines map[int64]runner.Line
	pubSubs      map[*subscriber]struct{}

	// Lock ordering: EventLog.mu -> d.mu -> d.mcpMu (never invert).
	mu             sync.Mutex
	dispatchCond   *sync.Cond
	dispatchActive int
	state          runner.State
	logID          string
	proc           string
	procSeq        int64
	agentPID       int
	writerGen      int64
	writerSub      *subscriber
	subs           map[*subscriber]struct{}
	eligible       bool
	eligibleSince  time.Time
	idleTimer      timerHandle
	closing        bool
	writesInFlight int
	readsPending   int
	stopReason     string
	stopConfirmed  bool
	stopOnce       sync.Once
	exited         chan struct{}
	exitCode       int
}

func runDaemon(cfg daemonConfig) error {
	if len(cfg.spec.Argv) == 0 {
		return errors.New("spec.argv is empty")
	}
	if err := ensurePrivateDir(cfg.threadDir, cfg.ancestorStopDir); err != nil {
		return fmt.Errorf("thread dir preflight: %w", err)
	}
	if cfg.attachmentsDir != "" {
		if err := ensurePrivateDir(cfg.attachmentsDir, cfg.ancestorStopDir); err != nil {
			return fmt.Errorf("attachments dir preflight: %w", err)
		}
	}
	if cfg.agentConfigDir != "" {
		if err := checkPrivateDir(cfg.agentConfigDir, cfg.ancestorStopDir); err != nil {
			return fmt.Errorf("agent config dir preflight: %w", err)
		}
	}
	if cfg.spec.Cwd == runner.ScratchPlaceholder {
		d := filepath.Join(cfg.threadDir, "scratch")
		if !privateSubdir(d, true) {
			return fmt.Errorf("%s is not a private directory of this account", d)
		}
		cfg.spec.Cwd = d
	}
	if cfg.spec.Cwd != "" {
		if err := checkOwnedDir(cfg.spec.Cwd); err != nil {
			return fmt.Errorf("project folder preflight: %w", err)
		}
	}

	if cfg.clk == nil {
		cfg.clk = realClock{}
	}
	if cfg.intWait <= 0 {
		cfg.intWait = defaultIntWait
	}
	if cfg.termWait <= 0 {
		cfg.termWait = defaultTermWait
	}
	if cfg.stdinWriteTimeout <= 0 {
		cfg.stdinWriteTimeout = defaultStdinWriteTimeout
	}
	if cfg.mcpCallTimeout <= 0 {
		cfg.mcpCallTimeout = defaultMCPCallTimeout
	}
	if cfg.mcpTimeout <= 0 {
		cfg.mcpTimeout = defaultMCPTimeout
	}
	if cfg.subWriteTimeout <= 0 {
		cfg.subWriteTimeout = defaultSubWriteTimeout
	}
	if cfg.idleCloseDur <= 0 {
		sec := cfg.spec.IdleCloseSec
		if sec <= 0 {
			sec = runner.DefaultIdleCloseSec
		}
		cfg.idleCloseDur = time.Duration(sec) * time.Second
	}

	// Serialize one-runner-per-thread launch via an exclusive non-blocking flock
	// BEFORE unlinking runner.sock or spawning an agent process.
	lockPath := filepath.Join(cfg.threadDir, "runner.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open runner.lock: %w", err)
	}
	if err := syscall.Flock(int(lockFile.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lockFile.Close()
		return fmt.Errorf("thread %s is already running", cfg.spec.Thread)
	}
	defer func() {
		_ = syscall.Flock(int(lockFile.Fd()), syscall.LOCK_UN)
		_ = lockFile.Close()
	}()

	// Under the lock no other runner of this thread lives: whatever
	// credential-socket directory is left is a dead runner's.
	removeCredLeftovers(cfg.threadDir)

	evLog, err := OpenEventLog(cfg.threadDir, cfg.maxSegmentBytes)
	if err != nil {
		return err
	}
	evLog.injectWriteErr = cfg.injectWriteErr
	evLog.injectSyncErr = cfg.injectSyncErr
	defer evLog.Close()
	initialSeq := evLog.LastSeq()

	// Preserve LogID from meta.json when continuing an existing non-empty log;
	// mint a fresh random LogID whenever a new log is created.
	var logID string
	if initialSeq > 0 {
		if prevMeta, err := readMeta(cfg.threadDir); err == nil && prevMeta.LogID != "" {
			logID = prevMeta.LogID
		}
	}
	if logID == "" {
		logID, err = randomHex(16)
		if err != nil {
			return fmt.Errorf("generate log id: %w", err)
		}
	}

	// R1 (Part 4): process identity "<runner start id>.<n>" never repeats after restart.
	startID, err := randomHex(8)
	if err != nil {
		return fmt.Errorf("generate runner start id: %w", err)
	}
	procID := startID + ".1"

	// T4 (Part 4): per-process random token for `papaya-runner mcp` on runner.sock.
	mcpToken, err := randomHex(32)
	if err != nil {
		return fmt.Errorf("generate mcp token: %w", err)
	}

	stderrWriter, err := openCappedFile(filepath.Join(cfg.threadDir, "stderr.log"), maxStderrLogBytes)
	if err != nil {
		return err
	}
	defer stderrWriter.Close()

	sockPath := filepath.Join(cfg.threadDir, "runner.sock")
	_ = os.Remove(sockPath)
	ln, err := net.Listen("unix", sockPath)
	if err != nil {
		return fmt.Errorf("listen runner.sock: %w", err)
	}
	defer func() {
		ln.Close()
		_ = os.Remove(sockPath)
	}()
	if err := os.Chmod(sockPath, 0o600); err != nil {
		return fmt.Errorf("chmod runner.sock: %w", err)
	}

	// The agent is found here, not by exec.Command's own lookup, so a
	// non-interactive login whose PATH lacks the account's bin folders
	// still finds it, and only where it is safe to (resolve.go).
	home, _ := os.UserHomeDir()
	exe, err := resolveAgent(cfg.spec.Argv[0], os.Getenv("PATH"), home)
	if err != nil {
		return err
	}

	// The credential socket exists before the agent does, and its path and
	// the runner's own go into the agent's arguments (cred.go). Neither the
	// arguments nor the socket path are logged: the start record names the
	// executable only.
	argv := cfg.spec.Argv
	var credSrv *credServer
	if cfg.spec.CredSocket {
		runnerExe, err := runnerExecutable()
		if err != nil {
			return fmt.Errorf("credential socket: cannot find the runner's own path: %w", err)
		}
		credSrv, err = startCredServer(cfg.threadDir, cfg.clk, cfg.credReqTimeout)
		if err != nil {
			return err
		}
		// Runs on every way out: when the process has exited, and when the
		// runner fails before or after starting it.
		defer credSrv.close()
		argv, err = substituteCredArgv(argv, credSrv.path, runnerExe)
		if err != nil {
			return fmt.Errorf("credential socket: %w", err)
		}
	} else if argvNames(argv, runner.RunnerPlaceholder) {
		// The Papaya MCP server (`{{papaya:runner}} mcp`) is offered to every
		// agent, with or without a credential socket (runner.CapMCP).
		runnerExe, err := runnerExecutable()
		if err != nil {
			return fmt.Errorf("papaya tools: cannot find the runner's own path: %w", err)
		}
		argv, err = substituteRunnerArgv(argv, runnerExe)
		if err != nil {
			return fmt.Errorf("papaya tools: %w", err)
		}
	}

	stdinRead, stdinWrite, err := newAgentStdinPipe()
	if err != nil {
		return err
	}

	cmd := exec.Command(exe, argv[1:]...)
	if cfg.spec.Cwd != "" {
		cmd.Dir = cfg.spec.Cwd
	}
	envMap := make(map[string]string, len(cfg.spec.Env)+3)
	for k, v := range cfg.spec.Env {
		envMap[k] = v
	}
	if cfg.spec.CredSocket {
		for k, v := range envMap {
			if v != runner.AgentHomePlaceholder {
				continue
			}
			home, err := agentHome(cfg.threadDir, cfg.spec.AgentHomeKey)
			if err != nil {
				stdinRead.Close()
				stdinWrite.Close()
				return fmt.Errorf("agent home: %w", err)
			}
			envMap[k] = home
			if cfg.spec.Agent == runner.DriverGemini && credSrv != nil {
				credSrv.store.tokenFile = filepath.Join(home, ".gemini", "antigravity-cli", "antigravity-oauth-token")
			}
		}
	}
	var credPipeR *os.File
	if cfg.spec.CredSocket && cfg.spec.CredPipeEnv != "" && credSrv != nil {
		pr, pw, perr := os.Pipe()
		if perr != nil {
			stdinRead.Close()
			stdinWrite.Close()
			return fmt.Errorf("credential pipe: %w", perr)
		}
		credPipeR = pr
		credSrv.store.tokenPipe = pw
		cmd.ExtraFiles = append(cmd.ExtraFiles, pr)
		fdNum := 3 + len(cmd.ExtraFiles) - 1
		envMap[cfg.spec.CredPipeEnv] = strconv.Itoa(fdNum)
	}
	envMap["PAPAYA_MCP_TOKEN"] = mcpToken
	envMap["PAPAYA_MCP_PROC"] = procID
	// Where `papaya-runner mcp` finds this runner, whatever state directory
	// the runner was started with.
	envMap["PAPAYA_MCP_SOCK"] = sockPath
	// The runner's own path, for an agent that starts `papaya-runner mcp`
	// from a line on its stdin, where no placeholder is replaced (ACP).
	if exe, err := runnerExecutable(); err == nil {
		envMap["PAPAYA_RUNNER_EXE"] = exe
		// papaya-share on the agent's PATH (share.go). Without it the
		// agent can still call the share_file tool.
		if dir, err := shareShim(cfg.threadDir, exe); err == nil {
			path := envMap["PATH"]
			if path == "" {
				path = os.Getenv("PATH")
			}
			envMap["PATH"] = dir + string(os.PathListSeparator) + path
		}
	}
	runToken, err := randomHex(16)
	if err != nil {
		if credPipeR != nil {
			credPipeR.Close()
		}
		stdinRead.Close()
		stdinWrite.Close()
		return fmt.Errorf("run token: %w", err)
	}
	envMap[runTokenEnv] = runToken
	cmd.Env = buildAgentEnv(envMap, cfg.spec.UnsetEnv)
	cmd.Stdin = stdinRead
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderrWriter

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		if credPipeR != nil {
			credPipeR.Close()
		}
		stdinRead.Close()
		stdinWrite.Close()
		return fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		if credPipeR != nil {
			credPipeR.Close()
		}
		stdinRead.Close()
		stdinWrite.Close()
		return fmt.Errorf("start agent: %w", err)
	}
	if credPipeR != nil {
		credPipeR.Close() // child owns read end now
	}
	stdinRead.Close() // child owns read end now

	agentPID := cmd.Process.Pid
	meta := Meta{
		Thread:      cfg.spec.Thread,
		LogID:       logID,
		Proc:        procID,
		RunnerPID:   os.Getpid(),
		RunnerStart: procStartTime(os.Getpid()),
		AgentPID:    agentPID,
		AgentStart:  procStartTime(agentPID),
		BootID:      currentBootID(),
		RunToken:    runToken,
		Agent:       cfg.spec.Agent,
		Cwd:         cfg.spec.Cwd,
		UpdatedAt:   cfg.clk.Now().UnixMilli(),
	}
	if err := writeMeta(cfg.threadDir, meta); err != nil {
		stdinWrite.Close()
		_ = syscall.Kill(-agentPID, syscall.SIGKILL)
		_ = cmd.Wait()
		return fmt.Errorf("write meta: %w", err)
	}

	d := &daemon{
		cfg:          cfg,
		clk:          cfg.clk,
		log:          evLog,
		ln:           ln,
		stderr:       stderrWriter,
		cmd:          cmd,
		stdin:        stdinWrite,
		cred:         credSrv,
		mcpToken:     mcpToken,
		mcpSem:       make(chan struct{}, maxMCPInFlight),
		mcpPending:   make(map[string]*mcpWaiter),
		publishedSeq: initialSeq,
		pendingLines: make(map[int64]runner.Line),
		pubSubs:      make(map[*subscriber]struct{}),
		state:        runner.StateRunning,
		logID:        logID,
		proc:         procID,
		agentPID:     agentPID,
		subs:         make(map[*subscriber]struct{}),
		exited:       make(chan struct{}),
	}
	d.dispatchCond = sync.NewCond(&d.mu)

	if startLine, err := d.log.AppendEvent(runner.Event{
		Event: runner.EventStart,
		Proc:  procID,
		Exe:   exe,
	}, true); err == nil {
		d.procSeq = startLine.Seq
		d.publishLine(startLine)
	}

	if cfg.readyNotify != nil {
		cfg.readyNotify(meta)
	}

	var acceptWG sync.WaitGroup
	acceptWG.Add(1)
	go func() {
		defer acceptWG.Done()
		d.acceptLoop()
	}()

	d.readAgentStdout(stdout)

	waitErr := cmd.Wait()
	code := 0
	if waitErr != nil {
		var ee *exec.ExitError
		if errors.As(waitErr, &ee) {
			code = ee.ExitCode()
		} else {
			code = 1
		}
	}

	stdinWrite.Close()
	// The process this credential was for is gone: the token is wiped and
	// the socket and its directory removed now, before waiting for whatever
	// the process left behind in its group.
	if credSrv != nil {
		credSrv.close()
	}
	d.failAllPendingMCP("agent process exited")

	// B2 BLOCKING 2: wait until the entire agent process group has drained
	// before confirming StateStopped. If descendants outlive the leader, keep
	// waiting up to groupDrainTimeout (while stop escalation signals -pgid).
	drainTimeout := cfg.groupDrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = cfg.intWait + cfg.termWait + 2*time.Second
	}
	drainDeadline := time.Now().Add(drainTimeout)
	groupGone := !pgidAlive(agentPID)
	for !groupGone && time.Now().Before(drainDeadline) {
		time.Sleep(25 * time.Millisecond)
		groupGone = !pgidAlive(agentPID)
	}

	d.mu.Lock()
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	d.eligible = false
	d.closing = true
	reason := d.stopReason
	if reason == "" {
		reason = "exit"
	}
	d.state = runner.StateStopped
	d.exitCode = code
	d.stopConfirmed = groupGone
	subs := d.snapshotSubsLocked()
	d.mu.Unlock()

	if line, err := d.log.AppendEvent(runner.Event{
		Event:  runner.EventExit,
		Proc:   procID,
		Reason: reason,
		Code:   code,
		Stderr: stderrWriter.Tail(),
	}, true); err == nil {
		d.publishLine(line)
	}
	if groupGone {
		d.broadcastTo(subs, runner.RunnerFrame{
			Kind:   "state",
			State:  runner.StateStopped,
			Proc:   procID,
			Reason: reason,
			Code:   code,
		})
	} else {
		d.broadcastTo(subs, runner.RunnerFrame{
			Kind: "err",
			Msg:  "stop unconfirmed: process group still active",
		})
	}

	meta.UpdatedAt = cfg.clk.Now().UnixMilli()
	_ = writeMeta(cfg.threadDir, meta)

	close(d.exited)
	ln.Close()

	time.Sleep(50 * time.Millisecond)
	d.mu.Lock()
	for s := range d.subs {
		s.close()
	}
	d.mu.Unlock()
	acceptWG.Wait()
	return nil
}

func (d *daemon) readAgentStdout(stdout io.Reader) {
	r := bufio.NewReaderSize(stdout, 64*1024)
	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
		if errors.Is(err, io.EOF) {
			return
		}
		if err != nil {
			return
		}

		var trimmed []byte
		if !oversize {
			trimmed = bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				continue
			}
		}

		// R6: any line read from the agent clears eligible BEFORE being processed
		// AND marks a pending read so idle_ok(true) cannot arm while waiting on
		// the append lock.
		d.mu.Lock()
		d.eligible = false
		if d.idleTimer != nil {
			d.idleTimer.Stop()
			d.idleTimer = nil
		}
		if d.state == runner.StateIdle {
			d.state = runner.StateRunning
		}
		d.readsPending++
		d.mu.Unlock()

		if d.cfg.beforeStdout != nil {
			d.cfg.beforeStdout()
		}

		var line runner.Line
		var appendErr error
		if oversize {
			dropped, _ := json.Marshal(map[string]any{
				"event":      "line_dropped",
				"proc":       d.proc,
				"reason":     "oversize",
				"limitBytes": runner.MaxLineBytes,
			})
			line, appendErr = d.log.Append(runner.SrcRunner, d.proc, dropped, false)
		} else {
			// Acquires EventLog.mu (causal append lock): cannot land before an
			// in-flight hub write's EventWritten record (12 Part 5 R1).
			line, appendErr = d.log.Append(runner.SrcAgent, d.proc, trimmed, false)
		}

		d.mu.Lock()
		d.readsPending--
		d.mu.Unlock()

		if appendErr != nil {
			// Fail closed on log append failure: retire the agent process rather
			// than silently dropping output.
			d.requestStop(true, "log_error")
			return
		}

		d.publishLine(line)
	}
}

func (d *daemon) acceptLoop() {
	for {
		conn, err := d.ln.Accept()
		if err != nil {
			return
		}
		go d.handleLocalConn(conn)
	}
}

func (d *daemon) handleLocalConn(conn net.Conn) {
	defer conn.Close()

	r := bufio.NewReaderSize(conn, 64*1024)
	raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
	if err != nil || oversize {
		return
	}
	var hello sockHello
	if err := json.Unmarshal(raw, &hello); err != nil {
		_ = writeFrame(conn, runner.RunnerFrame{Kind: "err", Msg: "invalid hello frame"})
		return
	}

	switch hello.Kind {
	case "attach":
		d.handleAttach(conn, r, hello)
	case "mcp":
		d.handleMCPClient(conn, r, hello)
	case "stop":
		d.requestStop(hello.Force, "")
		<-d.exited
		d.mu.Lock()
		code := d.exitCode
		reason := d.stopReason
		proc := d.proc
		confirmed := d.stopConfirmed
		d.mu.Unlock()
		if !confirmed {
			_ = writeFrame(conn, runner.RunnerFrame{
				Kind: "err",
				Msg:  "stop unconfirmed: process group still active",
			})
			return
		}
		_ = writeFrame(conn, runner.RunnerFrame{
			Kind:   "state",
			State:  runner.StateStopped,
			Proc:   proc,
			Reason: reason,
			Code:   code,
		})
	default:
		_ = writeFrame(conn, runner.RunnerFrame{Kind: "err", Msg: "unknown client kind: " + hello.Kind})
	}
}

// handleMCPClient serves `papaya-runner mcp --thread <id>` over runner.sock
// after verifying the per-process random token and proc identity (12 Part 4 T4).
func (d *daemon) handleMCPClient(conn net.Conn, r *bufio.Reader, hello sockHello) {
	if subtle.ConstantTimeCompare([]byte(hello.Token), []byte(d.mcpToken)) != 1 {
		_ = writeFrame(conn, mcpErrorJSON(nil, "unauthorized mcp token"))
		return
	}
	d.mu.Lock()
	valid := hello.Proc == d.proc && !d.closing && d.state != runner.StateStopped
	d.mu.Unlock()
	if !valid {
		_ = writeFrame(conn, mcpErrorJSON(nil, "agent process has ended"))
		return
	}

	var writeMu sync.Mutex
	// One JSON-RPC message per line (MCP stdio): the hub's answer is
	// compacted, so a newline inside it can never split it. An empty answer
	// (the hub's to a notification) writes nothing.
	sendResp := func(payload json.RawMessage) {
		payload = bytes.TrimSpace(payload)
		if len(payload) == 0 {
			return
		}
		var line bytes.Buffer
		if err := json.Compact(&line, payload); err != nil {
			line.Reset()
			line.Write(mcpErrorJSON(nil, "invalid answer from the hub"))
		}
		line.WriteByte('\n')
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = conn.Write(line.Bytes())
	}

	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
		if err != nil {
			return
		}
		if oversize {
			sendResp(mcpErrorJSON(nil, "tool request exceeds size limit"))
			continue
		}
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}

		d.mu.Lock()
		stillValid := hello.Proc == d.proc && !d.closing && d.state != runner.StateStopped
		d.mu.Unlock()
		if !stillValid {
			sendResp(mcpErrorJSON(extractJSONRPCID(trimmed), "agent process has ended"))
			return
		}

		// A notification (no id: notifications/initialized, cancelled, ...)
		// is passed on and never answered.
		if !isJSONRPCRequest(trimmed) {
			d.forwardMCPNotification(append(json.RawMessage(nil), trimmed...))
			continue
		}

		select {
		case d.mcpSem <- struct{}{}:
			payload := append(json.RawMessage(nil), trimmed...)
			go func() {
				defer func() { <-d.mcpSem }()
				resp := d.forwardMCPCall(payload)
				sendResp(resp)
			}()
		default:
			sendResp(mcpErrorJSON(extractJSONRPCID(trimmed), "too many tool calls in flight (max 8)"))
		}
	}
}

func (d *daemon) forwardMCPCall(payload json.RawMessage) json.RawMessage {
	callID := "m_" + strconv.FormatInt(d.mcpSeq.Add(1), 10)
	rpcID := extractJSONRPCID(payload)

	// The agent starts its MCP servers at once; the hub may attach a moment
	// later. Wait for it rather than fail the agent's first initialize.
	d.waitMCPWriter()

	// Guard writer lookup and MCP waiter registration together under d.mu -> d.mcpMu
	// so a writer takeover cannot run failMCPForOwner before w is registered.
	d.mu.Lock()
	writer := d.writerSub
	writerGen := d.writerGen
	proc := d.proc
	if writer == nil {
		d.mu.Unlock()
		return mcpErrorJSON(rpcID, "hub is not attached")
	}
	w := &mcpWaiter{
		owner: writer,
		gen:   writerGen,
		ch:    make(chan json.RawMessage, 1),
		rpcID: rpcID,
	}
	d.mcpMu.Lock()
	timeout := d.cfg.mcpTimeout
	if jsonRPCMethod(payload) == "tools/call" {
		timeout = d.cfg.mcpCallTimeout
	}
	w.timer = d.clk.AfterFunc(timeout, func() {
		d.resolveMCP(callID, mcpErrorJSON(rpcID, "tool call timed out"))
	})
	d.mcpPending[callID] = w
	d.mcpMu.Unlock()
	d.mu.Unlock()

	if !writer.emit(runner.RunnerFrame{
		Kind:    "mcp_call",
		ID:      callID,
		Proc:    proc,
		Payload: payload,
	}) {
		d.resolveMCP(callID, mcpErrorJSON(rpcID, "hub attach closed"))
	}

	return <-w.ch
}

// defaultMCPCallTimeout bounds a tools/call: a Papaya tool may wait for
// another agent for up to 10 minutes (wait_for_agent), so it gets 11.
const defaultMCPCallTimeout = 11 * time.Minute

// mcpAttachWait is how long a Papaya tool request waits for the hub to
// attach before it is refused.
const mcpAttachWait = 30 * time.Second

// waitMCPWriter returns once a hub writer is attached, the agent process has
// ended, or mcpAttachWait has passed.
func (d *daemon) waitMCPWriter() {
	deadline := time.Now().Add(mcpAttachWait)
	for {
		d.mu.Lock()
		ready := d.writerSub != nil || d.closing || d.state == runner.StateStopped
		d.mu.Unlock()
		if ready || time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// forwardMCPNotification passes a notification on to the attached hub. No
// answer is awaited, and none is written back: whatever the hub answers to
// its call id finds no waiter and is dropped.
func (d *daemon) forwardMCPNotification(payload json.RawMessage) {
	callID := "m_" + strconv.FormatInt(d.mcpSeq.Add(1), 10)
	d.waitMCPWriter()
	d.mu.Lock()
	writer := d.writerSub
	proc := d.proc
	d.mu.Unlock()
	if writer == nil {
		return
	}
	writer.emit(runner.RunnerFrame{Kind: "mcp_call", ID: callID, Proc: proc, Payload: payload})
}

func (d *daemon) resolveMCP(callID string, payload json.RawMessage) {
	d.mcpMu.Lock()
	w, ok := d.mcpPending[callID]
	if ok {
		delete(d.mcpPending, callID)
		if w.timer != nil {
			w.timer.Stop()
		}
	}
	d.mcpMu.Unlock()
	if ok {
		select {
		case w.ch <- payload:
		default:
		}
	}
}

// resolveMCPFrom resolves callID only if sub is the exact writer subscriber and
// generation that owns the in-flight call.
func (d *daemon) resolveMCPFrom(sub *subscriber, callID string, payload json.RawMessage) {
	d.mcpMu.Lock()
	w, ok := d.mcpPending[callID]
	if !ok || w.owner != sub || w.gen != sub.gen {
		d.mcpMu.Unlock()
		return
	}
	delete(d.mcpPending, callID)
	if w.timer != nil {
		w.timer.Stop()
	}
	d.mcpMu.Unlock()
	select {
	case w.ch <- payload:
	default:
	}
}

func (d *daemon) failMCPForOwner(owner *subscriber, reason string) {
	if owner == nil {
		return
	}
	var doomed []*mcpWaiter
	d.mcpMu.Lock()
	for id, w := range d.mcpPending {
		if w.owner == owner {
			delete(d.mcpPending, id)
			doomed = append(doomed, w)
		}
	}
	d.mcpMu.Unlock()
	for _, w := range doomed {
		if w.timer != nil {
			w.timer.Stop()
		}
		select {
		case w.ch <- mcpErrorJSON(w.rpcID, reason):
		default:
		}
	}
}

func (d *daemon) failAllPendingMCP(reason string) {
	d.mcpMu.Lock()
	pending := d.mcpPending
	d.mcpPending = make(map[string]*mcpWaiter)
	d.mcpMu.Unlock()
	for _, w := range pending {
		if w.timer != nil {
			w.timer.Stop()
		}
		select {
		case w.ch <- mcpErrorJSON(w.rpcID, reason):
		default:
		}
	}
}

// isJSONRPCRequest reports whether a JSON-RPC message expects an answer:
// it has an id and a method. A notification has no id; a response (to a
// request the hub never makes through this bridge) has no method.
func isJSONRPCRequest(payload json.RawMessage) bool {
	var env struct {
		ID     json.RawMessage `json:"id"`
		Method *string         `json:"method"`
	}
	if json.Unmarshal(payload, &env) != nil {
		return true // answered with a parse error by the hub, as before
	}
	id := bytes.TrimSpace(env.ID)
	return len(id) > 0 && !bytes.Equal(id, []byte("null")) && env.Method != nil
}

// jsonRPCMethod is a JSON-RPC message's method, or "".
func jsonRPCMethod(payload json.RawMessage) string {
	var env struct {
		Method string `json:"method"`
	}
	_ = json.Unmarshal(payload, &env)
	return env.Method
}

func extractJSONRPCID(payload json.RawMessage) json.RawMessage {
	var env struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(payload, &env) == nil && len(env.ID) > 0 {
		return env.ID
	}
	return nil
}

func mcpErrorJSON(id json.RawMessage, msg string) json.RawMessage {
	resp := map[string]any{
		"jsonrpc": "2.0",
		"error":   map[string]any{"code": -32000, "message": msg},
	}
	if len(id) > 0 {
		resp["id"] = id
	} else {
		resp["id"] = nil
	}
	raw, _ := json.Marshal(resp)
	return raw
}

func (d *daemon) handleAttach(conn net.Conn, r *bufio.Reader, hello sockHello) {
	sub := newSubscriber(conn, hello.Gen, d.cfg.maxSubFrames, d.cfg.maxSubBytes)

	var supersededWriter *subscriber
	d.mu.Lock()
	// Bind writer authority to one specific subscriber and generation:
	// - Strictly higher generation takes over and revokes the previous writer.
	// - Equal generation acquires writer only if no writer is currently attached;
	//   two simultaneous equal-generation attaches cannot both write.
	tookOver := false
	if hello.Gen > d.writerGen || (hello.Gen == d.writerGen && d.writerSub == nil) {
		supersededWriter = d.writerSub
		d.writerGen = hello.Gen
		d.writerSub = sub
		tookOver = supersededWriter != nil
	}
	// Linearize takeover against any stdin dispatch already reserved by the
	// superseded writer: wait until dispatchActive drains before completing
	// takeover, while Stop remains able to interrupt a stalled write.
	if tookOver && d.dispatchCond != nil {
		for d.dispatchActive > 0 && !d.closing && d.state != runner.StateStopped {
			d.dispatchCond.Wait()
		}
	}
	state := d.state
	logID := d.logID
	proc := d.proc
	procSeq := d.procSeq
	if state == runner.StateStopped {
		procSeq = 0
	}
	agentPID := d.agentPID
	d.subs[sub] = struct{}{}
	d.mu.Unlock()

	if supersededWriter != nil {
		d.failMCPForOwner(supersededWriter, "hub writer superseded")
	}

	// Atomically capture the published watermark and register for future ordered
	// live lines under pubMu (never holds EventLog.mu).
	d.pubMu.Lock()
	watermark := d.publishedSeq
	d.pubSubs[sub] = struct{}{}
	d.pubMu.Unlock()

	defer func() {
		d.pubMu.Lock()
		delete(d.pubSubs, sub)
		d.pubMu.Unlock()

		d.mu.Lock()
		delete(d.subs, sub)
		wasWriter := d.writerSub == sub
		if wasWriter {
			d.writerSub = nil
		}
		d.mu.Unlock()
		sub.close()
		if wasWriter {
			d.failMCPForOwner(sub, "hub writer detached")
		}
	}()

	var writeMu sync.Mutex
	sendNow := func(f runner.RunnerFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		if d.cfg.subWriteTimeout > 0 {
			_ = conn.SetWriteDeadline(time.Now().Add(d.cfg.subWriteTimeout))
		}
		return writeFrame(conn, f)
	}

	resumeSeq := d.log.ResumeSeqFor(hello.After, watermark)
	if err := sendNow(runner.RunnerFrame{
		Kind:      "hello",
		Runner:    runnerVersion,
		Thread:    d.cfg.spec.Thread,
		State:     state,
		LastSeq:   watermark,
		AgentPID:  agentPID,
		Proc:      proc,
		LogID:     logID,
		ProcSeq:   procSeq,
		ResumeSeq: resumeSeq,
		Caps:      runnerCaps(),
	}); err != nil {
		return
	}

	// Replay bounded watermark from stable log files without holding any lock.
	if err := d.log.ReplayUpTo(hello.After, watermark, func(l runner.Line) error {
		return sendNow(runner.RunnerFrame{
			Kind: "line",
			Seq:  l.Seq,
			Time: l.Time,
			Src:  l.Src,
			ID:   l.ID,
			Proc: l.Proc,
			Line: l.Line,
		})
	}); err != nil {
		_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: err.Error()})
		return
	}

	if err := sendNow(runner.RunnerFrame{Kind: "synced", Seq: watermark}); err != nil {
		return
	}

	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		drain := func(ignoreErr bool) bool {
			for {
				f, ok := sub.dequeue()
				if !ok {
					return true
				}
				if f.Kind == "line" && f.Seq <= watermark {
					continue
				}
				if err := sendNow(f); err != nil {
					if !ignoreErr {
						sub.close()
					}
					return false
				}
			}
		}
		for {
			if !drain(false) {
				return
			}
			select {
			case <-sub.done:
				drain(true)
				return
			case <-sub.notify:
			case <-ticker.C:
				if err := sendNow(runner.RunnerFrame{Kind: "pong"}); err != nil {
					sub.close()
					return
				}
			}
		}
	}()

	for {
		raw, oversize, err := readLineLimited(r, runner.MaxLineBytes)
		if err != nil {
			break
		}
		if oversize {
			_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: "hub frame exceeds 32 MB limit"})
			continue
		}
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var hf runner.HubFrame
		if err := json.Unmarshal(raw, &hf); err != nil {
			// It may have been a damaged cred frame.
			wipe(raw)
			wipe(hf.Payload)
			_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: "invalid hub frame"})
			continue
		}

		switch hf.Kind {
		case "write":
			d.handleWrite(sub, sendNow, hf)
		case "idle_ok":
			if hf.V != nil {
				d.setIdleOKFrom(sub, *hf.V, hf.Proc, hf.Seq)
			}
		case "mcp_result":
			if !d.isWriterSub(sub) {
				continue
			}
			d.resolveMCPFrom(sub, hf.ID, hf.Payload)
		case "cred":
			// Never logged, never echoed: the frame's bytes are wiped as
			// soon as it is applied, and the answer names only its id.
			currentProc, err := d.handleCred(sub, hf)
			wipe(hf.Payload)
			wipe(raw)
			if hf.ID == "" {
				continue
			}
			if err != nil {
				_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Proc: currentProc, Msg: err.Error()})
				continue
			}
			_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Proc: currentProc})
		case "stop":
			currentProc, err := d.requestStopFrom(sub, hf.Force, hf.Proc, "")
			if hf.ID == "" {
				// Never emit an uncorrelated err frame for a refused stop
				// command; callers expecting correlated outcomes send hf.ID.
				continue
			}
			if err != nil {
				_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Proc: currentProc, Msg: err.Error()})
				continue
			}
			_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Proc: currentProc})
		case "ping":
			_ = sendNow(runner.RunnerFrame{Kind: "pong"})
		case "tail", "untail":
			// Phase 2 hook; accepted without error.
		default:
			_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: "unknown hub frame: " + hf.Kind})
		}
	}

	sub.close()
	<-pumpDone
}

func (d *daemon) isWriterSub(sub *subscriber) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.writerSub == sub && sub.gen == d.writerGen
}

func (d *daemon) checkWriteAuthority(sub *subscriber, proc string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writerSub != sub || sub.gen != d.writerGen {
		return runner.ErrReadOnly
	}
	if d.closing {
		return runner.ErrClosing
	}
	if d.state == runner.StateStopped {
		return runner.ErrStopped
	}
	if proc != d.proc {
		return runner.ErrStaleProcess
	}
	return nil
}

func (d *daemon) reserveDispatch(sub *subscriber, proc string) (func(), error) {
	d.mu.Lock()
	if d.writerSub != sub || sub.gen != d.writerGen {
		d.mu.Unlock()
		return nil, runner.ErrReadOnly
	}
	if d.closing {
		d.mu.Unlock()
		return nil, runner.ErrClosing
	}
	if d.state == runner.StateStopped {
		d.mu.Unlock()
		return nil, runner.ErrStopped
	}
	if proc != d.proc {
		d.mu.Unlock()
		return nil, runner.ErrStaleProcess
	}
	d.dispatchActive++
	d.mu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			d.mu.Lock()
			d.dispatchActive--
			if d.dispatchCond != nil {
				d.dispatchCond.Broadcast()
			}
			d.mu.Unlock()
		})
	}, nil
}

func (d *daemon) handleWrite(sub *subscriber, sendNow func(runner.RunnerFrame) error, hf runner.HubFrame) {
	// R1 + R6: check writer ownership, closing, stopped, proc, and clear idle
	// eligibility under d.mu BEFORE touching the log or stdin.
	d.mu.Lock()
	if d.writerSub != sub || sub.gen != d.writerGen {
		d.mu.Unlock()
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrReadOnly.Error()})
		return
	}
	if d.closing {
		d.mu.Unlock()
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrClosing.Error()})
		return
	}
	if d.state == runner.StateStopped {
		d.mu.Unlock()
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrStopped.Error()})
		return
	}
	if hf.Proc != d.proc {
		d.mu.Unlock()
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrStaleProcess.Error()})
		return
	}
	d.eligible = false
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	if d.state == runner.StateIdle {
		d.state = runner.StateRunning
	}
	d.writesInFlight++
	proc := d.proc
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		d.writesInFlight--
		d.mu.Unlock()
	}()

	// Part 5 & 6 R1: single causal append lock held across authority verification,
	// hub line fsync, takeover-linearized dispatch reservation, bounded
	// non-blocking stdin write, and written/write_failed fsync.
	hubLine, outcomeLine, existing, incomingHash, deduped, authErr, stdinErr, logErr := d.log.AppendHubWriteCausal(
		hf.ID, proc, hf.Line, hf.Redact,
		func() error {
			return d.checkWriteAuthority(sub, proc)
		},
		func() (func(), error) {
			return d.reserveDispatch(sub, proc)
		},
		func(unredacted []byte) error {
			if d.cfg.afterReserve != nil {
				d.cfg.afterReserve()
			}
			payload := append(bytes.TrimRight(unredacted, "\r\n"), '\n')
			return d.stdin.WriteAll(payload, d.cfg.stdinWriteTimeout)
		},
	)

	// Publish any durably appended lines in strict sequence order before handling errors.
	if hubLine.Seq > 0 && !deduped {
		d.publishLine(hubLine)
	}
	if outcomeLine.Seq > 0 {
		d.publishLine(outcomeLine)
	}

	if authErr != nil {
		if logErr != nil {
			d.requestStop(true, "log_error")
		}
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: authErr.Error()})
		return
	}

	if deduped {
		if existing.Proc != "" && existing.Proc != proc {
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrStaleProcess.Error()})
			return
		}
		if existing.PayloadHash != "" && existing.PayloadHash != incomingHash {
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: "write id conflict: payload mismatch"})
			return
		}
		switch existing.State {
		case "written":
			_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Seq: existing.Seq, Deduped: true})
		case "write_failed":
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: "write previously failed"})
		default:
			// "logged" (uncertain delivery): NEVER acknowledge.
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: "write delivery uncertain (logged only)"})
		}
		return
	}

	if stdinErr != nil {
		// Part 4 & 6 R1: a failed/partial/timed-out write retires the process,
		// even if persisting EventWriteFailed also failed.
		d.requestStop(true, "write_failed")
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: stdinErr.Error()})
		return
	}

	if logErr != nil {
		// Fail closed on log persistence failure (whether intent or written marker):
		// retire the process and never send ACK.
		d.requestStop(true, "log_error")
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: logErr.Error()})
		return
	}

	_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Seq: hubLine.Seq, Deduped: false})
}

// setIdleOKFrom enforces writer authority and applies the idle_ok hint under
// the same d.mu critical section (no check-then-act gap across takeover).
func (d *daemon) setIdleOKFrom(sub *subscriber, ok bool, proc string, seq int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.writerSub != sub || sub.gen != d.writerGen {
		return
	}
	d.setIdleOKLocked(ok, proc, seq)
}

func (d *daemon) setIdleOK(ok bool, proc string, seq int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.setIdleOKLocked(ok, proc, seq)
}

func (d *daemon) setIdleOKLocked(ok bool, proc string, seq int64) {
	if d.closing || d.state == runner.StateStopped {
		return
	}
	if !ok {
		d.eligible = false
		if d.idleTimer != nil {
			d.idleTimer.Stop()
			d.idleTimer = nil
		}
		if d.state == runner.StateIdle {
			d.state = runner.StateRunning
		}
		return
	}
	if d.writesInFlight > 0 || d.readsPending > 0 || proc != d.proc || seq != d.log.LastSeq() {
		// Stale or in-flight idle_ok hint: ignore.
		return
	}
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	d.eligible = true
	d.eligibleSince = d.clk.Now()
	d.state = runner.StateIdle
	d.idleTimer = d.clk.AfterFunc(d.cfg.idleCloseDur, d.onIdleTimeout)
}

func (d *daemon) onIdleTimeout() {
	d.mu.Lock()
	if !d.eligible || d.closing || d.state == runner.StateStopped || d.writesInFlight > 0 || d.readsPending > 0 {
		d.mu.Unlock()
		return
	}
	d.closing = true
	d.eligible = false
	d.idleTimer = nil
	d.mu.Unlock()

	d.requestStop(false, "idle")
}

// publishLine delivers durably appended lines to all live subscribers in strict
// contiguous Seq order without ever performing network I/O under a lock.
func (d *daemon) publishLine(l runner.Line) {
	if l.Seq <= 0 {
		return
	}
	if d.cfg.beforePublish != nil {
		d.cfg.beforePublish(l)
	}

	d.pubMu.Lock()
	defer d.pubMu.Unlock()

	if l.Seq <= d.publishedSeq {
		return
	}
	d.pendingLines[l.Seq] = l
	for {
		next, ok := d.pendingLines[d.publishedSeq+1]
		if !ok {
			break
		}
		delete(d.pendingLines, d.publishedSeq+1)
		d.publishedSeq = next.Seq
		frame := runner.RunnerFrame{
			Kind: "line",
			Seq:  next.Seq,
			Time: next.Time,
			Src:  next.Src,
			ID:   next.ID,
			Proc: next.Proc,
			Line: next.Line,
		}
		for s := range d.pubSubs {
			s.emit(frame)
		}
	}
}

// requestStopFrom enforces writer authority AND optional process binding under
// the same d.mu critical section as setting closing/stopReason (4d02304):
//   - Non-writer -> runner.ErrReadOnly
//   - Non-empty proc != d.proc -> runner.ErrStaleProcess
//   - Empty proc -> unconditional stop (person's own force stop)
func (d *daemon) requestStopFrom(sub *subscriber, force bool, proc, reason string) (string, error) {
	d.mu.Lock()
	currentProc := d.proc
	if d.writerSub != sub || sub.gen != d.writerGen {
		d.mu.Unlock()
		return currentProc, runner.ErrReadOnly
	}
	if proc != "" && proc != currentProc {
		d.mu.Unlock()
		return currentProc, runner.ErrStaleProcess
	}
	pgid := d.markStoppingLocked(force, reason)
	d.mu.Unlock()
	d.signalStop(pgid, force)
	return currentProc, nil
}

// requestStop NEVER waits for the append lock (12 Part 6 R1): it signals the
// process group and closes the runner's end of stdin, which makes any blocked
// write return immediately and release the append lock.
func (d *daemon) requestStop(force bool, reason string) {
	d.mu.Lock()
	pgid := d.markStoppingLocked(force, reason)
	d.mu.Unlock()
	d.signalStop(pgid, force)
}

func (d *daemon) markStoppingLocked(force bool, reason string) int {
	d.closing = true
	if d.dispatchCond != nil {
		d.dispatchCond.Broadcast()
	}
	if d.stopReason == "" {
		if reason != "" {
			d.stopReason = reason
		} else if force {
			d.stopReason = "killed"
		} else {
			d.stopReason = "exit"
		}
	}
	return d.agentPID
}

func (d *daemon) signalStop(pgid int, force bool) {

	if pgid > 0 {
		if force {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		} else {
			d.stopOnce.Do(func() {
				go func() {
					_ = syscall.Kill(-pgid, syscall.SIGINT)
					select {
					case <-d.exited:
						return
					case <-time.After(d.cfg.intWait):
					}
					_ = syscall.Kill(-pgid, syscall.SIGTERM)
					select {
					case <-d.exited:
						return
					case <-time.After(d.cfg.termWait):
					}
					_ = syscall.Kill(-pgid, syscall.SIGKILL)
				}()
			})
		}
	}
	// Closing runner's stdin end unblocks any stalled WriteAll immediately.
	if d.stdin != nil {
		_ = d.stdin.Close()
	}
}

func (d *daemon) snapshotSubsLocked() []*subscriber {
	out := make([]*subscriber, 0, len(d.subs))
	for s := range d.subs {
		out = append(out, s)
	}
	return out
}

func (d *daemon) broadcastTo(subs []*subscriber, f runner.RunnerFrame) {
	for _, s := range subs {
		s.emit(f)
	}
}

func writeFrame(w io.Writer, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	_, err = w.Write(raw)
	return err
}

func buildAgentEnv(set map[string]string, unset []string) []string {
	drop := make(map[string]bool, len(unset))
	for _, k := range unset {
		drop[k] = true
	}
	for k := range set {
		drop[k] = true
	}

	hasLang := false
	out := make([]string, 0, len(os.Environ())+len(set)+1)
	for _, kv := range os.Environ() {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || drop[k] {
			continue
		}
		if k == "LANG" && v != "" {
			hasLang = true
		}
		out = append(out, kv)
	}
	for k, v := range set {
		if k == "LANG" && v != "" {
			hasLang = true
		}
		out = append(out, k+"="+v)
	}
	if !hasLang {
		out = append(out, "LANG=en_US.UTF-8")
	}
	return out
}
