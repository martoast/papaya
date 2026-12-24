package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/martoast/papaya/internal/runner"
)

// Local security boundaries for papaya-runner subcommands:
//   - OS-account boundary (private 0700 state/thread dirs owned by euid,
//     non-group/world-writable ancestors up to $HOME, 0600 runner.sock):
//     start, attach, list, stop, fetch.
//   - Process-token boundary (OS-account + per-process random token and proc ID
//     injected into the agent's launch environment):
//     mcp and share (require PAPAYA_MCP_TOKEN and PAPAYA_MCP_PROC matching
//     the live agent).

var (
	validThreadIDRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	errStopUnconfirmed = errors.New("stop unconfirmed")
	// killPGIDFn is overridden in unit tests to inject signal failures.
	killPGIDFn = func(pid int, sig syscall.Signal) error {
		return syscall.Kill(-pid, sig)
	}
)

func main() {
	if err := runCLI(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "papaya-runner: %v\n", err)
		os.Exit(1)
	}
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: papaya-runner [--state-dir DIR] <start|attach|list|stop|remove|fetch|mcp|token|resolve|probe|signin|read-token|scan-sessions|read-session|stop-session|version> [flags]")
	}

	stateDir := defaultStateDir()
	for len(args) >= 2 && (args[0] == "--state-dir" || strings.HasPrefix(args[0], "--state-dir=")) {
		if args[0] == "--state-dir" {
			stateDir = args[1]
			args = args[2:]
		} else {
			stateDir = strings.TrimPrefix(args[0], "--state-dir=")
			args = args[1:]
		}
	}
	if len(args) == 0 {
		return errors.New("missing subcommand")
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "version":
		return writeFrame(stdout, map[string]string{
			"version": runnerVersion,
			"os":      runtime.GOOS,
			"arch":    runtime.GOARCH,
		})
	case "start":
		return cmdStart(stateDir, rest, stdin, stdout)
	case "_serve":
		return cmdServe(stateDir, rest, stdin)
	case "attach":
		return cmdAttach(stateDir, rest, stdin, stdout)
	case "list":
		return cmdList(stateDir, rest, stdout)
	case "stop":
		return cmdStop(stateDir, rest, stdout)
	case "remove":
		return cmdRemove(stateDir, rest, stdout)
	case "fetch":
		return cmdFetch(rest, stdout)
	case "mcp":
		return cmdMCP(stateDir, rest, stdin, stdout)
	case "share":
		return cmdShare(rest, stdout)
	case "token":
		return cmdToken(rest, stdout)
	case "resolve":
		return cmdResolve(rest, stdout)
	case "probe":
		return cmdProbe(rest, stdin, stdout)
	case "signin":
		return cmdSignIn(rest, stdin, stdout)
	case "read-token":
		return cmdReadToken(rest, stdout)
	case "scan-sessions":
		return cmdScanSessions(rest, stdout)
	case "read-session":
		return cmdReadSession(rest, stdout)
	case "stop-session":
		return cmdStopSession(rest, stdout)
	default:
		return fmt.Errorf("unknown subcommand %q", sub)
	}
}

func defaultStateDir() string {
	if v := os.Getenv("PAPAYA_RUNNER_STATE_DIR"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ".local/state/papaya"
	}
	return filepath.Join(home, ".local", "state", "papaya")
}

func threadPath(stateDir, threadID string) (string, error) {
	if !validThreadIDRe.MatchString(threadID) || strings.Contains(threadID, "..") {
		return "", fmt.Errorf("invalid thread id %q", threadID)
	}
	return filepath.Join(stateDir, "threads", threadID), nil
}

func cmdStart(stateDir string, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("start", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := fs.String("thread", "", "thread id")
	specArg := fs.String("spec", "-", "spec path or - for stdin")
	if err := fs.Parse(args); err != nil {
		return err
	}

	var specBytes []byte
	var err error
	if *specArg == "-" {
		specBytes, err = io.ReadAll(io.LimitReader(stdin, 4<<20))
	} else {
		specBytes, err = os.ReadFile(*specArg)
	}
	if err != nil {
		return fmt.Errorf("read spec: %w", err)
	}

	var spec runner.Spec
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		return fmt.Errorf("parse spec: %w", err)
	}
	if *threadID != "" {
		spec.Thread = *threadID
	}
	if spec.Thread == "" {
		return errors.New("thread id is required")
	}
	if len(spec.Argv) == 0 {
		return errors.New("spec.argv is required")
	}

	home, _ := os.UserHomeDir()
	if err := ensurePrivateDir(stateDir, home); err != nil {
		return fmt.Errorf("state dir preflight: %w", err)
	}
	if err := ensurePrivateDir(filepath.Join(stateDir, "threads"), home); err != nil {
		return fmt.Errorf("threads dir preflight: %w", err)
	}
	dir, err := threadPath(stateDir, spec.Thread)
	if err != nil {
		return err
	}
	if err := ensurePrivateDir(dir, home); err != nil {
		return fmt.Errorf("thread dir preflight: %w", err)
	}

	// Single-runner-per-thread serialization is enforced atomically by
	// runner.lock (flock LOCK_EX|LOCK_NB) inside runDaemon before unlinking
	// runner.sock or spawning an agent.

	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolve executable: %w", err)
	}

	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	defer pr.Close()

	child := exec.Command(exe, "_serve", "--state-dir", stateDir, "--thread", spec.Thread)
	child.Stdin = strings.NewReader(string(specBytes))
	child.ExtraFiles = []*os.File{pw} // fd 3 in child
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := child.Start(); err != nil {
		pw.Close()
		return fmt.Errorf("spawn runner daemon: %w", err)
	}
	pw.Close()
	_ = child.Process.Release()

	readyRaw, oversize, err := readLineLimited(bufio.NewReaderSize(pr, 4096), 64<<10)
	if err != nil {
		if errors.Is(err, io.EOF) && len(readyRaw) == 0 {
			return errors.New("runner daemon exited before becoming ready")
		}
		return fmt.Errorf("wait for runner ready: %w", err)
	}
	if oversize {
		return errors.New("runner ready response exceeded 64 KiB limit")
	}
	if len(readyRaw) == 0 {
		return errors.New("runner daemon exited before becoming ready")
	}

	var resp struct {
		OK        bool   `json:"ok"`
		Error     string `json:"error,omitempty"`
		Thread    string `json:"thread,omitempty"`
		Proc      string `json:"proc,omitempty"`
		RunnerPID int    `json:"runnerPid,omitempty"`
		AgentPID  int    `json:"agentPid,omitempty"`
	}
	if err := json.Unmarshal(readyRaw, &resp); err != nil {
		return fmt.Errorf("invalid ready response: %w", err)
	}
	if !resp.OK {
		return errors.New(resp.Error)
	}
	return writeFrame(stdout, resp)
}

func cmdServe(stateDir string, args []string, stdin io.Reader) error {
	fs := flag.NewFlagSet("_serve", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := fs.String("thread", "", "thread id")
	if err := fs.Parse(args); err != nil {
		return err
	}

	// Re-enable CLOEXEC on fd 3 (cleared by parent's ExtraFiles) so the spawned
	// agent child never inherits the ready pipe write end, and on every other
	// descriptor above stderr: whatever this process inherited without it (from
	// an SSH session, a CI job, the shell that ran start) would otherwise pass
	// on to the agent, since exec closes only descriptors marked so. This
	// fails closed (fdsan.go): unless it is established, the daemon refuses
	// below, before reading the spec, and no agent is spawned.
	fdErr := markInheritedCloseOnExec(sysFDOps)
	readyFile := os.NewFile(3, "ready")
	reportReady := func(ok bool, meta Meta, errMsg string) {
		if readyFile == nil {
			return
		}
		_ = writeFrame(readyFile, map[string]any{
			"ok":        ok,
			"error":     errMsg,
			"thread":    meta.Thread,
			"proc":      meta.Proc,
			"runnerPid": meta.RunnerPID,
			"agentPid":  meta.AgentPID,
		})
		readyFile.Close()
		readyFile = nil
	}

	if fdErr != nil {
		err := fmt.Errorf("refusing to start the agent: inherited descriptors could not be marked close-on-exec: %w", fdErr)
		reportReady(false, Meta{}, err.Error())
		return err
	}

	specBytes, err := io.ReadAll(io.LimitReader(stdin, 4<<20))
	if err != nil {
		reportReady(false, Meta{}, err.Error())
		return err
	}
	var spec runner.Spec
	if err := json.Unmarshal(specBytes, &spec); err != nil {
		reportReady(false, Meta{}, err.Error())
		return err
	}
	if *threadID != "" {
		spec.Thread = *threadID
	}
	dir, err := threadPath(stateDir, spec.Thread)
	if err != nil {
		reportReady(false, Meta{}, err.Error())
		return err
	}

	home, _ := os.UserHomeDir()
	// A config dir that is the thread's own agent home is made (0700, in the
	// thread's state dir) when the agent starts: nothing to check before,
	// and the placeholder is not a path (an OpenRouter chat's).
	cfgDir := spec.Env["CLAUDE_CONFIG_DIR"]
	if cfgDir == runner.AgentHomePlaceholder {
		cfgDir = ""
	}
	err = runDaemon(daemonConfig{
		threadDir:       dir,
		ancestorStopDir: home,
		agentConfigDir:  cfgDir,
		spec:            spec,
		readyNotify: func(m Meta) {
			reportReady(true, m, "")
		},
	})
	if err != nil {
		reportReady(false, Meta{}, err.Error())
	}
	return err
}

func cmdAttach(stateDir string, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("attach", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := fs.String("thread", "", "thread id")
	after := fs.Int64("after", 0, "replay lines with seq > after")
	genFlag := fs.Int64("gen", 0, "writer generation (optional; first stdin attach frame overrides)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := threadPath(stateDir, *threadID)
	if err != nil {
		return err
	}
	if err := inspectThreadDir(dir); err != nil {
		// Absent and uninspectable are different answers: only the first
		// says the state is not there.
		_ = writeFrame(stdout, runner.RunnerFrame{Kind: "err", Msg: err.Error()})
		return err
	}

	sockPath := filepath.Join(dir, "runner.sock")
	conn, dialErr := net.DialTimeout("unix", sockPath, 500*time.Millisecond)
	if dialErr != nil {
		return attachStopped(dir, *threadID, *after, stdout)
	}
	defer conn.Close()

	inReader := bufio.NewReaderSize(stdin, 64*1024)
	gen := *genFlag
	var firstPending []byte
	if gen == 0 {
		raw, oversize, err := readLineLimited(inReader, runner.MaxLineBytes)
		if err == nil && !oversize && len(raw) > 0 {
			var hf runner.HubFrame
			if json.Unmarshal(raw, &hf) == nil && hf.Kind == "attach" {
				gen = hf.Gen
			} else {
				firstPending = raw
			}
		}
	}

	if err := writeFrame(conn, sockHello{Kind: "attach", Gen: gen, After: *after}); err != nil {
		return err
	}
	if len(firstPending) > 0 {
		if _, err := conn.Write(append(firstPending, '\n')); err != nil {
			return err
		}
	}

	go func() {
		_, _ = io.Copy(conn, inReader)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()

	_, err = io.Copy(stdout, conn)
	return err
}

// inspectThreadDir looks at a thread's state directory: nil when it is
// there, runner.ErrNotFound when it is positively absent, and
// runner.ErrUninspectable for any other failure to look (permission, I/O, a
// path component that is not a directory), which says nothing either way.
func inspectThreadDir(dir string) error {
	_, err := os.Lstat(dir)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return runner.ErrNotFound
	default:
		return fmt.Errorf("%w: %v", runner.ErrUninspectable, err)
	}
}

func attachStopped(dir, threadID string, after int64, stdout io.Writer) error {
	settleLost(dir, after)
	evLog, err := OpenEventLog(dir, 0)
	if err != nil {
		return err
	}
	defer evLog.Close()

	var proc, logID string
	if m, err := readMeta(dir); err == nil {
		proc = m.Proc
		logID = m.LogID
	}

	lastSeq := evLog.LastSeq()
	resumeSeq := evLog.ResumeSeqFor(after, lastSeq)
	if err := writeFrame(stdout, runner.RunnerFrame{
		Kind:      "hello",
		Runner:    runnerVersion,
		Thread:    threadID,
		State:     runner.StateStopped,
		LastSeq:   lastSeq,
		Proc:      proc,
		LogID:     logID,
		ProcSeq:   0,
		ResumeSeq: resumeSeq,
		Caps:      runnerCaps(),
	}); err != nil {
		return err
	}
	if err := evLog.Replay(after, func(l runner.Line) error {
		return writeFrame(stdout, runner.RunnerFrame{
			Kind: "line",
			Seq:  l.Seq,
			Time: l.Time,
			Src:  l.Src,
			ID:   l.ID,
			Proc: l.Proc,
			Line: l.Line,
		})
	}); err != nil {
		return err
	}
	if err := writeFrame(stdout, runner.RunnerFrame{Kind: "synced", Seq: lastSeq}); err != nil {
		return err
	}
	return writeFrame(stdout, runner.RunnerFrame{Kind: "state", State: runner.StateStopped, Proc: proc, Reason: "exit"})
}

func cmdList(stateDir string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	if err := fs.Parse(args); err != nil {
		return err
	}

	threadsDir := filepath.Join(stateDir, "threads")
	entries, err := os.ReadDir(threadsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return writeFrame(stdout, []runner.ThreadInfo{})
		}
		return err
	}

	out := make([]runner.ThreadInfo, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(threadsDir, e.Name())
		info := runner.ThreadInfo{
			Thread: e.Name(),
			State:  runner.StateStopped,
		}
		if m, err := readMeta(dir); err == nil {
			info.Agent = m.Agent
			info.Cwd = m.Cwd
			info.UpdatedAt = m.UpdatedAt
			if processMatches(m.RunnerPID, m.RunnerStart, m.BootID) &&
				processMatches(m.AgentPID, m.AgentStart, m.BootID) {
				info.State = runner.StateRunning
				info.RunnerPID = m.RunnerPID
				info.AgentPID = m.AgentPID
			}
		}
		info.LastSeq = ReadLastSeqReadOnly(dir)
		out = append(out, info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Thread < out[j].Thread })
	return writeFrame(stdout, out)
}

func isRunnerLockHeld(dir string) bool {
	lockPath := filepath.Join(dir, "runner.lock")
	f, err := os.OpenFile(lockPath, os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return true
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return false
}

func cmdStop(stateDir string, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("stop", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := fs.String("thread", "", "thread id")
	force := fs.Bool("force", false, "kill process group immediately")
	timeout := fs.Duration("timeout", 20*time.Second, "max wait for verified process exit")
	if err := fs.Parse(args); err != nil {
		return err
	}
	dir, err := threadPath(stateDir, *threadID)
	if err != nil {
		return err
	}
	if err := inspectThreadDir(dir); err != nil {
		return err
	}
	if *timeout <= 0 {
		*timeout = 20 * time.Second
	}
	deadline := time.Now().Add(*timeout)

	// Path A: ask the running daemon over runner.sock and require an explicit
	// StateStopped confirmation frame before reporting stopped.
	sockPath := filepath.Join(dir, "runner.sock")
	dialTimeout := 500 * time.Millisecond
	if rem := time.Until(deadline); rem < dialTimeout {
		dialTimeout = rem
	}
	var sockErr error
	if dialTimeout > 0 {
		if conn, err := net.DialTimeout("unix", sockPath, dialTimeout); err == nil {
			_ = conn.SetDeadline(deadline)
			if werr := writeFrame(conn, sockHello{Kind: "stop", Force: *force}); werr != nil {
				sockErr = fmt.Errorf("write stop request: %w", werr)
			} else {
				r := bufio.NewReader(conn)
				raw, oversize, rerr := readLineLimited(r, 64<<10)
				if rerr != nil {
					sockErr = fmt.Errorf("read stop confirmation: %w", rerr)
				} else if oversize || len(raw) == 0 {
					sockErr = errors.New("empty or oversize stop confirmation")
				} else {
					var frame runner.RunnerFrame
					if uerr := json.Unmarshal(raw, &frame); uerr != nil {
						sockErr = fmt.Errorf("invalid stop confirmation: %w", uerr)
					} else if frame.Kind == "state" && frame.State == runner.StateStopped {
						conn.Close()
						return writeFrame(stdout, frame)
					} else {
						sockErr = fmt.Errorf("unexpected stop response: kind=%q state=%q", frame.Kind, frame.State)
					}
				}
			}
			conn.Close()
		}
	}

	// Nothing of it is left (its runner was cut off, the machine restarted):
	// that is a stop, whatever the process ids name by now.
	if settleLost(dir, 0) {
		return writeFrame(stdout, runner.RunnerFrame{Kind: "state", State: runner.StateStopped})
	}

	// Path B: socket was absent, disconnected, or failed to confirm. Require
	// positive verification from meta.json + process identity + runner.lock.
	m, err := readMeta(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if isRunnerLockHeld(dir) {
				return fmt.Errorf("%w: runner lock held without meta.json", errStopUnconfirmed)
			}
			if sockErr != nil {
				return fmt.Errorf("%w: %v", errStopUnconfirmed, sockErr)
			}
			return writeFrame(stdout, runner.RunnerFrame{Kind: "state", State: runner.StateStopped})
		}
		return fmt.Errorf("%w: read meta: %v", errStopUnconfirmed, err)
	}
	if m.AgentPID <= 0 {
		return fmt.Errorf("%w: invalid agent pid in meta", errStopUnconfirmed)
	}
	// If we cannot verify process identity (missing start time) and the PID
	// still exists, refuse to signal or claim stopped.
	earlierBoot := m.BootID != "" && procFS.bootID() != "" && m.BootID != procFS.bootID()
	if m.AgentStart == "" && !earlierBoot {
		if kerr := syscall.Kill(m.AgentPID, 0); kerr == nil || errors.Is(kerr, syscall.EPERM) {
			return fmt.Errorf("%w: cannot verify agent process identity", errStopUnconfirmed)
		}
	}

	// Signal only a group whose ownership is verified (run token, start time,
	// group id, boot id). Existence of a group at the stored numeric id is
	// not ownership: after pid reuse or a reboot it can be someone else's.
	verdict, why := verifyAgentGroup(procFS, m)
	// A membership change seen during inspection is not evidence either way;
	// re-check within the deadline rather than fail a stop because some
	// unrelated process exited mid-scan. It never becomes "gone" by itself.
	for verdict == verdictChanging && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
		verdict, why = verifyAgentGroup(procFS, m)
	}
	switch verdict {
	case verdictUnverified, verdictChanging:
		return fmt.Errorf("%w: %s", errStopUnconfirmed, why)
	case verdictOwned:
		// Residual race (documented on verifyAgentGroup): the group could
		// drain and its id be reallocated between the check above and this
		// signal. That needs a full pid wraparound in this interval; only a
		// kernel-managed scope or verified process handles would close it.
		sig := syscall.SIGTERM
		if *force {
			sig = syscall.SIGKILL
		}
		if kerr := killPGIDFn(m.AgentPID, sig); kerr != nil && !errors.Is(kerr, syscall.ESRCH) {
			return fmt.Errorf("%w: signal agent process group: %v", errStopUnconfirmed, kerr)
		}
	case verdictGone, verdictEarlierBoot:
		// Nothing of this launch is alive: no signal.
	}

	for {
		verdict, why = verifyAgentGroup(procFS, m)
		groupDone := verdict == verdictGone || verdict == verdictEarlierBoot
		agentAlive := processMatches(m.AgentPID, m.AgentStart, m.BootID)
		runnerAlive := m.RunnerPID > 0 && processMatches(m.RunnerPID, m.RunnerStart, m.BootID)
		lockHeld := isRunnerLockHeld(dir)
		if groupDone && !agentAlive && !runnerAlive && !lockHeld {
			return writeFrame(stdout, runner.RunnerFrame{
				Kind:  "state",
				State: runner.StateStopped,
				Proc:  m.Proc,
			})
		}
		if time.Now().After(deadline) {
			if verdict == verdictUnverified || verdict == verdictChanging {
				return fmt.Errorf("%w: timed out waiting for verified exit: %s", errStopUnconfirmed, why)
			}
			if sockErr != nil {
				return fmt.Errorf("%w: timed out waiting for verified exit (%v)", errStopUnconfirmed, sockErr)
			}
			return fmt.Errorf("%w: timed out waiting for verified exit", errStopUnconfirmed)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func cmdFetch(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("fetch", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	root := fs.String("root", "", "allowed root directory")
	rootDev := fs.Uint64("root-dev", 0, "pinned root device id")
	rootIno := fs.Uint64("root-ino", 0, "pinned root inode")
	maxBytes := fs.Int64("max", 0, "refuse a file larger than this many bytes (0: no limit)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: papaya-runner fetch --root <dir> [--root-dev N --root-ino N] [--max N] <relpath>")
	}
	return fetchFile(*root, *rootDev, *rootIno, fs.Arg(0), *maxBytes, stdout)
}

// cmdMCP connects to the thread's runner.sock using the per-process token and
// proc from the launch environment and bridges MCP stdio JSON-RPC (12 Part 4 T4).
func cmdMCP(stateDir string, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.StringVar(&stateDir, "state-dir", stateDir, "state directory")
	threadID := fs.String("thread", "", "thread id")
	if err := fs.Parse(args); err != nil {
		return err
	}
	// The runner names its socket in the agent's environment; --thread and
	// the state directory are the fallback for an older runner.
	sock := os.Getenv("PAPAYA_MCP_SOCK")
	if sock == "" {
		dir, err := threadPath(stateDir, *threadID)
		if err != nil {
			return err
		}
		sock = filepath.Join(dir, "runner.sock")
	}
	token := os.Getenv("PAPAYA_MCP_TOKEN")
	proc := os.Getenv("PAPAYA_MCP_PROC")
	if token == "" || proc == "" {
		return errors.New("PAPAYA_MCP_TOKEN and PAPAYA_MCP_PROC are required")
	}

	conn, err := net.DialTimeout("unix", sock, 2*time.Second)
	if err != nil {
		return fmt.Errorf("connect runner.sock: %w", err)
	}
	defer conn.Close()

	if err := writeFrame(conn, sockHello{Kind: "mcp", Token: token, Proc: proc}); err != nil {
		return err
	}

	go func() {
		_, _ = io.Copy(conn, stdin)
		if uc, ok := conn.(*net.UnixConn); ok {
			_ = uc.CloseWrite()
		}
	}()
	_, err = io.Copy(stdout, conn)
	return err
}
