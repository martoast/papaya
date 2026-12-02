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
	heartbeatInterval = 20 * time.Second
	defaultIntWait    = 10 * time.Second
	defaultTermWait   = 5 * time.Second
	maxMCPInFlight    = 8
	defaultMCPTimeout = 60 * time.Second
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
type sockHello struct {
	Kind  string `json:"k"` // "attach" | "mcp" | "stop"
	Gen   int64  `json:"gen,omitempty"`
	After int64  `json:"after,omitempty"`
	Force bool   `json:"force,omitempty"`
	// mcp auth (12 Part 4 T4): per-process random token & proc from launch env
	Token string `json:"token,omitempty"`
	Proc  string `json:"proc,omitempty"`
}

type subscriber struct {
	gen  int64
	send chan runner.RunnerFrame
	done chan struct{}
	once sync.Once
}

func (s *subscriber) close() {
	s.once.Do(func() { close(s.done) })
}

func (s *subscriber) emit(f runner.RunnerFrame) bool {
	select {
	case <-s.done:
		return false
	case s.send <- f:
		return true
	}
}

type mcpWaiter struct {
	ch    chan json.RawMessage
	timer timerHandle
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
	clk               clock
	readyNotify       func(Meta)
}

type daemon struct {
	cfg daemonConfig
	clk clock
	log *EventLog

	ln     net.Listener
	stderr *cappedFileWriter

	cmd   *exec.Cmd
	stdin *deadlinePipe

	// T4: per-process random token for `papaya-runner mcp --thread <id>` on runner.sock.
	mcpToken   string
	mcpSem     chan struct{}
	mcpSeq     atomic.Int64
	mcpMu      sync.Mutex
	mcpPending map[string]*mcpWaiter

	mu             sync.Mutex
	state          runner.State
	proc           string
	agentPID       int
	writerGen      int64
	writerSub      *subscriber
	subs           map[*subscriber]struct{}
	eligible       bool
	eligibleSince  time.Time
	idleTimer      timerHandle
	closing        bool
	writesInFlight int
	stopReason     string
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
	if cfg.mcpTimeout <= 0 {
		cfg.mcpTimeout = defaultMCPTimeout
	}
	if cfg.idleCloseDur <= 0 {
		sec := cfg.spec.IdleCloseSec
		if sec <= 0 {
			sec = runner.DefaultIdleCloseSec
		}
		cfg.idleCloseDur = time.Duration(sec) * time.Second
	}

	evLog, err := OpenEventLog(cfg.threadDir, cfg.maxSegmentBytes)
	if err != nil {
		return err
	}
	defer evLog.Close()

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

	stdinRead, stdinWrite, err := newAgentStdinPipe()
	if err != nil {
		return err
	}

	cmd := exec.Command(cfg.spec.Argv[0], cfg.spec.Argv[1:]...)
	if cfg.spec.Cwd != "" {
		cmd.Dir = cfg.spec.Cwd
	}
	envMap := make(map[string]string, len(cfg.spec.Env)+2)
	for k, v := range cfg.spec.Env {
		envMap[k] = v
	}
	envMap["PAPAYA_MCP_TOKEN"] = mcpToken
	envMap["PAPAYA_MCP_PROC"] = procID
	cmd.Env = buildAgentEnv(envMap, cfg.spec.UnsetEnv)
	cmd.Stdin = stdinRead
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Stderr = stderrWriter

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		stdinRead.Close()
		stdinWrite.Close()
		return fmt.Errorf("stdout pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		stdinRead.Close()
		stdinWrite.Close()
		return fmt.Errorf("start agent: %w", err)
	}
	stdinRead.Close() // child owns read end now

	agentPID := cmd.Process.Pid
	meta := Meta{
		Thread:      cfg.spec.Thread,
		Proc:        procID,
		RunnerPID:   os.Getpid(),
		RunnerStart: procStartTime(os.Getpid()),
		AgentPID:    agentPID,
		AgentStart:  procStartTime(agentPID),
		BootID:      currentBootID(),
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
		cfg:        cfg,
		clk:        cfg.clk,
		log:        evLog,
		ln:         ln,
		stderr:     stderrWriter,
		cmd:        cmd,
		stdin:      stdinWrite,
		mcpToken:   mcpToken,
		mcpSem:     make(chan struct{}, maxMCPInFlight),
		mcpPending: make(map[string]*mcpWaiter),
		state:      runner.StateRunning,
		proc:       procID,
		agentPID:   agentPID,
		subs:       make(map[*subscriber]struct{}),
		exited:     make(chan struct{}),
	}

	_, _ = d.log.AppendEvent(runner.Event{
		Event: runner.EventStart,
		Proc:  procID,
	}, true)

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
	d.failAllPendingMCP("agent process exited")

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
	subs := d.snapshotSubsLocked()
	d.mu.Unlock()

	if line, err := d.log.AppendEvent(runner.Event{
		Event:  runner.EventExit,
		Proc:   procID,
		Reason: reason,
		Code:   code,
		Stderr: stderrWriter.Tail(),
	}, true); err == nil {
		d.broadcastTo(subs, runner.RunnerFrame{
			Kind: "line",
			Seq:  line.Seq,
			Time: line.Time,
			Src:  line.Src,
			Proc: line.Proc,
			Line: line.Line,
		})
	}
	d.broadcastTo(subs, runner.RunnerFrame{
		Kind:   "state",
		State:  runner.StateStopped,
		Proc:   procID,
		Reason: reason,
		Code:   code,
	})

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

		// R6: any line from the agent clears eligible BEFORE being processed.
		d.clearEligible()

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
			trimmed := bytes.TrimSpace(raw)
			if len(trimmed) == 0 {
				continue
			}
			// Acquires EventLog.mu (causal append lock): cannot land before an
			// in-flight hub write's EventWritten record (12 Part 5 R1).
			line, appendErr = d.log.Append(runner.SrcAgent, d.proc, trimmed, false)
		}
		if appendErr != nil {
			continue
		}

		d.broadcast(runner.RunnerFrame{
			Kind: "line",
			Seq:  line.Seq,
			Time: line.Time,
			Src:  line.Src,
			Proc: line.Proc,
			Line: line.Line,
		})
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
		d.mu.Unlock()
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
	sendResp := func(payload json.RawMessage) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_, _ = conn.Write(append(bytes.TrimRight(payload, "\r\n"), '\n'))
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

	d.mu.Lock()
	writer := d.writerSub
	proc := d.proc
	d.mu.Unlock()
	if writer == nil {
		return mcpErrorJSON(rpcID, "hub is not attached")
	}

	w := &mcpWaiter{ch: make(chan json.RawMessage, 1)}
	d.mcpMu.Lock()
	w.timer = d.clk.AfterFunc(d.cfg.mcpTimeout, func() {
		d.resolveMCP(callID, mcpErrorJSON(rpcID, "tool call timed out"))
	})
	d.mcpPending[callID] = w
	d.mcpMu.Unlock()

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
		case w.ch <- mcpErrorJSON(nil, reason):
		default:
		}
	}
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
	sub := &subscriber{
		gen:  hello.Gen,
		send: make(chan runner.RunnerFrame, 256),
		done: make(chan struct{}),
	}

	d.mu.Lock()
	if hello.Gen >= d.writerGen {
		d.writerGen = hello.Gen
		d.writerSub = sub
	}
	state := d.state
	proc := d.proc
	agentPID := d.agentPID
	watermark := d.log.LastSeq()
	d.subs[sub] = struct{}{}
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		delete(d.subs, sub)
		wasWriter := d.writerSub == sub
		if wasWriter {
			d.writerSub = nil
		}
		d.mu.Unlock()
		sub.close()
		if wasWriter {
			d.failAllPendingMCP("hub writer detached")
		}
	}()

	var writeMu sync.Mutex
	sendNow := func(f runner.RunnerFrame) error {
		writeMu.Lock()
		defer writeMu.Unlock()
		return writeFrame(conn, f)
	}

	if err := sendNow(runner.RunnerFrame{
		Kind:     "hello",
		Runner:   runnerVersion,
		Thread:   d.cfg.spec.Thread,
		State:    state,
		LastSeq:  watermark,
		AgentPID: agentPID,
		Proc:     proc,
	}); err != nil {
		return
	}

	if err := d.log.Replay(hello.After, func(l runner.Line) error {
		if l.Seq > watermark {
			return nil
		}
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
		for {
			select {
			case <-sub.done:
				for {
					select {
					case f := <-sub.send:
						if f.Kind == "line" && f.Seq <= watermark {
							continue
						}
						_ = sendNow(f)
					default:
						return
					}
				}
			case f := <-sub.send:
				if f.Kind == "line" && f.Seq <= watermark {
					continue
				}
				if err := sendNow(f); err != nil {
					sub.close()
					return
				}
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
			_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: "invalid hub frame"})
			continue
		}

		switch hf.Kind {
		case "write":
			d.handleWrite(sub, sendNow, hf)
		case "idle_ok":
			if !d.isWriter(sub.gen) {
				continue
			}
			if hf.V != nil {
				d.setIdleOK(*hf.V, hf.Proc, hf.Seq)
			}
		case "mcp_result":
			if !d.isWriter(sub.gen) {
				continue
			}
			d.resolveMCP(hf.ID, hf.Payload)
		case "stop":
			if !d.isWriter(sub.gen) {
				_ = sendNow(runner.RunnerFrame{Kind: "err", Msg: runner.ErrReadOnly.Error()})
				continue
			}
			d.requestStop(hf.Force, "")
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

func (d *daemon) isWriter(gen int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return gen >= d.writerGen
}

func (d *daemon) handleWrite(sub *subscriber, sendNow func(runner.RunnerFrame) error, hf runner.HubFrame) {
	// R1 + R6: check writer gen, closing, stopped, proc, and clear idle eligibility
	// under d.mu BEFORE touching the log or stdin.
	d.mu.Lock()
	if sub.gen < d.writerGen {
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

	// Part 5 & 6 R1: single causal append lock held across hub line fsync,
	// bounded non-blocking stdin write, and written/write_failed fsync.
	hubLine, outcomeLine, existing, deduped, stdinErr, logErr := d.log.AppendHubWriteCausal(
		hf.ID, proc, hf.Line, hf.Redact,
		func(unredacted []byte) error {
			payload := append(bytes.TrimRight(unredacted, "\r\n"), '\n')
			return d.stdin.WriteAll(payload, d.cfg.stdinWriteTimeout)
		},
	)
	if logErr != nil {
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: logErr.Error()})
		return
	}
	if deduped {
		if existing.Proc != "" && existing.Proc != proc {
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: runner.ErrStaleProcess.Error()})
			return
		}
		if existing.State == "write_failed" {
			_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: "write previously failed"})
			return
		}
		_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Seq: existing.Seq, Deduped: true})
		return
	}

	d.broadcast(runner.RunnerFrame{
		Kind: "line",
		Seq:  hubLine.Seq,
		Time: hubLine.Time,
		Src:  hubLine.Src,
		ID:   hubLine.ID,
		Proc: hubLine.Proc,
		Line: hubLine.Line,
	})
	d.broadcast(runner.RunnerFrame{
		Kind: "line",
		Seq:  outcomeLine.Seq,
		Time: outcomeLine.Time,
		Src:  outcomeLine.Src,
		Proc: outcomeLine.Proc,
		Line: outcomeLine.Line,
	})

	if stdinErr != nil {
		// Part 4 & 6 R1: a failed/partial/timed-out write retires the process.
		d.requestStop(true, "write_failed")
		_ = sendNow(runner.RunnerFrame{Kind: "err", ID: hf.ID, Msg: stdinErr.Error()})
		return
	}

	_ = sendNow(runner.RunnerFrame{Kind: "ack", ID: hf.ID, Seq: hubLine.Seq, Deduped: false})
}

// setIdleOK implements Part 4 R6: honour v=true ONLY if proc is the running
// process AND seq equals the runner's current lastSeq.
func (d *daemon) setIdleOK(ok bool, proc string, seq int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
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
	if proc != d.proc || seq != d.log.LastSeq() {
		// Stale idle_ok hint: ignore.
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

func (d *daemon) clearEligible() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.eligible = false
	if d.idleTimer != nil {
		d.idleTimer.Stop()
		d.idleTimer = nil
	}
	if d.state == runner.StateIdle {
		d.state = runner.StateRunning
	}
}

func (d *daemon) onIdleTimeout() {
	d.mu.Lock()
	if !d.eligible || d.closing || d.state == runner.StateStopped || d.writesInFlight > 0 {
		d.mu.Unlock()
		return
	}
	d.closing = true
	d.eligible = false
	d.idleTimer = nil
	d.mu.Unlock()

	d.requestStop(false, "idle")
}

// requestStop NEVER waits for the append lock (12 Part 6 R1): it signals the
// process group and closes the runner's end of stdin, which makes any blocked
// write return immediately and release the append lock.
func (d *daemon) requestStop(force bool, reason string) {
	d.mu.Lock()
	d.closing = true
	if d.stopReason == "" {
		if reason != "" {
			d.stopReason = reason
		} else if force {
			d.stopReason = "killed"
		} else {
			d.stopReason = "exit"
		}
	}
	pgid := d.agentPID
	d.mu.Unlock()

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

func (d *daemon) broadcast(f runner.RunnerFrame) {
	d.mu.Lock()
	subs := d.snapshotSubsLocked()
	d.mu.Unlock()
	d.broadcastTo(subs, f)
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
